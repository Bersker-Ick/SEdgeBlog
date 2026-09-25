package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
)

const maxUpdateControlNonces = 10000

func pruneUpdateNonces(directory string, now time.Time) (int, error) {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	removed := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		info, err := entry.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, err
		}
		expires, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
		if err == nil && expires.After(now) {
			count++
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return 0, err
		}
		removed = true
	}
	if removed {
		dir, err := os.Open(directory)
		if err != nil {
			return 0, err
		}
		defer dir.Close()
		if err := dir.Sync(); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func (a *App) reserveUpdateNonce(directory, nonce string, expires time.Time) error {
	a.updateNonceMu.Lock()
	defer a.updateNonceMu.Unlock()
	now := time.Now()
	if a.updateNonceCleaned.IsZero() || now.Sub(a.updateNonceCleaned) >= time.Minute {
		count, err := pruneUpdateNonces(directory, now)
		if err != nil {
			return err
		}
		a.updateNonceCount = count
		a.updateNonceCleaned = now
	}
	if a.updateNonceCount >= maxUpdateControlNonces {
		return errors.New("update control nonce capacity exceeded")
	}
	path := filepath.Join(directory, nonce+".json")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write([]byte(expires.UTC().Format(time.RFC3339))); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		dir.Close()
		return err
	}
	if err = dir.Close(); err != nil {
		return err
	}
	a.updateNonceCount++
	return nil
}

type updateGateState struct {
	Maintenance bool   `json:"maintenance"`
	Committed   bool   `json:"committed"`
	Generation  string `json:"generation"`
	OperationID string `json:"operationId"`
}

func (a *App) readUpdateGate() (updateGateState, error) {
	var g updateGateState
	if a.options.Updates.GateFile == "" {
		return g, errors.New("gate not configured")
	}
	b, e := os.ReadFile(a.options.Updates.GateFile)
	if e != nil {
		return g, e
	}
	e = json.Unmarshal(b, &g)
	return g, e
}
func (a *App) updateControlAuth(r *http.Request) (updateprotocol.Request, error) {
	var req updateprotocol.Request
	raw, e := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if e != nil || len(raw) > 1<<20 {
		return req, errors.New("invalid request")
	}
	secret, e := os.ReadFile(a.options.Updates.SecretFile)
	if e != nil || len(secret) < 32 {
		return req, errors.New("invalid channel")
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(raw)
	sig, e := hex.DecodeString(r.Header.Get("X-Sedge-Update-Signature"))
	if e != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		return req, errors.New("invalid channel")
	}
	if e = json.Unmarshal(raw, &req); e != nil {
		return req, e
	}
	now := time.Now()
	issued, e := time.Parse(time.RFC3339, req.IssuedAt)
	if e != nil {
		return req, e
	}
	expires, e := time.Parse(time.RFC3339, req.ExpiresAt)
	if e != nil || now.Before(issued.Add(-30*time.Second)) || !now.Before(expires) || expires.Sub(issued) > 5*time.Minute || req.InstanceID != a.options.Updates.InstanceID || req.InstallationEpoch != a.options.Updates.Epoch || req.Action != r.PathValue("action") || len(req.Nonce) < 16 || len(req.Nonce) > 200 {
		return req, errors.New("stale channel request")
	}
	nonce := sha256.Sum256([]byte(req.Nonce))
	dir := filepath.Join(a.options.DataDir, "update-control-nonces")
	if e = a.reserveUpdateNonce(dir, hex.EncodeToString(nonce[:]), expires); e != nil {
		return req, errors.New("replayed request")
	}
	return req, nil
}

func (a *App) updateIdentity(r *http.Request) (map[string]any, error) {
	schema, e := a.DB.One(r.Context(), "SELECT max(version) version FROM go_schema_migrations")
	if e != nil {
		return nil, e
	}
	models, e := a.DB.Query(r.Context(), "SELECT name,sql FROM sqlite_master WHERE type IN ('table','index','trigger') AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if e != nil {
		return nil, e
	}
	raw, _ := json.Marshal(models)
	hash := sha256.Sum256(raw)
	themeRows, e := a.DB.Query(r.Context(), "SELECT package_digest,theme_id,version,enabled,manifest,settings_schema FROM themes ORDER BY package_digest")
	if e != nil {
		return nil, e
	}
	configs, e := a.DB.Query(r.Context(), "SELECT package_digest,revision,options FROM theme_configs ORDER BY package_digest,revision")
	if e != nil {
		return nil, e
	}
	selection, e := a.DB.Query(r.Context(), "SELECT * FROM theme_state")
	if e != nil {
		return nil, e
	}
	themeRaw, _ := json.Marshal([]any{themeRows, configs, selection})
	themeHash := sha256.Sum256(themeRaw)
	opts := a.options.Updates
	configRevision := opts.ConfigRevision
	if opts.ReadConfigRevision != nil {
		var e error
		configRevision, e = opts.ReadConfigRevision()
		if e != nil {
			return nil, e
		}
	}
	runtimeDigest := ""
	if a.Themes != nil {
		runtimeDigest = a.Themes.RuntimeDigest
	}
	historicalBuildRuntimes := []string{}
	if a.options.Executors != nil {
		for runtime := range a.options.Executors.HistoricalBuildRuntimes {
			historicalBuildRuntimes = append(historicalBuildRuntimes, runtime)
		}
		sort.Strings(historicalBuildRuntimes)
	}
	publishedThemeRuntime := ""
	for _, row := range selection {
		var snapshot struct {
			RuntimeDigest string `json:"runtimeDigest"`
		}
		if raw := row.String("published_snapshot"); raw != "" {
			if e := json.Unmarshal([]byte(raw), &snapshot); e != nil {
				return nil, e
			}
			publishedThemeRuntime = snapshot.RuntimeDigest
		}
	}
	return map[string]any{"historicalBuildRuntimes": historicalBuildRuntimes, "publishedThemeRuntime": publishedThemeRuntime, "runtimeDigest": runtimeDigest, "themeRevision": hex.EncodeToString(themeHash[:]), "instanceId": opts.InstanceID, "installationEpoch": opts.Epoch, "generation": opts.Generation, "version": opts.Version, "platform": opts.Platform, "schema": schema.Int("version"), "schemaFingerprint": hex.EncodeToString(hash[:]), "configRevision": configRevision, "resourceRevision": opts.ResourceRevision, "maintenance": a.DB.Maintenance.Closed(), "databasePathIdentity": filepath.Base(filepath.Dir(a.DB.Path))}, nil
}
func (a *App) registerUpdateControl() {
	if a.options.Updates.SecretFile == "" {
		return
	}
	if gate, e := a.readUpdateGate(); e != nil || gate.Maintenance {
		a.DB.Maintenance.Close()
		a.DB.ExecutionMaintenance.Close()
	}
	a.mux.HandleFunc("POST /api/internal/updates/{action}", func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any, e error) {
			out := updateprotocol.Response{}
			if e != nil {
				out.Error = &updateprotocol.Error{Code: "DRAIN_BLOCKED", Message: "维护检查未通过，请核对原操作"}
			} else {
				out.Data, _ = json.Marshal(v)
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, 200, out)
		}
		req, e := a.updateControlAuth(r)
		if e != nil {
			writeJSON(w, 403, updateprotocol.Response{Error: &updateprotocol.Error{Code: "AUTH_STALE", Message: "宿主授权已失效"}})
			return
		}
		action := req.Action
		if action == "preflight" || action == "revalidate" || action == "drain" {
			row, e := a.DB.One(r.Context(), "SELECT username FROM account_ids WHERE id=?", req.Actor.ID)
			if e != nil || row == nil {
				reply(nil, errors.New("actor missing"))
				return
			}
			p, e := a.Security.ResolveActor(r.Context(), row.String("username"))
			if e != nil || p.Role != "owner" || p.SecurityVersion != req.Actor.SecurityVersion || p.PermissionsVersion != req.Actor.PermissionsVersion {
				reply(nil, errors.New("actor stale"))
				return
			}
			if req.Actor.GrantID != "" {
				p.AgentGrantID = req.Actor.GrantID
				p.AgentOperation = req.Actor.Operation
				p.AgentApprovalID = req.Actor.AgentPlanID
				if e = a.Security.AuthorizeAgentOperation(r.Context(), p, p.AgentOperation); e != nil {
					reply(nil, e)
					return
				}
				if e = a.Agents.ApprovalCheck(r.Context(), p); e != nil {
					reply(nil, e)
					return
				}
				if _, e = a.Security.AgentGrantFor(r.Context(), p); e != nil {
					reply(nil, e)
					return
				}
			}
		}
		switch action {
		case "probe":
			if e = a.DB.CheckSchema(r.Context()); e != nil {
				reply(nil, e)
				return
			}
			if e = a.DB.ValidateUpdateData(r.Context()); e != nil {
				reply(nil, e)
				return
			}
			if e = a.Security.ValidateUpdateKeyMaterial(r.Context()); e != nil {
				reply(nil, e)
				return
			}
			if e = a.Themes.VerifyUpdateSnapshot(r.Context()); e != nil {
				reply(nil, e)
				return
			}
			root := a.options.Assets.Root
			if root == "" {
				root = filepath.Join(a.options.DataDir, "assets")
			}
			if e = a.Assets.VerifyBackupFiles(r.Context(), root); e != nil {
				reply(nil, e)
				return
			}
			var bindings map[string]string
			if a.options.Executors != nil {
				bindings, e = a.options.Executors.VerifyBindings(r.Context())
				if e != nil {
					reply(nil, e)
					return
				}
			}
			v, e := a.updateIdentity(r)
			if v != nil {
				v["runtimeBindings"] = bindings
				v["validated"] = true
			}
			reply(v, e)
		case "preflight", "revalidate", "identity":
			v, e := a.updateIdentity(r)
			reply(v, e)
		case "drain":
			gate, e := a.readUpdateGate()
			if e != nil || !gate.Maintenance || gate.Generation != a.options.Updates.Generation {
				reply(nil, errors.New("durable maintenance intent required"))
				return
			}
			a.DB.Maintenance.Close()
			if e = a.DB.Maintenance.Wait(r.Context()); e != nil {
				reply(nil, e)
				return
			}
			// No unfinished old-runtime jobs cross the version boundary. The updater may
			// retry after existing business reconciliation, but must never invent success.
			for _, q := range []string{
				"SELECT count(*) n FROM deployments WHERE state IN ('uploading','verifying','unknown')",
				"SELECT count(*) n FROM asset_jobs WHERE state IN ('processing','uploading','scanning','unknown')",
				"SELECT count(*) n FROM go_executor_tasks WHERE state NOT IN ('accepted','failed','cancelled','released') OR acknowledged=0",
			} {
				row, e := a.DB.One(r.Context(), q)
				if e != nil || row.Int("n") > 0 {
					reply(nil, errors.New("unfinished tasks"))
					return
				}
			}
			a.DB.ExecutionMaintenance.Close()
			if e = a.DB.ExecutionMaintenance.Wait(r.Context()); e != nil {
				reply(nil, e)
				return
			}
			if e = a.DB.FreezeWrites(r.Context()); e != nil {
				reply(nil, e)
				return
			}
			v, e := a.updateIdentity(r)
			if v != nil {
				v["drained"] = true
			}
			reply(v, e)
		case "commit", "resume":
			gate, e := a.readUpdateGate()
			if e != nil || gate.Maintenance || gate.Generation != a.options.Updates.Generation || (action == "commit" && !gate.Committed) {
				reply(nil, errors.New("durable gate does not permit writes"))
				return
			}
			a.DB.ExecutionMaintenance.Open()
			a.DB.Maintenance.Open()
			v, e := a.updateIdentity(r)
			reply(v, e)
		default:
			reply(nil, errors.New("unknown control action"))
		}
	})
}

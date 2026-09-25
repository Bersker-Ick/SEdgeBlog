package updater

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	SignatureHeader  = "X-Sedge-Update-Signature"
	maxUpdaterNonces = 10000
)

type Client struct {
	socket, credential, instance, epoch string
	http                                *http.Client
	EpochFile                           string
}

func NewClient(socketPath, credentialFile, instanceID, epoch string) *Client {
	return &Client{socket: socketPath, credential: credentialFile, instance: instanceID, epoch: epoch, http: &http.Client{Timeout: 20 * time.Minute, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}}}}
}
func sign(secret, raw []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(raw)
	return hex.EncodeToString(m.Sum(nil))
}
func (c *Client) Call(ctx context.Context, action string, actor updateprotocol.Actor, payload any) (json.RawMessage, error) {
	p, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	epoch := c.epoch
	if c.EpochFile != "" {
		data, err := os.ReadFile(c.EpochFile)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(data, &epoch) != nil {
			return nil, fault("AUTH_STALE")
		}
	}
	r := updateprotocol.Request{InstanceID: c.instance, InstallationEpoch: epoch, RequestID: uuid.NewString(), Action: action, Actor: actor, Payload: p, IssuedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(5 * time.Minute).Format(time.RFC3339), Nonce: uuid.NewString()}
	raw, _ := json.Marshal(r)
	secret, err := os.ReadFile(c.credential)
	if err != nil {
		return nil, fault("AUTH_STALE")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://updater/v1/"+action, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set(SignatureHeader, sign(secret, raw))
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out updateprotocol.Response
	if err = json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, out.Error
	}
	return out.Data, nil
}

func (s *Server) reserveNonce(nonce string, expires time.Time) error {
	s.nonceMu.Lock()
	defer s.nonceMu.Unlock()
	now := time.Now()
	if s.nonceCleaned.IsZero() || now.Sub(s.nonceCleaned) >= time.Minute {
		count, err := s.Engine.Store.PruneExpired("nonces", now)
		if err != nil {
			return err
		}
		s.nonceCount = count
		s.nonceCleaned = now
	}
	if s.nonceCount >= maxUpdaterNonces {
		return errors.New("update nonce capacity exceeded")
	}
	if err := s.Engine.Store.Once("nonces/"+nonce+".json", []byte(expires.UTC().Format(time.RFC3339))); err != nil {
		return err
	}
	s.nonceCount++
	return nil
}

type Server struct {
	Engine                            *Engine
	InstanceID, Epoch, CredentialFile string
	Progress                          *Progress
	ReadOnly                          bool
	nonceMu                           sync.Mutex
	nonceCount                        int
	nonceCleaned                      time.Time
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/") {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	secret, err := os.ReadFile(s.CredentialFile)
	if err != nil || !hmac.Equal([]byte(sign(secret, raw)), []byte(r.Header.Get(SignatureHeader))) {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	epoch := s.Epoch
	var registered Registration
	if s.Engine.Store.Read("registration.json", &registered) == nil {
		epoch = registered.Epoch
	}
	var q updateprotocol.Request
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&q) != nil || q.InstanceID != s.InstanceID || q.InstallationEpoch != epoch || q.Action != strings.TrimPrefix(r.URL.Path, "/v1/") {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	issued, e1 := time.Parse(time.RFC3339, q.IssuedAt)
	expires, e2 := time.Parse(time.RFC3339, q.ExpiresAt)
	now := time.Now()
	if e1 != nil || e2 != nil || issued.After(now.Add(30*time.Second)) || expires.Before(now) || expires.Sub(issued) > 5*time.Minute {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	if _, err = uuid.Parse(q.Nonce); err != nil {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	if err = s.reserveNonce(q.Nonce, expires); err != nil {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	if s.ReadOnly && q.Action != "progress-read" && q.Action != "progress-exchange" && q.Action != "progress-logout" {
		s.respond(w, nil, fault("AUTH_STALE"))
		return
	}
	result, err := s.Dispatch(r.Context(), q.Action, q.Actor, q.Payload)
	if err == nil {
		if download, ok := result.(*ThemeDownload); ok {
			defer download.File.Close()
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("X-Sedge-Archive-SHA256", download.ArchiveDigest)
			w.Header().Set("X-Sedge-Package-Digest", download.PackageDigest)
			io.Copy(w, download.File)
			return
		}
	}
	s.respond(w, result, err)
}
func (s *Server) respond(w http.ResponseWriter, data any, err error) {
	out := updateprotocol.Response{}
	if err != nil {
		v, ok := err.(*updateprotocol.Error)
		if !ok {
			v = &updateprotocol.Error{Code: "UPDATE_FAILED", Message: "更新操作未完成，请查看维护记录"}
		}
		out.Error = v
		w.WriteHeader(http.StatusConflict)
	} else {
		out.Data, _ = json.Marshal(data)
	}
	json.NewEncoder(w).Encode(out)
}
func (s *Server) Dispatch(ctx context.Context, action string, a updateprotocol.Actor, raw json.RawMessage) (any, error) {
	var p struct {
		OperationID           string `json:"operationId"`
		PlanID                string `json:"planId"`
		Digest                string `json:"digest"`
		ReleaseID             string `json:"releaseId"`
		BaseGeneration        string `json:"baseGeneration"`
		SourceProfileRevision int64  `json:"sourceProfileRevision"`
		Mode                  string `json:"mode"`
		Ticket                string `json:"ticket"`
		Capability            string `json:"capability"`
		Kind                  string `json:"kind"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil, fault("PLAN_STALE")
	}
	e := s.Engine
	if e.pendingRecovery() && !contains([]string{"status", "operation", "verify", "diagnose", "agent-reconcile", "recovery-plan", "recover", "repair-plan", "repair", "source-list", "progress-grant", "progress-read", "progress-exchange", "progress-logout"}, action) {
		return nil, fault("RECOVERY_REQUIRED")
	}
	switch action {
	case "policy":
		return e.SetPolicy(a, raw)
	case "status":
		var current Generation
		if err := e.Store.Read("active.json", &current); err != nil {
			return map[string]any{"managed": false, "enabled": false, "blockers": []string{"需要在服务器启用在线更新"}}, nil
		}
		var op *Operation
		e.mu.Lock()
		active := e.active
		profile := e.Profile
		e.mu.Unlock()
		var cat any = []any{}
		var checkedAt string
		if profile.Enabled {
			e.Store.Read("catalog.json", &cat)
			e.Store.Read("last-check.json", &checkedAt)
		}
		policy := e.Policy()
		if active != "" {
			v, err := e.Operation(active, a)
			if err == nil {
				op = &v
			}
		}
		return map[string]any{"managed": true, "enabled": profile.Enabled, "current": current.Baseline, "policy": policy, "sourceProfile": profile, "releases": cat, "sourceProfileRevision": profile.Revision, "lastCheckedAt": checkedAt, "activeOperation": op, "blockers": func() []string {
			if e.pendingRecovery() {
				return []string{"需要在服务器核对恢复记录"}
			}
			return []string{}
		}()}, nil
	case "check", "theme-list":
		e.mu.Lock()
		defer e.mu.Unlock()
		cat, err := e.checkedCatalog(ctx, a)
		if err != nil {
			return nil, err
		}
		e.Store.Put("catalog.json", catalogProjection(cat.Releases))
		e.Store.Put("last-check.json", cat.ObservedAt)
		if action == "theme-list" {
			releases := []any{}
			for _, v := range cat.Releases {
				if v.Kind == "theme" {
					row := releaseProjection(v)
					row["themeId"] = v.ThemeID
					row["packageDigest"] = v.PackageDigest
					baseline, baselineErr := e.Runtime.Baseline(ctx)
					blocks := []string{"当前系统暂不可核对"}
					if baselineErr == nil {
						blocks = themeBlockers(v, baseline)
					}
					row["compatible"] = len(blocks) == 0
					row["blockers"] = blocks
					row["sourceProfileRevision"] = e.Profile.Revision
					releases = append(releases, row)
				}
			}
			return map[string]any{"releases": releases}, nil
		}
		return cat, nil
	case "plan":
		return e.PlanFor(ctx, a, p.OperationID, p.ReleaseID, p.BaseGeneration)
	case "agent-reconcile":
		return e.AgentReconcile(a)
	case "analyze":
		e.mu.Lock()
		defer e.mu.Unlock()
		b, err := e.Runtime.Baseline(ctx)
		if err != nil {
			return nil, err
		}
		cat, err := e.checkedCatalog(ctx, a)
		if err != nil {
			return nil, err
		}
		release := p.ReleaseID
		for _, r := range cat.Releases {
			if r.ID == release && r.Kind == "theme" {
				return e.AnalyzeTheme(ctx, a, release)
			}
		}
		if release == "" {
			for _, r := range cat.Releases {
				if r.Kind == "system" && !r.Revoked && contains(r.FromVersions, b.Version) {
					release = r.ID
					break
				}
			}
		}
		plan, err := e.Plan(ctx, a, release, b.Generation)
		if err != nil {
			return nil, err
		}
		return map[string]any{"current": b, "target": releaseProjection(plan.Release), "compatibility": len(plan.Blockers) == 0, "blockers": plan.Blockers, "changes": plan.Changes, "backupImpact": plan.BackupImpact, "observedAt": e.now()}, nil
	case "download":
		if p.PlanID == "" {
			b, err := e.Runtime.Baseline(ctx)
			if err != nil {
				return nil, err
			}
			plan, err := e.PlanFor(ctx, a, p.OperationID, p.ReleaseID, b.Generation)
			if err != nil {
				return nil, err
			}
			var input struct {
				ManifestDigest string `json:"manifestDigest"`
			}
			json.Unmarshal(raw, &input)
			if input.ManifestDigest != plan.ManifestDigest || p.SourceProfileRevision != plan.SourceProfileRevision {
				return nil, fault("PLAN_STALE")
			}
			p.PlanID = plan.PlanID
			p.Digest = plan.Digest
		}
		return e.Download(ctx, p.OperationID, p.PlanID, p.Digest, a)
	case "apply":
		o, err := e.Apply(ctx, p.OperationID, p.PlanID, p.Digest, a)
		return map[string]any{"operation": o}, err
	case "verify":
		return e.VerifyOperation(ctx, p.OperationID, a)
	case "operation", "diagnose":
		o, err := e.Operation(p.OperationID, a)
		if err != nil {
			return nil, err
		}
		if action == "diagnose" {
			return e.Diagnose(p.OperationID, a)
		}
		return o, nil
	case "progress-grant":
		if s.Progress == nil {
			return nil, fault("UPDATE_NOT_MANAGED")
		}
		if p.PlanID != "" {
			if _, err := e.readPlan(p.PlanID, p.Digest, a); err != nil {
				return nil, err
			}
			if err := s.Progress.Reserve(p.OperationID, p.PlanID, p.Digest, a); err != nil {
				return nil, err
			}
		} else if _, err := e.Operation(p.OperationID, a); err != nil {
			return nil, err
		}
		return s.Progress.Grant(p.OperationID, a, p.Kind)
	case "progress-read":
		return s.Progress.Read(p.Capability, p.OperationID, p.Kind)
	case "progress-exchange":
		return s.Progress.Exchange(p.Ticket)
	case "progress-logout":
		return map[string]bool{"ok": true}, s.Progress.Revoke(p.Capability)
	case "theme-plan":
		return e.ThemePlan(ctx, a, raw)
	case "theme-fetch":
		return e.ThemeFetch(ctx, a, raw)
	case "source-plan":
		return e.SourcePlan(ctx, a, raw)
	case "source-apply", "repair", "recover":
		if action == "recover" {
			var input struct {
				RecoveryPlanID string `json:"recoveryPlanId"`
			}
			if json.Unmarshal(raw, &input) != nil {
				return nil, fault("PLAN_STALE")
			}
			p.PlanID = input.RecoveryPlanID
		}
		return e.ExecuteAction(ctx, p.OperationID, p.PlanID, p.Digest, a)
	case "recovery-plan":
		return e.RecoveryPlan(ctx, a, raw)
	case "repair-plan":
		return e.RepairPlan(ctx, a, raw)
	case "source-list":
		return e.SourceList(a)
	case "source-probe":
		return e.ProbeSource(ctx, a, raw)
	case "cancel":
		e.mu.Lock()
		defer e.mu.Unlock()
		o, err := e.Operation(p.OperationID, a)
		if err != nil {
			return nil, err
		}
		if cancel := e.downloads[p.OperationID]; cancel != nil {
			if err = e.Store.Put("plans/"+o.PlanID+"/cancelled.json", map[string]string{"operationId": o.OperationID}); err != nil {
				return nil, err
			}
			cancel()
			o.Phase = "cancelling"
			return o, e.save(&o)
		}
		if e.active == p.OperationID {
			return nil, fault("UPDATE_BUSY")
		}
		if !contains([]string{"planned", "prepared", "awaiting_approval"}, o.Phase) {
			return nil, fault("UPDATE_BUSY")
		}
		if err = e.Store.Put("plans/"+o.PlanID+"/cancelled.json", map[string]string{"operationId": o.OperationID}); err != nil {
			return nil, err
		}
		o.Phase = "cancelled"
		return o, e.save(&o)
	default:
		return nil, &updateprotocol.Error{Code: "UPDATE_ACTION_UNAVAILABLE", Message: "此更新动作不可用"}
	}
}
func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

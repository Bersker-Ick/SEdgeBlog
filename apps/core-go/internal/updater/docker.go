package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Registration struct {
	GatewayEpochFile    string `json:"gatewayEpochFile,omitempty"`
	ExecutionInstanceID string `json:"executionInstanceId"`
	InstanceID          string `json:"instanceId"`
	Epoch               string `json:"installationEpoch"`
	Root                string `json:"root"`
	Project             string `json:"project"`
	CoreURL             string `json:"coreUrl"`
	CredentialFile      string `json:"credentialFile"`
	Template            string `json:"template"`
	TemplateDigest      string `json:"templateDigest"`
	Resources           string `json:"resources"`
	WriterLock          string `json:"writerLock"`
	GatewayOrigin       string `json:"gatewayOrigin"`
	Platform            string `json:"platform"`
	DockerBinary        string `json:"dockerBinary"`
}
type DockerRuntime struct {
	Store        *Store
	Registration Registration
}

func (d *DockerRuntime) command(ctx context.Context, args ...string) ([]byte, error) {
	bin := d.Registration.DockerBinary
	if bin == "" {
		bin = "docker"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, errors.New("managed Docker operation failed")
	}
	return out.Bytes(), nil
}
func (d *DockerRuntime) core(ctx context.Context, action string, a updateprotocol.Actor, p any) (map[string]any, error) {
	rawPayload, _ := json.Marshal(p)
	now := time.Now()
	q := updateprotocol.Request{InstanceID: d.Registration.InstanceID, InstallationEpoch: d.Registration.Epoch, Action: action, Actor: a, RequestID: uuid.NewString(), Nonce: uuid.NewString(), IssuedAt: now.UTC().Format(time.RFC3339), ExpiresAt: now.Add(5 * time.Minute).UTC().Format(time.RFC3339), Payload: rawPayload}
	raw, _ := json.Marshal(q)
	secret, err := os.ReadFile(d.Registration.CredentialFile)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", d.Registration.CoreURL+"/api/internal/updates/"+action, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set(SignatureHeader, sign(secret, raw))
	req.Header.Set("Content-Type", "application/json")
	if origin, parseErr := url.Parse(d.Registration.GatewayOrigin); parseErr == nil && origin.Host != "" {
		req.Host = origin.Host
		req.Header.Set("Origin", d.Registration.GatewayOrigin)
	}
	res, err := (&http.Client{Timeout: 11 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var v struct {
		Data  map[string]any        `json:"data"`
		Error *updateprotocol.Error `json:"error"`
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v); err != nil {
		return nil, err
	}
	if v.Error != nil {
		return nil, v.Error
	}
	if res.StatusCode >= 300 {
		return nil, errors.New("core maintenance rejected")
	}
	return v.Data, nil
}
func (d *DockerRuntime) Baseline(ctx context.Context) (Baseline, error) {
	var g Generation
	if err := d.Store.Read("active.json", &g); err != nil {
		return Baseline{}, err
	}
	v, err := d.core(ctx, "identity", updateprotocol.Actor{}, nil)
	if err != nil {
		return Baseline{}, err
	}
	raw, _ := json.Marshal(v)
	var b Baseline
	if err = json.Unmarshal(raw, &b); err != nil {
		return b, err
	}
	if b.InstanceID != g.InstanceID || b.Epoch != g.Epoch || b.Generation != g.Generation {
		return b, fault("PLAN_STALE")
	}
	if b.Version != g.Version || b.Platform != g.Platform {
		return b, errors.New("running release identity differs from active pointer")
	}
	return b, nil
}
func (d *DockerRuntime) Revalidate(ctx context.Context, a updateprotocol.Actor, b Baseline) error {
	v, err := d.core(ctx, "revalidate", a, b)
	if err != nil {
		return err
	}
	if blocked, ok := v["blockers"].([]any); ok && len(blocked) > 0 {
		return fault("UPDATE_BUSY")
	}
	raw, _ := json.Marshal(v)
	var current Baseline
	if json.Unmarshal(raw, &current) != nil || current.InstanceID != b.InstanceID || current.Epoch != b.Epoch || current.Generation != b.Generation || current.Version != b.Version || current.SchemaFingerprint != b.SchemaFingerprint || current.ConfigRevision != b.ConfigRevision || current.ResourceRevision != b.ResourceRevision || current.ThemeRevision != b.ThemeRevision || current.RuntimeDigest != b.RuntimeDigest || current.PublishedThemeRuntime != b.PublishedThemeRuntime || strings.Join(current.HistoricalBuildRuntimes, ",") != strings.Join(b.HistoricalBuildRuntimes, ",") {
		return fault("PLAN_STALE")
	}
	return nil
}
func (d *DockerRuntime) Drain(ctx context.Context, id string, actor updateprotocol.Actor) error {
	v, err := d.core(ctx, "drain", actor, map[string]any{"operationId": id})
	if err != nil {
		return err
	}
	if blocked, ok := v["blockers"].([]any); ok && len(blocked) > 0 {
		return &updateprotocol.Error{Code: "DRAIN_BLOCKED", Message: "仍有未完成任务，请先核对任务结果"}
	}
	return nil
}
func (d *DockerRuntime) compose(ctx context.Context, g Generation, args ...string) ([]byte, error) {
	if g.Compose == "" || !strings.HasPrefix(g.Compose, d.Store.root+string(os.PathSeparator)) {
		return nil, errors.New("unregistered generation")
	}
	all := []string{"compose", "--project-name", d.Registration.Project, "-f", g.Compose, "-f", d.Registration.Resources}
	return d.command(ctx, append(all, args...)...)
}
func (d *DockerRuntime) owned(ctx context.Context) ([]string, error) {
	raw, err := d.command(ctx, "ps", "-aq", "--filter", "label=com.docker.compose.project="+d.Registration.Project)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(raw))
	for _, id := range ids {
		out, er := d.command(ctx, "inspect", id)
		if er != nil {
			return nil, er
		}
		var data []struct {
			Config struct{ Labels map[string]string }
			State  struct{ Running bool }
		}
		if json.Unmarshal(out, &data) != nil || len(data) != 1 || data[0].Config.Labels["io.sedge.instance"] != d.Registration.InstanceID {
			return nil, errors.New("container ownership mismatch")
		}
	}
	return ids, nil
}
func (d *DockerRuntime) Stop(ctx context.Context, g Generation) error {
	if err := d.stopWarm(ctx); err != nil {
		return err
	}
	ids, err := d.owned(ctx)
	if err != nil {
		return err
	}
	if _, err = d.compose(ctx, g, "stop", "--timeout", "45"); err != nil {
		return err
	}
	for _, id := range ids {
		out, er := d.command(ctx, "inspect", "--format", "{{.State.Running}}", id)
		if er != nil || strings.TrimSpace(string(out)) != "false" {
			return errors.New("writer termination not confirmed")
		}
	}
	return nil
}
func acquireWriter(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("database writer lease still held")
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
func (d *DockerRuntime) Checkpoint(ctx context.Context, g Generation, id string) (string, error) {
	unlock, err := acquireWriter(d.Registration.WriterLock)
	if err != nil {
		return "", err
	}
	defer unlock()
	root := filepath.Join(d.Store.root, "checkpoints", id)
	if err = os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	target := filepath.Join(root, "blog.sqlite")
	if err = backupSQLite(ctx, g.Database, target); err != nil {
		return "", err
	}
	for _, name := range []string{"config", "credentials", "console", "data"} {
		source := filepath.Join(d.Registration.Root, name)
		if name == "config" && g.ConfigDirectory != "" {
			source = g.ConfigDirectory
		}
		if err = copyTree(source, filepath.Join(root, name), func(path string) bool {
			return strings.Contains(path, "/db-generations/") || strings.HasSuffix(path, "/blog.sqlite") || strings.HasSuffix(path, "/blog.sqlite-wal") || strings.HasSuffix(path, "/blog.sqlite-shm")
		}); err != nil {
			return "", err
		}
	}
	var manifest map[string]string = map[string]string{}
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			f, er := os.Open(path)
			if er != nil {
				return er
			}
			h := sha256.New()
			_, er = io.Copy(h, f)
			f.Close()
			if er != nil {
				return er
			}
			rel, _ := filepath.Rel(root, path)
			manifest[rel] = hex.EncodeToString(h.Sum(nil))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if err = syncTree(root); err != nil {
		return "", err
	}
	if err = d.Store.Put("checkpoints/"+id+"/manifest.json", manifest); err != nil {
		return "", err
	}
	return target, nil
}
func backupSQLite(ctx context.Context, source, dest string) error {
	if st, err := os.Lstat(source); err != nil || !st.Mode().IsRegular() {
		return errors.New("checkpoint source missing or unsafe")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		return errors.New("checkpoint destination already exists")
	}
	src, err := sql.Open("sqlite3", "file:"+url.PathEscape(source)+"?mode=ro")
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := sql.Open("sqlite3", dest)
	if err != nil {
		return err
	}
	defer dst.Close()
	sc, err := src.Conn(ctx)
	if err != nil {
		return err
	}
	defer sc.Close()
	dc, err := dst.Conn(ctx)
	if err != nil {
		return err
	}
	defer dc.Close()
	err = dc.Raw(func(d any) error {
		return sc.Raw(func(s any) error {
			b, e := d.(*sqlite3.SQLiteConn).Backup("main", s.(*sqlite3.SQLiteConn), "main")
			if e != nil {
				return e
			}
			defer b.Close()
			done, e := b.Step(-1)
			if e != nil {
				return e
			}
			if !done {
				return errors.New("checkpoint incomplete")
			}
			return b.Finish()
		})
	})
	if err != nil {
		return err
	}
	// Backup copies the source journal-mode header. A standalone WAL-mode copy
	// without sidecars cannot be opened from the read-only candidate probe mount.
	// Normalize only this isolated destination; the live source stays in WAL mode.
	var journalMode string
	if err = dc.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&journalMode); err != nil || strings.ToLower(journalMode) != "delete" {
		return errors.New("checkpoint journal normalization failed")
	}
	var integrity string
	if err = dst.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return errors.New("checkpoint integrity failed")
	}
	if err = os.Chmod(dest, 0600); err != nil {
		return err
	}
	f, err := os.Open(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = f.Sync(); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(dest))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
func copyTree(source, dest string, skip func(string) bool) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if skip != nil && skip(path) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("checkpoint contains nonregular file")
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		defer input.Close()
		output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(output, input)
		if err == nil {
			err = output.Sync()
		}
		ce := output.Close()
		if err == nil {
			err = ce
		}
		return err
	})
}
func (d *DockerRuntime) Candidate(ctx context.Context, old Generation, b updatefeed.Bundle, checkpoint string) (Generation, error) {
	id := uuid.NewString()
	g := Generation{Baseline: old.Baseline, Images: b.Images, Previous: old.Generation}
	g.Generation = id
	g.Version = b.Release.Version
	g.Schema = b.Release.TargetSchema
	g.SchemaFingerprint = b.Release.DatabaseMigration.ToFingerprint
	g.Database = filepath.Join(d.Registration.Root, "data", "db-generations", id, "blog.sqlite")
	if len(b.Images) != 5 {
		return g, errors.New("complete verified image set required")
	}
	if err := os.MkdirAll(filepath.Dir(g.Database), 0700); err != nil {
		return g, err
	}
	if err := backupSQLite(ctx, checkpoint, g.Database); err != nil {
		return g, err
	}
	if err := os.Chown(filepath.Dir(g.Database), 1000, 1000); err != nil {
		return g, err
	}
	if err := os.Chown(g.Database, 1000, 1000); err != nil {
		return g, err
	}
	templatePath := old.Compose
	expectedTemplateDigest := old.ComposeDigest
	if templatePath == "" {
		templatePath = d.Registration.Template
		expectedTemplateDigest = d.Registration.TemplateDigest
	}
	template, err := os.ReadFile(templatePath)
	if err != nil || expectedTemplateDigest == "" || digest(template) != expectedTemplateDigest {
		return g, errors.New("managed template changed")
	}
	var document map[string]any
	if json.Unmarshal(template, &document) != nil {
		return g, errors.New("invalid managed template")
	}
	services, ok := document["services"].(map[string]any)
	if !ok {
		return g, errors.New("invalid services")
	}
	for name, role := range map[string]string{"core": "core", "controller": "runner"} {
		service, ok := services[name].(map[string]any)
		if !ok {
			return g, errors.New("missing managed service")
		}
		service["image"] = b.Images[role]
		service["labels"] = map[string]string{"io.sedge.instance": g.InstanceID, "io.sedge.generation": id}
		if name == "core" {
			env := service["environment"].(map[string]any)
			env["SEDGE_DB"] = "/database/blog.sqlite"
			env["SEDGE_UPDATE_GENERATION"] = id
			env["SEDGE_GENERATION"] = id
			volumes := service["volumes"].([]any)
			found := false
			for _, v := range volumes {
				m, ok := v.(map[string]any)
				if ok && m["target"] == "/database" {
					m["source"] = filepath.Dir(g.Database)
					found = true
				}
			}
			if !found {
				return g, errors.New("managed database mount missing")
			}
		}
	}
	if err = d.candidateConfig(ctx, &g, b, document, old.ConfigDirectory); err != nil {
		return g, err
	}
	g.Compose = filepath.Join(d.Store.root, "generations", id, "compose.json")
	raw, _ := json.Marshal(document)
	g.ComposeDigest = digest(raw)
	if err = d.Store.PutBytes("generations/"+id+"/compose.json", raw); err != nil {
		return g, err
	}
	if err = d.Store.Put("generations/"+id+"/generation.json", g); err != nil {
		return g, err
	}
	_, err = d.command(ctx, "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--user=1000:1000", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m", "--mount", "type=bind,src="+filepath.Dir(g.Database)+",dst=/database", "--mount", "type=bind,src="+filepath.Dir(d.Registration.WriterLock)+",dst=/update-channel", "--env", "SEDGE_UPDATE_WRITER_LOCK=/update-channel/writer.lock", b.Images["core"], "update-candidate", "--db=/database/blog.sqlite")
	return g, err
}
func (d *DockerRuntime) Start(ctx context.Context, g Generation) error {
	if g.Epoch != "" && g.Epoch != d.Registration.Epoch {
		d.Registration.Epoch = g.Epoch
		if err := d.Store.Put("registration.json", d.Registration); err != nil {
			return err
		}
		if err := WriteGatewayEpoch(d.Registration.GatewayEpochFile, g.Epoch); err != nil {
			return err
		}
	}
	if _, err := d.owned(ctx); err != nil {
		return err
	}
	return d.startVerifiedGeneration(ctx, g)
}

// Enable calls this only after checking installer ownership, exact images and
// stopping the original stack. Ordinary Start must pass managed ownership first.
func (d *DockerRuntime) startVerifiedGeneration(ctx context.Context, g Generation) error {
	if _, err := d.compose(ctx, g, "up", "-d", "--force-recreate", "--no-build", "--pull", "never", "--no-deps", "controller"); err != nil {
		return err
	}
	if err := d.waitController(ctx, g); err != nil {
		return err
	}
	_, err := d.compose(ctx, g, "up", "-d", "--force-recreate", "--no-build", "--pull", "never", "--no-deps", "core")
	return err
}
func (d *DockerRuntime) Verify(ctx context.Context, g Generation) error {
	for role, image := range g.Images {
		out, err := d.command(ctx, "image", "inspect", "--format", "{{.Id}}", image)
		if err != nil || strings.TrimSpace(string(out)) != image {
			return fmt.Errorf("verified %s image missing", role)
		}
	}
	running, err := d.command(ctx, "ps", "-q", "--filter", "label=com.docker.compose.project="+d.Registration.Project)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(running)) != "" {
		var last error
		for attempt := 0; attempt < 45; attempt++ {
			last = d.verifyRunning(ctx, g)
			if last == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		return last
	}
	out, err := d.command(ctx, "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--user=1000:1000", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m", "--mount", "type=bind,src="+filepath.Dir(g.Database)+",dst=/database,readonly", g.Images["core"], "update-inspect", "--db=/database/blog.sqlite")
	if err != nil {
		return err
	}
	var report struct {
		Valid             bool   `json:"valid"`
		Schema            int    `json:"schema"`
		SchemaFingerprint string `json:"schemaFingerprint"`
		ReleaseVersion    string `json:"releaseVersion"`
	}
	if json.Unmarshal(out, &report) != nil || !report.Valid || report.ReleaseVersion != g.Version || report.Schema != g.Schema || g.SchemaFingerprint != "" && report.SchemaFingerprint != g.SchemaFingerprint {
		return errors.New("candidate schema probe mismatch")
	}
	return nil
}
func (d *DockerRuntime) Open(ctx context.Context, g Generation) error {
	action := "resume"
	var gate map[string]any
	if d.Store.Read("maintenance.json", &gate) == nil && gate["committed"] == true {
		action = "commit"
	}
	var last error
	for i := 0; i < 30; i++ {
		_, last = d.core(ctx, action, updateprotocol.Actor{}, map[string]any{"generation": g.Generation})
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return last
}

func syncTree(root string) error {
	dirs := []string{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		f, err := os.Open(dirs[i])
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

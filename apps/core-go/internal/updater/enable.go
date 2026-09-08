package updater

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/google/uuid"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Enable is a local host action. The installer owns Root; the baseline must match
// an authenticated release including all five local image/config identities.
func Enable(ctx context.Context, root, releaseID string, feed Feed) (reg Registration, retErr error) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return reg, errors.New("enable requires Linux host root")
	}
	store, err := OpenStore(filepath.Join(root, "updates"))
	if err != nil {
		return reg, err
	}
	f, err := os.Open(root)
	if err != nil {
		return reg, err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return reg, err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	lock, err := store.Lock()
	if err != nil {
		return reg, err
	}
	defer lock.Close()
	store.GateFile = filepath.Join(root, "update-gate", "maintenance.json")
	var enableState enableRecoveryState
	stateErr := store.Read("enable-state.json", &enableState)
	regErr := store.Read("registration.json", &reg)
	if regErr == nil {
		if reg.Root != root {
			return reg, errors.New("registered root mismatch")
		}
		if stateErr != nil {
			return reg, errors.New("registered enable state unavailable")
		}
		if enableState.Phase == "succeeded" {
			return reg, nil
		}
		if enableState.Phase != "committed" {
			return reg, errors.New("registered enable requires host reconciliation")
		}
		return reg, resumeCommittedEnable(ctx, store, reg, &DockerRuntime{Store: store, Registration: reg}, enableState)
	}
	if !os.IsNotExist(regErr) {
		return reg, regErr
	}
	if stateErr == nil && enableState.Phase == "committed" {
		if err = store.Read("enable-registration.json", &reg); err != nil || reg.Root != root {
			return reg, errors.New("committed enable registration needs host recovery")
		}
		if err = store.Put("registration.json", reg); err != nil {
			return reg, err
		}
		return reg, resumeCommittedEnable(ctx, store, reg, &DockerRuntime{Store: store, Registration: reg}, enableState)
	}
	if stateErr != nil && !os.IsNotExist(stateErr) {
		return reg, stateErr
	}
	var installation struct {
		ID     string `json:"id"`
		Root   string `json:"root"`
		Origin string `json:"origin"`
		Port   int    `json:"port"`
	}
	raw, err := os.ReadFile(filepath.Join(root, "installation.json"))
	if err != nil || json.Unmarshal(raw, &installation) != nil || installation.Root != root || installation.ID == "" {
		return reg, errors.New("installer ownership required")
	}
	var local map[string]string
	raw, err = os.ReadFile(filepath.Join(root, "images.json"))
	if err != nil || json.Unmarshal(raw, &local) != nil || len(local) != 5 {
		return reg, errors.New("installer image mapping required")
	}
	catalog, err := feed.Check(ctx)
	if err != nil {
		return reg, err
	}
	var release updatefeed.Release
	for _, r := range catalog.Releases {
		if r.ID == releaseID && r.Kind == "system" && !r.Revoked {
			release = r
		}
	}
	if release.ID == "" {
		return reg, errors.New("trusted baseline release required")
	}
	cache := &Engine{Store: store}
	peak, err := cacheDownloadPeak(release, "linux/"+runtime.GOARCH)
	if err != nil {
		return reg, err
	}
	if err = cache.ensureCacheSpace(cache.Policy().MaxCacheBytes, peak, map[string]bool{filepath.Join(store.root, "staging", "enable"): true}); err != nil {
		return reg, err
	}
	var bundle updatefeed.Bundle
	if expected, ok := feed.(interface {
		DownloadExpectedWithBudget(context.Context, string, string, string, int64) (updatefeed.Bundle, error)
	}); ok {
		bundle, err = expected.DownloadExpectedWithBudget(ctx, releaseID, release.ManifestDigest, filepath.Join(store.root, "staging", "enable"), cache.Policy().MaxDownloadBytes)
	} else {
		bundle, err = feed.Download(ctx, releaseID, filepath.Join(store.root, "staging", "enable"))
	}
	if err != nil {
		return reg, err
	}
	for role, image := range local {
		if bundle.Images[role] != image {
			return reg, errors.New("installed image is not signed baseline")
		}
	}
	reg = Registration{InstanceID: uuid.NewString(), Epoch: uuid.NewString(), Root: root, Project: "sedge-" + installation.ID, CoreURL: "http://127.0.0.1:" + itoa(installation.Port), CredentialFile: filepath.Join(root, "update-channel", "channel.key"), Template: filepath.Join(store.root, "template.json"), Resources: filepath.Join(root, "compose.resources.yml"), WriterLock: filepath.Join(root, "update-channel", "writer.lock"), GatewayOrigin: installation.Origin, Platform: "linux/" + runtime.GOARCH}
	var execution struct {
		InstanceID string `json:"instanceId"`
	}
	input, _ := os.ReadFile(filepath.Join(root, "instance.json"))
	if json.Unmarshal(input, &execution) != nil || execution.InstanceID == "" {
		return reg, errors.New("execution instance missing")
	}
	reg.ExecutionInstanceID = execution.InstanceID
	if _, err = url.ParseRequestURI(reg.CoreURL); err != nil {
		return reg, err
	}
	for _, name := range []string{"update-channel", "update-gate", "update-control", "update-progress"} {
		directory := filepath.Join(root, name)
		if st, statErr := os.Lstat(directory); statErr == nil && (st.Mode()&os.ModeSymlink != 0 || !st.IsDir()) {
			return reg, errors.New("invalid shared update directory")
		}
		if err = os.MkdirAll(directory, 0750); err != nil {
			return reg, err
		}
		if err = os.Chown(directory, 0, 1000); err != nil {
			return reg, err
		}
		if err = os.Chmod(directory, 0750); err != nil {
			return reg, err
		}
	}
	store.GateFile = filepath.Join(root, "update-gate", "maintenance.json")
	channel := randomToken()
	if err = writeSharedFile(reg.CredentialFile, []byte(channel), 0640, 0, 1000); err != nil {
		return reg, err
	}
	if err = writeSharedFile(reg.WriterLock, nil, 0660, 0, 1000); err != nil {
		return reg, err
	}
	if err = store.Put("enable-registration.json", reg); err != nil {
		return reg, err
	}
	// Original compose is installer-produced. Verify running containers by exact
	// compose project and original image IDs before adding per-instance labels.
	raw, err = os.ReadFile(filepath.Join(root, "compose.json"))
	if err != nil {
		return reg, err
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return reg, errors.New("invalid compose")
	}
	services, ok := doc["services"].(map[string]any)
	if !ok || len(services) != 2 {
		return reg, errors.New("custom compose requires manual migration")
	}
	runtime := &DockerRuntime{Store: store, Registration: reg}
	ids, err := runtime.command(ctx, "ps", "-aq", "--filter", "label=com.docker.compose.project="+reg.Project)
	if err != nil {
		return reg, err
	}
	for _, id := range strings.Fields(string(ids)) {
		out, e := runtime.command(ctx, "inspect", id)
		if e != nil {
			return reg, e
		}
		var v []struct {
			Image  string
			Config struct{ Labels map[string]string }
		}
		if json.Unmarshal(out, &v) != nil || len(v) != 1 {
			return reg, errors.New("unverifiable container")
		}
		role := v[0].Config.Labels["com.docker.compose.service"]
		if role == "controller" {
			role = "runner"
		}
		if v[0].Image != local[role] {
			return reg, errors.New("custom running image")
		}
	}
	if _, err = runtime.command(ctx, "compose", "-f", filepath.Join(root, "compose.json"), "-f", reg.Resources, "stop", "--timeout", "45"); err != nil {
		return reg, err
	}
	committed := false
	defer func() {
		if retErr == nil || committed {
			return
		}
		recoveryCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if recoveryErr := runtime.restoreBootstrap(recoveryCtx, local); recoveryErr != nil {
			retErr = errors.New("enable failed; original business service recovery requires host inspection")
			_ = store.Put("enable-state.json", map[string]any{"phase": "recovery_required", "at": time.Now().UTC()})
			return
		}
		if saveErr := store.Put("enable-state.json", map[string]any{"phase": "rolled_back", "businessVerified": true, "at": time.Now().UTC()}); saveErr != nil {
			retErr = saveErr
		}

	}()
	takeoverID := uuid.NewString()
	if err = store.Put("enable-state.json", map[string]any{"phase": "checkpointing", "operationId": takeoverID}); err != nil {
		return reg, err
	}
	checkpoint, err := runtime.Checkpoint(ctx, Generation{Database: filepath.Join(root, "data", "blog.sqlite")}, takeoverID)
	if err != nil {
		return reg, err
	}
	id := uuid.NewString()
	g := Generation{Baseline: Baseline{InstanceID: reg.InstanceID, Epoch: reg.Epoch, Generation: id, Version: release.Version, Platform: reg.Platform, Schema: release.TargetSchema, SchemaFingerprint: release.DatabaseMigration.ToFingerprint}, Images: local, Database: filepath.Join(root, "data", "db-generations", id, "blog.sqlite"), Compose: filepath.Join(store.root, "generations", id, "compose.json")}
	if err = os.MkdirAll(filepath.Dir(g.Database), 0700); err != nil {
		return reg, err
	}
	if err = backupSQLite(ctx, checkpoint, g.Database); err != nil {
		return reg, err
	}
	os.Chown(filepath.Dir(g.Database), 1000, 1000)
	os.Chown(g.Database, 1000, 1000)
	bind := func(source, target string, ro bool) map[string]any {
		return map[string]any{"type": "bind", "source": source, "target": target, "read_only": ro, "bind": map[string]bool{"create_host_path": false}}
	}
	for name, value := range services {
		service := value.(map[string]any)
		service["labels"] = map[string]string{"io.sedge.instance": reg.InstanceID, "io.sedge.generation": id}
		if name == "core" {
			env := service["environment"].(map[string]any)
			env["SEDGE_DB"] = "/database/blog.sqlite"
			env["SEDGE_UPDATE_SOCKET"] = "/update-control/control.sock"
			env["SEDGE_UPDATE_SECRET_FILE"] = "/update-channel/channel.key"
			env["SEDGE_UPDATE_INSTANCE_ID"] = reg.InstanceID
			env["SEDGE_UPDATE_INSTALLATION_EPOCH"] = reg.Epoch
			env["SEDGE_UPDATE_GENERATION"] = id
			env["SEDGE_RELEASE_VERSION"] = release.Version
			env["SEDGE_UPDATE_PLATFORM"] = reg.Platform
			env["SEDGE_UPDATE_WRITER_LOCK"] = "/update-channel/writer.lock"
			env["SEDGE_UPDATE_GATE_FILE"] = "/update-gate/maintenance.json"
			service["volumes"] = append(service["volumes"].([]any), bind(filepath.Dir(g.Database), "/database", false), bind(filepath.Join(root, "update-channel"), "/update-channel", false), bind(filepath.Join(root, "update-control"), "/update-control", true), bind(filepath.Join(root, "update-gate"), "/update-gate", true))
		}
	}
	raw, _ = json.Marshal(doc)
	reg.TemplateDigest = digest(raw)
	g.ComposeDigest = reg.TemplateDigest
	g.ConfigDirectory = filepath.Join(root, "config")
	if err = store.PutBytes("template.json", raw); err != nil {
		return reg, err
	}
	if err = store.PutBytes("generations/"+id+"/compose.json", raw); err != nil {
		return reg, err
	}
	if err = store.Put("active.json", g); err != nil {
		return reg, err
	}
	if err = store.Put("maintenance.json", map[string]any{"generation": id, "maintenance": true, "committed": false}); err != nil {
		return reg, err
	}
	if err = store.Put("enable-state.json", map[string]any{"phase": "switching", "generation": id, "operationId": takeoverID}); err != nil {
		return reg, err
	}
	if err = runtime.startVerifiedGeneration(ctx, g); err != nil {
		return reg, err
	}
	if err = runtime.Verify(ctx, g); err != nil {
		return reg, err
	}
	// Persist the final template binding before crossing the commit boundary.
	if err = store.Put("enable-registration.json", reg); err != nil {
		return reg, err
	}
	if err = store.Put("enable-state.json", map[string]any{"phase": "committed", "generation": id, "operationId": takeoverID}); err != nil {
		return reg, err
	}
	committed = true
	if err = store.Put("registration.json", reg); err != nil {
		return reg, err
	}
	if err = store.Put("maintenance.json", map[string]any{"generation": id, "maintenance": false, "committed": true}); err != nil {
		return reg, err
	}
	if err = runtime.Open(ctx, g); err != nil {
		return reg, err
	}
	if err = store.Put("enable-state.json", map[string]any{"phase": "succeeded", "generation": id, "operationId": takeoverID}); err != nil {
		return reg, err
	}
	return reg, nil
}
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

//go:build docker

package assets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dockerMediaIdentity(t *testing.T, tag string) (string, string) {
	t.Helper()
	b, e := exec.Command("docker", "image", "inspect", tag, "--format", "{{.Id}}").Output()
	if e != nil {
		t.Fatal("media test image required", tag, e)
	}
	id := strings.TrimSpace(string(b))
	b, e = exec.Command("docker", "run", "--rm", "--network=none", "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=33554432,mode=1777", "--tmpfs", "/work:rw,nosuid,nodev,noexec,size=134217728,mode=1777", id, "--version").Output()
	if e != nil {
		t.Fatal(e)
	}
	return id, strings.TrimSpace(string(b))
}
func realMediaManager(t *testing.T, s *Service, ctx context.Context, imageID, label string, historical ...string) *executor.Manager {
	t.Helper()
	budget, e := resources.Resolve([]byte("schemaVersion: 1\nprofile: standard\n"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	token := strings.Repeat("synthetic-token-", 4)
	digest := strings.TrimPrefix(imageID, "sha256:")
	template := runner.Template{Image: imageID, ExecutorDigest: digest}
	for _, old := range historical {
		template.HistoricalExecutors = append(template.HistoricalExecutors, runner.HistoricalExecutor{Image: old, ExecutorDigest: strings.TrimPrefix(old, "sha256:")})
	}
	controller, e := runner.Open(runner.Config{Root: filepath.Join(t.TempDir(), "controller"), Resources: budget, Templates: map[string]runner.Template{"media": template}, Tokens: map[string]string{"media-test": token}}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(controller.Handler())
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = controller.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done; server.Close(); controller.Close() })
	client, e := executor.New(executor.Options{URL: server.URL, InstanceID: "media-test", Token: token})
	if e != nil {
		t.Fatal(e)
	}
	revision := budget.Revision()
	manager := &executor.Manager{DB: s.DB, Root: filepath.Join(s.Root(), label), Bindings: map[string]executor.TemplateBinding{"media": {Client: client, ExecutorDigest: digest, ResourceRevision: revision, MaxInputBytes: int64(budget.Executors["media"].MaxInputBytes), MaxOutputBytes: int64(budget.Executors["media"].MaxOutputBytes)}}}
	if e = manager.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	return manager
}

type traceMediaManager struct {
	*executor.Manager
	t *testing.T
}

func (m *traceMediaManager) Await(ctx context.Context, id string) (string, error) {
	v, e := m.Manager.Await(ctx, id)
	if e != nil {
		m.t.Logf("native manager await: %v", e)
	}
	return v, e
}

type interruptedHandoff struct {
	FrozenMediaExecutor
	interrupted bool
}

func (e *interruptedHandoff) Await(ctx context.Context, id string) (string, error) {
	path, err := e.FrozenMediaExecutor.Await(ctx, id)
	if err != nil {
		return "", err
	}
	if !e.interrupted {
		e.interrupted = true
		return "", errors.New("synthetic lost business handoff after durable executor acceptance")
	}
	return path, nil
}
func TestDockerNativeAndLegacyAssetRecovery(t *testing.T) {
	s, p, _ := newAssetFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	native, version := dockerMediaIdentity(t, "sedge-media:migration-v2")
	legacy, oldVersion := dockerMediaIdentity(t, "sedge-media-legacy:migration-v2")
	s.options.ImageProcessorVersion = version
	manager := realMediaManager(t, s, ctx, native, "media-tasks", legacy)
	s.options.Executors = &traceMediaManager{manager, t}
	oldBinding := manager.Bindings["media"]
	oldBinding.ExecutorDigest = strings.TrimPrefix(legacy, "sha256:")
	old := &interruptedHandoff{FrozenMediaExecutor: FrozenMediaExecutor{Manager: manager, Binding: oldBinding}}
	s.options.LegacyExecutors = map[string]Executor{oldVersion: old}
	canvas := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			canvas.Set(x, y, color.NRGBA{uint8(x * 3), uint8(y * 4), 80, 255})
		}
	}
	var body bytes.Buffer
	if e := png.Encode(&body, canvas); e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(body.Bytes())
	input := map[string]any{"operationId": database.MustID(), "name": "docker.png", "mime": "image/png", "size": body.Len(), "sha256": hex.EncodeToString(sum[:])}
	media, e := s.UploadImage(ctx, p, bytes.NewReader(body.Bytes()), input)
	if e != nil || media["id"] == nil {
		rows, _ := s.DB.Query(ctx, "SELECT state,error_code,receipt FROM go_executor_tasks")
		t.Fatalf("native Docker authoring %v %v tasks=%v", media, e, rows)
	}
	op := database.MustID()
	input["operationId"] = op
	if _, e = s.CreateUpload(ctx, p, input); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReceivePart(ctx, p, op, 0, hex.EncodeToString(sum[:]), io.NopCloser(bytes.NewReader(body.Bytes()))); e != nil {
		t.Fatal(e)
	}
	receipt, e := s.CompleteUpload(ctx, p, op)
	if e != nil {
		t.Fatal(e)
	}
	job, e := s.DB.One(ctx, "SELECT j.id,v.* FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.id=?", receipt["jobId"])
	if e != nil {
		t.Fatal(e)
	}
	v, e := s.DB.One(ctx, "SELECT version_id FROM asset_jobs WHERE id=?", receipt["jobId"])
	if e != nil {
		t.Fatal(e)
	}
	binding, e := s.Binding(ctx, "version", v.String("version_id"))
	if e != nil {
		t.Fatal(e)
	}
	recipe, e := contracts.DecodeJSON([]byte(job.String("recipe")))
	if e != nil {
		t.Fatal(e)
	}
	identity, e := cryptox.LegacyJSONHash([]any{receipt["sourceId"], input["sha256"], recipe, oldVersion, bindingObject(binding)})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE asset_versions SET processor_version=?,identity=? WHERE id=?", oldVersion, identity, v["version_id"]); e != nil {
		t.Fatal(e)
	}
	jobID := receipt["jobId"].(string)
	if _, e = s.RunJob(ctx, jobID); e != nil {
		t.Fatal(e)
	}
	interrupted, e := s.Job(ctx, p, jobID)
	if e != nil || interrupted["state"] != "failed" || !old.interrupted {
		t.Fatalf("interrupted handoff %v %v", interrupted, e)
	}
	task, e := s.DB.One(ctx, "SELECT t.* FROM go_executor_tasks t JOIN asset_executor_jobs a ON a.execution_job_id=t.id WHERE a.asset_job_id=?", jobID)
	if e != nil || task.String("state") != "accepted" {
		t.Fatalf("accepted legacy receipt lost %v %v", task, e)
	}
	if task.String("executor_digest") != strings.TrimPrefix(legacy, "sha256:") || task.String("kind") != "media" {
		t.Fatal("legacy media execution did not freeze the retained image digest")
	}
	if _, e = s.RetryJob(ctx, p, jobID, false); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RunJob(ctx, jobID); e != nil {
		t.Fatal(e)
	}
	ready, e := s.Job(ctx, p, jobID)
	if e != nil || ready["state"] != "ready" {
		t.Fatalf("legacy recovery %v %v", ready, e)
	}
	same, e := s.DB.One(ctx, "SELECT t.id FROM go_executor_tasks t JOIN asset_executor_jobs a ON a.execution_job_id=t.id WHERE a.asset_job_id=?", jobID)
	if e != nil || same.String("id") != task.String("id") {
		t.Fatal("legacy recovery created second execution", e)
	}
	if e = s.VerifyBackupFiles(ctx, s.Root()); e != nil {
		t.Fatal(e)
	}
}

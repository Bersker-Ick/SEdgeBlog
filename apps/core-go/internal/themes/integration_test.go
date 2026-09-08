package themes

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	buildservice "github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
)

func TestActualThemeInstallPreviewAndAstroBuild(t *testing.T) {
	if os.Getenv("SEDGE_THEME_DOCKER_TEST") != "1" {
		t.Skip("set SEDGE_THEME_DOCKER_TEST=1 after building Dockerfile.executor")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	imageOut, e := exec.CommandContext(ctx, "docker", "image", "inspect", "sedge-executor:migration-v2", "--format={{.Id}}").Output()
	if e != nil {
		t.Fatal(e)
	}
	image := strings.TrimSpace(string(imageOut))
	describe, e := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL", "--memory", "384m", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=33554432,mode=1777", image, "--describe").Output()
	if e != nil {
		t.Fatal(e)
	}
	var runtime struct {
		RuntimeDigest string `json:"runtimeDigest"`
	}
	if e = json.Unmarshal(describe, &runtime); e != nil || len(runtime.RuntimeDigest) != 64 {
		t.Fatal("runtime descriptor unavailable", e)
	}
	t.Log("pinned image", image, "runtime", runtime.RuntimeDigest)
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "site.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	res, e := resources.Resolve([]byte("profile: compact"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	secret := strings.Repeat("t", 40)
	identity := runtime.RuntimeDigest
	c, e := runner.Open(runner.Config{Root: filepath.Join(root, "controller"), Resources: res, Templates: map[string]runner.Template{"build": {Image: image, ExecutorDigest: identity}}, Tokens: map[string]string{"theme-e2e": secret}}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	server := httptest.NewServer(c.Handler())
	defer server.Close()
	client, e := executor.New(executor.Options{URL: server.URL, InstanceID: "theme-e2e", Token: secret})
	if e != nil {
		t.Fatal(e)
	}
	manager := &executor.Manager{CurrentBuildRuntime: runtime.RuntimeDigest, DB: db, Root: filepath.Join(root, "executions"), Bindings: map[string]executor.TemplateBinding{"build": {Client: client, ExecutorDigest: identity, ResourceRevision: res.Revision(), MaxInputBytes: 48 << 20, MaxOutputBytes: 96 << 20}}}
	if e = manager.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	loop, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.Run(loop) }()
	defer func() {
		stop()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	s := &Service{DB: db, Root: filepath.Join(root, "themes"), BuiltinRoot: filepath.Join("../../../..", "themes"), RuntimeDigest: runtime.RuntimeDigest, DataDir: root, Executors: manager, PreviewPattern: "http://{id}.preview.localhost:4372"}
	if e = s.Ensure(ctx); e != nil {
		t.Fatalf("initialize themes: %#v", e)
	}
	row, e := db.One(ctx, "SELECT count(*) n FROM themes")
	if e != nil || row.Int("n") != 3 {
		t.Fatal("built-in themes not registered", e)
	}
	build := &buildservice.Service{DB: db, Executors: manager, AssetRoot: filepath.Join(root, "assets"), ThemeArchive: func(ctx context.Context, digest string) (string, error) {
		if _, e := s.ReadPackage(ctx, digest); e != nil {
			return "", e
		}
		return s.ArchivePath(digest)
	}}
	s.Build = build.Build
	s.MakeBundle = func(ctx context.Context, _ []Object, theme, identity, _ Object) (Object, error) {
		row, e := db.One(ctx, "SELECT value FROM settings WHERE id=1")
		if e != nil {
			return nil, e
		}
		settings, e := decode([]byte(row.String("value")))
		if e != nil {
			return nil, e
		}
		settings, e = contracts.ParseObject("SiteSettingsSchema", settings)
		if e != nil {
			return nil, e
		}
		bundle := Object{structField("schemaVersion", 2)}
		bundle = append(bundle, identity...)
		bundle = append(bundle, structField("theme", theme), structField("settings", settings), structField("contents", []any{}), structField("redirects", []any{}))
		return bundle, nil
	}
	state, e := db.One(ctx, "SELECT selected_digest,selection_revision FROM theme_state WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	preview, e := s.CreatePreview(ctx, PreviewInput{state.String("selected_digest"), 1, state.Int("selection_revision"), nil}, "")
	if e != nil {
		t.Fatal(e)
	}
	id := preview["id"].(string)
	ran, e := s.RunPreviewJob(ctx, nil)
	if e != nil || !ran {
		t.Fatalf("preview worker: %#v", e)
	}
	preview, e = s.Preview(ctx, id)
	if e != nil || preview["state"] != "ready" {
		receipt, _ := db.One(ctx, "SELECT * FROM theme_previews WHERE id=?", id)
		tasks, _ := db.Query(ctx, "SELECT kind,state,error_code FROM go_executor_tasks")
		t.Fatalf("preview failed %v %v receipt=%v tasks=%v", preview, e, receipt, tasks)
	}
	saved, e := db.One(ctx, "SELECT bundle,artifact_dir FROM theme_previews WHERE id=?", id)
	if e != nil {
		t.Fatal(e)
	}
	bundle, e := decode([]byte(saved.String("bundle")))
	if e != nil {
		t.Fatal(e)
	}
	artifact, e := buildservice.VerifyArtifact(saved.String("artifact_dir"), text(bundle, "releaseId"))
	if e != nil {
		t.Fatal(e)
	}
	if len(artifact.Manifest.Files) < 20 {
		t.Fatal("Astro output incomplete")
	}
	index, e := os.ReadFile(filepath.Join(artifact.Directory, "index.html"))
	if e != nil || !strings.Contains(string(index), "<!DOCTYPE html>") {
		t.Fatal("Astro HTML unavailable", e)
	}
	before, e := db.One(ctx, "SELECT count(*) n FROM go_executor_tasks")
	if e != nil {
		t.Fatal(e)
	}
	again, e := build.Build(ctx, bundle, artifact.Directory)
	if e != nil || again.Manifest.SHA256 != artifact.Manifest.SHA256 {
		t.Fatal("saved artifact recovery failed", e)
	}
	after, _ := db.One(ctx, "SELECT count(*) n FROM go_executor_tasks")
	if before.Int("n") != after.Int("n") {
		t.Fatal("saved artifact triggered another executor")
	}
	access, e := s.PreviewAccess(ctx, id, "")
	if e != nil || access["url"] == "" {
		t.Fatal("private preview entry unavailable", e)
	}
	t.Logf("3 builtins inspected by Node in restricted tasks; Astro preview produced %d checked files; repeated Build reused the saved artifact", len(artifact.Manifest.Files))
}

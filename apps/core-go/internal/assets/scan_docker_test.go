//go:build docker

package assets

import (
	"context"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
)

func TestDockerAttachmentRescan(t *testing.T) {
	s, p, _ := newAssetFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	media, _ := dockerMediaIdentity(t, "sedge-media:migration-v2")
	b, e := exec.Command("docker", "image", "inspect", "sedge-scan:synthetic-media-contract", "--format", "{{.Id}}").Output()
	if e != nil {
		t.Fatal("build synthetic scanner first with tests/media-executor-smoke.py --build-scan", e)
	}
	scanner := strings.TrimSpace(string(b))
	budget, e := resources.Resolve([]byte("profile: standard"), nil, true)
	if e != nil {
		t.Fatal(e)
	}
	templates := map[string]runner.Template{"inspect": {Image: media, ExecutorDigest: strings.TrimPrefix(media, "sha256:")}, "scan": {Image: scanner, ExecutorDigest: strings.TrimPrefix(scanner, "sha256:")}}
	token := strings.Repeat("synthetic-rescan-token", 3)
	controller, e := runner.Open(runner.Config{Root: filepath.Join(t.TempDir(), "controller"), Resources: budget, Templates: templates, Tokens: map[string]string{"scan-fixture": token}, ScanEnabled: true}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(controller.Handler())
	defer server.Close()
	defer controller.Close()
	loop, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = controller.Run(loop) }()
	defer func() { stop(); <-done }()
	client, e := executor.New(executor.Options{URL: server.URL, InstanceID: "scan-fixture", Token: token})
	if e != nil {
		t.Fatal(e)
	}
	manager := &executor.Manager{DB: s.DB, Root: filepath.Join(s.Root(), "docker-rescans"), Bindings: map[string]executor.TemplateBinding{}}
	for kind, template := range templates {
		limits := budget.Executors[kind]
		manager.Bindings[kind] = executor.TemplateBinding{Client: client, ExecutorDigest: template.ExecutorDigest, ResourceRevision: budget.Revision(), MaxInputBytes: int64(limits.MaxInputBytes), MaxOutputBytes: int64(limits.MaxOutputBytes)}
	}
	if e = manager.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	s.options.Executors = manager
	s.options.Available = func(kind string) bool { _, ok := manager.Bindings[kind]; return ok }
	for _, fixture := range []struct{ body, state string }{{"%PDF-1.7\nclean rescan\n%%EOF", "clean"}, {"%PDF-1.7\nSEdgeBlog harmless scanner contract fixture\n%%EOF", "rejected"}} {
		setAttachmentPolicy(t, s, p, false)
		r := uploadPDF(t, s, p, []byte(fixture.body))
		if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
			t.Fatal(e)
		}
		job, e := s.Job(ctx, p, r["jobId"].(string))
		if e != nil || job["state"] != "ready" {
			t.Fatalf("native inspect %v %v", job, e)
		}
		setAttachmentPolicy(t, s, p, true)
		out, e := s.Rescan(ctx, p, r["sourceId"].(string), scanInput(t, s, r["sourceId"].(string)))
		if e != nil {
			t.Fatal(e)
		}
		id := out.(map[string]any)["id"].(string)
		if _, e = s.RunRescan(ctx, id); e != nil {
			t.Fatal(e)
		}
		result, e := s.RescanJob(ctx, p, id)
		if e != nil || result["state"] != fixture.state || !strings.HasPrefix(result["scanVersion"].(string), "ClamAV ") {
			t.Fatalf("actual scanner %v %v", result, e)
		}
		version, e := s.DB.One(ctx, "SELECT state FROM asset_versions WHERE id=?", job["versionId"])
		if e != nil || version.String("state") != "ready" {
			t.Fatal("rescan mutated old delivery", e)
		}
		t.Logf("real inspect+isolated ClamAV result=%s image=%s", fixture.state, scanner)
	}
}

package rendering

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
)

func TestActualMediaReferencesThroughExecutorAndCachedTransaction(t *testing.T) {
	if os.Getenv("SEDGE_RENDERING_DOCKER_TEST") != "1" {
		t.Skip("set SEDGE_RENDERING_DOCKER_TEST=1 after building Dockerfile.executor")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	imageBytes, e := exec.CommandContext(ctx, "docker", "image", "inspect", "sedge-executor:migration-v2", "--format={{.Id}}").Output()
	if e != nil {
		t.Fatal(e)
	}
	image := strings.TrimSpace(string(imageBytes))
	identity := strings.TrimPrefix(image, "sha256:")
	res, e := resources.Resolve([]byte("profile: compact"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	c, e := runner.Open(runner.Config{Root: t.TempDir(), Resources: res, Templates: map[string]runner.Template{"render": {Image: image, ExecutorDigest: identity}}, Tokens: map[string]string{"references-test": strings.Repeat("t", 32)}}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	server := httptest.NewServer(c.Handler())
	defer server.Close()
	client, e := executor.New(executor.Options{URL: server.URL, InstanceID: "references-test", Token: strings.Repeat("t", 32)})
	if e != nil {
		t.Fatal(e)
	}
	s := renderFixture(t)
	limits := res.Executors["render"]
	s.Executors.Bindings["render"] = executor.TemplateBinding{Client: client, ExecutorDigest: identity, ResourceRevision: res.Revision(), MaxInputBytes: int64(limits.MaxInputBytes), MaxOutputBytes: int64(limits.MaxOutputBytes)}
	if e = s.Executors.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	loopctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.Run(loopctx) }()
	defer func() {
		stop()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	body := "![image](https://assets.example.test/a.png)\n\n![reference][photo]\n\n[photo]: /_media/image/file.png\n\n`![code](https://assets.example.test/ignored.png)`\n\n<video poster=\"/poster.png\"><source src=\"/video.mp4\"></video>"
	refs, e := s.References(ctx, "markdown", body)
	if e != nil {
		t.Fatal(e)
	}
	expected := map[string]bool{"https://assets.example.test/a.png": true, "/_media/image/file.png": true, "/poster.png": true, "/video.mp4": true}
	if len(refs) != len(expected) {
		t.Fatal("unexpected parser references", refs)
	}
	for _, ref := range refs {
		if !expected[ref] {
			t.Fatal("code sample or invalid URL treated as media", refs)
		}
	}
	if e = s.DB.Tx(ctx, func(ctx context.Context) error {
		again, e := s.References(ctx, "markdown", body)
		if e != nil {
			return e
		}
		if strings.Join(refs, "\n") != strings.Join(again, "\n") {
			t.Fatal("cached result changed")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	count, e := s.DB.One(ctx, "SELECT count(*) AS n FROM go_executor_tasks")
	if e != nil || count.Int("n") != 1 {
		t.Fatal("cache hit enqueued again", count, e)
	}
	if _, e = os.Stat(filepath.Join(s.Root, s.key("markdown", body)+".json")); e != nil {
		t.Fatal(e)
	}
	t.Logf("actual Node parser %s extracted %d media references, ignored code, and reused cache inside transaction", image, len(refs))
}

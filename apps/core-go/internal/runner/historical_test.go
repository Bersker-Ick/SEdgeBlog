package runner

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

func historicalConfig(t *testing.T) Config {
	t.Helper()
	r, err := resources.Resolve([]byte("profile: compact"), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return Config{Root: t.TempDir(), Resources: r, Templates: map[string]Template{"media": {
		Image: "sha256:" + strings.Repeat("a", 64), ExecutorDigest: strings.Repeat("b", 64),
		HistoricalExecutors: []HistoricalExecutor{{ExecutorDigest: strings.Repeat("c", 64), Image: "sha256:" + strings.Repeat("d", 64)}},
	}}, Tokens: map[string]string{"site-a": strings.Repeat("x", 32)}}
}

func TestHistoricalMediaBindingAndRestart(t *testing.T) {
	cfg := historicalConfig(t)
	c, err := Open(cfg, newFake())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err = c.RegisterEpoch("site-a", "epoch-1", ""); err != nil {
		t.Fatal(err)
	}
	req := request(t, c, []byte("frozen media input"))
	req.Kind = "media"
	current, err := c.Submit(req)
	if err != nil {
		t.Fatal(err)
	}
	if current.Image != cfg.Templates["media"].Image {
		t.Fatal("current task selected historical image")
	}
	req.JobID = "historical"
	req.ExecutorDigest = strings.Repeat("c", 64)
	old, err := c.Submit(req)
	if err != nil {
		t.Fatal(err)
	}
	if old.Image != cfg.Templates["media"].HistoricalExecutors[0].Image {
		t.Fatal("historical task changed processor")
	}
	if old.Request.ResourceRevision != cfg.Resources.Revision() || old.Limits != cfg.Resources.Executors["media"] {
		t.Fatal("new historical execution did not freeze current resource policy")
	}
	req.JobID = "unknown"
	req.ExecutorDigest = strings.Repeat("e", 64)
	if _, err = c.Submit(req); err == nil {
		t.Fatal("unknown digest accepted")
	}
	q := httptest.NewRequest("GET", "/v2/runtime", nil)
	q.Header.Set("X-Sedge-Instance", "site-a")
	q.Header.Set("Authorization", "Bearer "+cfg.Tokens["site-a"])
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, q)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"historicalExecutors":[{"executorDigest":"`+strings.Repeat("c", 64)) {
		t.Fatalf("runtime omitted historical binding: %d %s", w.Code, w.Body.String())
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	// Removing a historical allowlist entry prevents new work but must not rewrite
	// a task that already froze its original processor and resource limits.
	media := cfg.Templates["media"]
	media.HistoricalExecutors = nil
	cfg.Templates["media"] = media
	limit := cfg.Resources.Executors["media"]
	limit.CPU += 0.01
	cfg.Resources.Executors["media"] = limit
	c, err = Open(cfg, newFake())
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := c.Submit(old.Request)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Image != old.Image || recovered.Limits != old.Limits || recovered.Request.ResourceRevision != old.Request.ResourceRevision {
		t.Fatal("restart rewrote frozen execution")
	}
}

func TestHistoricalExecutorConfigurationRejectsAmbiguity(t *testing.T) {
	for _, name := range []string{"other-kind", "mutable-image", "invalid-digest", "duplicate-current", "duplicate-history", "too-many"} {
		t.Run(name, func(t *testing.T) {
			cfg := historicalConfig(t)
			media := cfg.Templates["media"]
			switch name {
			case "other-kind":
				delete(cfg.Templates, "media")
				cfg.Templates["render"] = media
			case "mutable-image":
				media.HistoricalExecutors[0].Image = "node:latest"
			case "invalid-digest":
				media.HistoricalExecutors[0].ExecutorDigest = "legacy"
			case "duplicate-current":
				media.HistoricalExecutors[0].ExecutorDigest = media.ExecutorDigest
			case "duplicate-history":
				media.HistoricalExecutors = append(media.HistoricalExecutors, media.HistoricalExecutors[0])
			case "too-many":
				for len(media.HistoricalExecutors) < 17 {
					media.HistoricalExecutors = append(media.HistoricalExecutors, media.HistoricalExecutors[0])
				}
			}
			if name != "other-kind" {
				cfg.Templates["media"] = media
			}
			c, err := Open(cfg, newFake())
			if err == nil {
				_ = c.Close()
				t.Fatal("invalid historical binding accepted")
			}
		})
	}
}

func TestHistoricalBuildBindingAndRestart(t *testing.T) {
	cfg := historicalConfig(t)
	cfg.Templates["build"] = cfg.Templates["media"]
	delete(cfg.Templates, "media")
	c, err := Open(cfg, newFake())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err = c.RegisterEpoch("site-a", "epoch-1", ""); err != nil {
		t.Fatal(err)
	}
	req := request(t, c, []byte("frozen media input"))
	req.Kind = "build"
	current, err := c.Submit(req)
	if err != nil {
		t.Fatal(err)
	}
	if current.Image != cfg.Templates["build"].Image {
		t.Fatal("current task selected historical image")
	}
	req.JobID = "historical"
	req.ExecutorDigest = strings.Repeat("c", 64)
	old, err := c.Submit(req)
	if err != nil {
		t.Fatal(err)
	}
	if old.Image != cfg.Templates["build"].HistoricalExecutors[0].Image {
		t.Fatal("historical task changed processor")
	}
	if old.Request.ResourceRevision != cfg.Resources.Revision() || old.Limits != cfg.Resources.Executors["build"] {
		t.Fatal("new historical execution did not freeze current resource policy")
	}
	req.JobID = "unknown"
	req.ExecutorDigest = strings.Repeat("e", 64)
	if _, err = c.Submit(req); err == nil {
		t.Fatal("unknown digest accepted")
	}
	q := httptest.NewRequest("GET", "/v2/runtime", nil)
	q.Header.Set("X-Sedge-Instance", "site-a")
	q.Header.Set("Authorization", "Bearer "+cfg.Tokens["site-a"])
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, q)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"historicalExecutors":[{"executorDigest":"`+strings.Repeat("c", 64)) {
		t.Fatalf("runtime omitted historical binding: %d %s", w.Code, w.Body.String())
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	// Removing a historical allowlist entry prevents new work but must not rewrite
	// a task that already froze its original processor and resource limits.
	media := cfg.Templates["build"]
	media.HistoricalExecutors = nil
	cfg.Templates["build"] = media
	limit := cfg.Resources.Executors["build"]
	limit.CPU -= 0.01
	cfg.Resources.Executors["build"] = limit
	c, err = Open(cfg, newFake())
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := c.Submit(old.Request)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Image != old.Image || recovered.Limits != old.Limits || recovered.Request.ResourceRevision != old.Request.ResourceRevision {
		t.Fatal("restart rewrote frozen execution")
	}
}

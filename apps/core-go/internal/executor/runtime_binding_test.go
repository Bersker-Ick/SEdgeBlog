package executor

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestInitializedManagerNegotiatesOnlySoftChanges(t *testing.T) {
	ctx := context.Background()
	cfg, e := resources.Resolve([]byte("profile: compact\n"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	original := cfg.Revision()
	current := original
	digest := strings.Repeat("a", 64)
	historical := strings.Repeat("b", 64)
	image := "sha256:" + strings.Repeat("c", 64)
	limits := cfg.Executors["media"]
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/v2/runtime" {
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"schemaVersion": 2, "resourceRevision": current, "compatibleResourceRevisions": []string{original}, "executors": []any{map[string]any{"kind": "media", "executorDigest": digest, "image": image, "limits": limits, "historicalExecutors": []any{map[string]any{"executorDigest": historical, "image": "sha256:" + strings.Repeat("d", 64)}}}}}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"accepted": true}})
	}))
	defer server.Close()
	client, e := New(Options{URL: server.URL, InstanceID: "synthetic", Token: strings.Repeat("k", 32)})
	if e != nil {
		t.Fatal(e)
	}
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	binding := TemplateBinding{Client: client, ExecutorDigest: digest, ResourceRevision: original, MaxInputBytes: 1 << 20, MaxOutputBytes: 1 << 20}
	m := &Manager{DB: db, Root: t.TempDir(), Bindings: map[string]TemplateBinding{"media": binding}}
	if e = m.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	input := filepath.Join(t.TempDir(), "input")
	if e = os.WriteFile(input, []byte("frozen bytes"), 0600); e != nil {
		t.Fatal(e)
	}
	old, e := m.Enqueue(ctx, "media", input)
	if e != nil {
		t.Fatal(e)
	}
	mu.Lock()
	current = strings.Repeat("e", 64)
	limits.MaxConcurrent++
	mu.Unlock()
	fresh, e := m.Enqueue(ctx, "media", input)
	if e != nil {
		t.Fatal(e)
	}
	legacy := binding
	legacy.ExecutorDigest = historical
	legacyID, e := m.EnqueueFrozenLinked(ctx, "media", input, legacy, nil)
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range []struct{ id, revision, digest string }{{old, original, digest}, {fresh, current, digest}, {legacyID, current, historical}} {
		row, e := db.One(ctx, "SELECT resource_revision,executor_digest FROM go_executor_tasks WHERE id=?", entry.id)
		if e != nil || row.String("resource_revision") != entry.revision || row.String("executor_digest") != entry.digest {
			t.Fatal("task binding changed", row, e)
		}
	}
	if m.Bindings["media"] != binding {
		t.Fatal("shared startup binding mutated")
	}
	for _, failure := range []string{"memory", "image", "digest", "missing-compatible"} {
		t.Run(failure, func(t *testing.T) {
			mu.Lock()
			savedLimits, savedImage, savedDigest, savedCurrent := limits, image, digest, current
			switch failure {
			case "memory":
				limits.Memory++
			case "image":
				image = "sha256:" + strings.Repeat("f", 64)
			case "digest":
				digest = strings.Repeat("f", 64)
			case "missing-compatible":
				current = "invalid"
			}
			mu.Unlock()
			if _, e := m.Enqueue(ctx, "media", input); e == nil {
				t.Fatal("unsafe revision accepted")
			}
			mu.Lock()
			limits, image, digest, current = savedLimits, savedImage, savedDigest, savedCurrent
			mu.Unlock()
		})
	}
	count, e := db.One(ctx, "SELECT count(*) n FROM go_executor_tasks")
	if e != nil || count.Int("n") != 3 {
		t.Fatal("failed handshake persisted task", count, e)
	}
}

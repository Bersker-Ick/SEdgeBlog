package config

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoricalMediaRequiresAuthenticatedRetainedDigest(t *testing.T) {
	digest := strings.Repeat("a", 64)
	historical := strings.Repeat("b", 64)
	revision := strings.Repeat("c", 64)
	retained := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/runtime" || r.Header.Get("Authorization") != "Bearer "+strings.Repeat("s", 32) {
			t.Error("runtime authentication missing")
		}
		versions := []any{}
		if retained {
			versions = append(versions, map[string]string{"executorDigest": historical, "image": "sha256:" + historical})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"resourceRevision": revision, "executors": []any{map[string]any{"kind": "media", "executorDigest": digest, "historicalExecutors": versions}}}})
	}))
	defer server.Close()
	root := t.TempDir()
	token := filepath.Join(root, "token")
	if e := os.WriteFile(token, []byte(strings.Repeat("s", 32)), 0600); e != nil {
		t.Fatal(e)
	}
	config := filepath.Join(root, "executor.json")
	t.Setenv("SEDGE_EXECUTORS_FILE", config)
	current := map[string]any{"executorDigest": digest, "resourceRevision": revision, "maxInputBytes": 1024, "maxOutputBytes": 2048}
	old := map[string]any{"executorDigest": historical, "resourceRevision": revision, "maxInputBytes": 1024, "maxOutputBytes": 2048}
	raw, _ := json.Marshal(map[string]any{"connections": []any{map[string]any{"url": server.URL, "tokenFile": token, "kinds": map[string]any{"media": current}, "legacyMedia": map[string]any{"sharp-0.35.4-vips-8.18.6-recipe-1": old}}}})
	if e := os.WriteFile(config, raw, 0600); e != nil {
		t.Fatal(e)
	}
	db, e := database.Open(filepath.Join(root, "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	manager, e := LoadExecutors(context.Background(), db)
	if e != nil {
		t.Fatal(e)
	}
	engines, e := LoadLegacyMedia(context.Background(), manager)
	if e != nil {
		t.Fatal(e)
	}
	engine := engines["sharp-0.35.4-vips-8.18.6-recipe-1"].(assets.FrozenMediaExecutor)
	if engine.Binding.Client != manager.Bindings["media"].Client || engine.Binding.ExecutorDigest != historical || manager.Bindings["media"].ExecutorDigest != digest {
		t.Fatal("historical processor changed current binding")
	}
	retained = false
	if _, e = LoadLegacyMedia(context.Background(), manager); e == nil {
		t.Fatal("unretained image accepted")
	}
}

func TestHistoricalBuildConfigurationKeepsCurrentRuntimeDistinct(t *testing.T) {
	root := t.TempDir()
	token := filepath.Join(root, "token")
	if err := os.WriteFile(token, []byte(strings.Repeat("s", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "executors.json")
	t.Setenv("SEDGE_EXECUTORS_FILE", path)
	currentRuntime, oldRuntime := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv("SEDGE_THEME_RUNTIME_DIGEST", currentRuntime)
	current := executorBinding{ExecutorDigest: strings.Repeat("c", 64), ResourceRevision: strings.Repeat("d", 64), MaxInputBytes: 1024, MaxOutputBytes: 2048}
	old := current
	old.ExecutorDigest = strings.Repeat("e", 64)
	write := func(runtime string, binding executorBinding) {
		raw, _ := json.Marshal(map[string]any{"connections": []any{map[string]any{"url": "http://127.0.0.1:1", "tokenFile": token, "kinds": map[string]executorBinding{"build": current}, "legacyBuild": map[string]executorBinding{runtime: binding}}}})
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := database.Open(filepath.Join(root, "db"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	write(oldRuntime, old)
	m, err := LoadExecutors(context.Background(), db)
	if err != nil || m.HistoricalBuildRuntimes[oldRuntime].ExecutorDigest != old.ExecutorDigest || m.HistoricalBuildRuntimes[oldRuntime].Client != m.Bindings["build"].Client {
		t.Fatal("historical builder connection mapping changed", err)
	}
	write(currentRuntime, old)
	if _, err := LoadExecutors(context.Background(), db); err == nil {
		t.Fatal("historical mapping hijacked current preview runtime")
	}
	old.MaxOutputBytes++
	write(oldRuntime, old)
	if _, err := LoadExecutors(context.Background(), db); err == nil {
		t.Fatal("historical mapping exceeded current byte policy")
	}
}

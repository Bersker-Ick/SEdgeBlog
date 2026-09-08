package updater

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBootstrapRecoveryWaitsForControllerAndBusiness(t *testing.T) {
	directory, err := os.MkdirTemp("/tmp", "sedge-restore-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "runner-socket"} {
		if err = os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	token := strings.Repeat("a", 64)
	if err = os.WriteFile(filepath.Join(root, "config", "core-token.txt"), []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(root, "runner-socket", "controller.sock")
	// Keep the Unix socket path under the macOS limit as well as Linux's.
	if len(socketPath) > 100 {
		t.Fatal("temporary socket path exceeds platform limit")
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	image := "sha256:" + strings.Repeat("b", 64)
	controller := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Sedge-Instance") != "bootstrap" {
			w.WriteHeader(403)
			return
		}
		bindings := []map[string]any{}
		for _, kind := range []string{"build", "render", "media", "inspect", "upload"} {
			bindings = append(bindings, map[string]any{"kind": kind, "image": image})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"schemaVersion": 2, "executors": bindings}})
	})}
	go controller.Serve(listener)
	defer controller.Close()
	business := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			ioJSON(w, map[string]any{"status": "ok"})
		} else {
			ioJSON(w, map[string]any{"mode": "ready"})
		}
	}))
	defer business.Close()
	log := filepath.Join(root, "commands")
	binary := filepath.Join(root, "docker")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + strings.ReplaceAll(log, "'", "'\\''") + "'\n"
	if err = os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runtime := &DockerRuntime{Registration: Registration{Root: root, Project: "bootstrap", ExecutionInstanceID: "bootstrap", CoreURL: business.URL, GatewayOrigin: business.URL, DockerBinary: binary, Resources: filepath.Join(root, "compose.resources.yml")}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = runtime.restoreBootstrap(ctx, map[string]string{"executor": image, "media": image, "upload": image}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	commands := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(commands) != 3 || !strings.Contains(commands[0], " stop ") || !strings.HasSuffix(commands[1], "--no-deps controller") || !strings.HasSuffix(commands[2], "--no-deps core") {
		t.Fatalf("bootstrap restore order changed: %v", commands)
	}
}
func ioJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(value)
}

package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func configFor(t *testing.T, origin, identity string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("private-test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(Config{Profiles: map[string]Profile{"test": {URL: origin, InstanceID: identity, CredentialFile: "token"}}})
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestCLIWorkflowAndCredentialBoundaries(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-test-token" || r.Header.Get("X-SEdge-Instance-ID") != "isolated" {
			t.Error("missing binding")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/agent/v1/context":
			fmt.Fprint(w, `{"data":{"instanceId":"isolated","apiVersion":"1"}}`)
		case "/api/agent/v1/capabilities":
			fmt.Fprint(w, `{"data":{"operations":[{"name":"content.save","toolName":"sedge_save_draft","inputSchema":{"type":"object"},"readOnly":false}]}}`)
		case "/api/agent/v1/operations/content.save":
			calls++
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["operationId"] != "fixed-id" {
				t.Error("bad input")
			}
			fmt.Fprint(w, `{"data":{"revision":2,"operationId":"fixed-id"}}`)
		case "/api/agent/v1/operations/fixed-id":
			fmt.Fprint(w, `{"data":{"state":"succeeded","operationId":"fixed-id"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	config := configFor(t, server.URL, "isolated")
	var output, diagnostics bytes.Buffer
	err := Run(context.Background(), []string{"ai", "call", "content.save", "--config", config, "--profile", "test", "--input", "-"}, strings.NewReader(`{"operationId":"fixed-id","body":"literal $(echo no)"}`), &output, &diagnostics)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"revision":2`) || calls != 1 {
		t.Fatalf("result %s calls %d", output.String(), calls)
	}
	if strings.Contains(output.String()+diagnostics.String(), "private-test-token") {
		t.Fatal("credential leaked")
	}
	output.Reset()
	if err := Run(context.Background(), []string{"ai", "operation", "get", "fixed-id", "--config", config, "--profile", "test"}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "succeeded") {
		t.Fatal(output.String())
	}
}
func TestRefusesRedirectAndInstanceMismatch(t *testing.T) {
	contacted := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacted = true }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer redirect.Close()
	c, err := Load(configFor(t, redirect.URL, "isolated"), "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Context(context.Background()); err == nil || contacted {
		t.Fatal("redirect accepted")
	}
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"instanceId":"another","apiVersion":"1"}}`)
	}))
	defer wrong.Close()
	c, err = Load(configFor(t, wrong.URL, "isolated"), "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Capabilities(context.Background()); err == nil {
		t.Fatal("identity mismatch accepted")
	}
}
func TestRejectsReadableOrSymlinkCredentialAndRemoteHTTP(t *testing.T) {
	path := configFor(t, "http://127.0.0.1:1", "isolated")
	token := filepath.Join(filepath.Dir(path), "token")
	if err := os.Chmod(token, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "test"); err == nil {
		t.Fatal("public credential accepted")
	}
	if err := os.Rename(token, token+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(token+".real", token); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "test"); err == nil {
		t.Fatal("symlink accepted")
	}
	if _, err := Load(configFor(t, "http://example.com", "isolated"), "test"); err == nil {
		t.Fatal("remote HTTP accepted")
	}
}

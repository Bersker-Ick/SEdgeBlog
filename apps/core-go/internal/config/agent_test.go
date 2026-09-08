package config

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func TestAgentOAuthClientFileStartupValidation(t *testing.T) {
	for _, name := range []string{"SEDGE_RESOURCES_FILE", "SEDGE_TARGETS_FILE", "NODE_ENV", "PORT", "HOST", "SEDGE_SMTP_HOST", "SNAPSHOT_INTERVAL_SECONDS", "SEDGE_MEMORY_BUDGET"} {
		t.Setenv(name, "")
	}
	const valid = `[{"id":"test","name":"Test client","redirectUris":["http://127.0.0.1:8765/callback"]}]`
	for _, tc := range []struct {
		name, data, issuer, resource string
		loadFails, startupFails      bool
	}{
		{"valid", valid, "https://blog.example", "https://blog.example/api/agent/v1", false, false},
		{"unknown field", `[{"id":"test","name":"Test","redirectUris":[],"secret":"unexpected"}]`, "", "", true, false},
		{"trailing JSON", valid + ` {}`, "", "", true, false},
		{"empty clients", `[]`, "", "", true, false},
		{"null clients", `null`, "", "", true, false},
		{"oversized", valid + strings.Repeat(" ", 65536), "", "", true, false},
		{"missing issuer", valid, "", "https://blog.example/api/agent/v1", false, true},
		{"missing resource", valid, "https://blog.example", "", false, true},
		{"insecure issuer", valid, "http://blog.example", "https://blog.example/api/agent/v1", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "clients.json")
			if err := os.WriteFile(file, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SEDGE_AGENT_OAUTH_CLIENTS_FILE", file)
			t.Setenv("SEDGE_AGENT_OAUTH_ISSUER", tc.issuer)
			t.Setenv("SEDGE_AGENT_OAUTH_RESOURCE", tc.resource)
			c, err := Load()
			if tc.loadFails {
				if err == nil {
					t.Fatal("invalid client file accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			db, err := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			c.HTTP.Security.Keyring = func(context.Context) (security.Keyring, error) {
				return security.Keyring{Active: "test", Keys: map[string][]byte{"test": make([]byte, 32)}}, nil
			}
			_, err = security.Register(http.NewServeMux(), db, c.HTTP.Security)
			if (err != nil) != tc.startupFails {
				t.Fatalf("startup error = %v, want rejection %v", err, tc.startupFails)
			}
		})
	}
}

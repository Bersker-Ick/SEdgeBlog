package config

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestDatabaseOverrideSeparatesSecretsAndData(t *testing.T) {
	t.Setenv("SEDGE_DATA_DIR", "")
	t.Setenv("SEDGE_STORAGE_SECRETS_FILE", "")
	t.Setenv("SEDGE_ASSET_ROOT", "")
	t.Setenv("SEDGE_THEME_ROOT", "")
	var c Config
	path := filepath.Join(t.TempDir(), "data", "blog.sqlite")
	if e := c.SetPaths(path, ""); e != nil {
		t.Fatal(e)
	}
	if c.HTTP.DataDir != filepath.Dir(path) || c.HTTP.Assets.Root != filepath.Join(filepath.Dir(path), "assets") {
		t.Fatalf("paths %+v", c.HTTP)
	}
	if filepath.Clean(c.HTTP.Storage.SecretsFile) != filepath.Join(filepath.Dir(filepath.Dir(path)), "keys", "storage-secrets.json") {
		t.Fatal("credentials stored inside data")
	}
}
func TestClientIPUsesSocketUnlessProxyExplicitlyTrusted(t *testing.T) {
	for _, name := range []string{"SEDGE_RESOURCES_FILE", "SEDGE_TARGETS_FILE", "NODE_ENV", "PORT", "HOST"} {
		t.Setenv(name, "")
	}
	t.Setenv("TRUST_PROXY", "")
	c, e := Load()
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "http://localhost/", nil)
	r.RemoteAddr = "203.0.113.8:12345"
	r.Header.Set("X-Forwarded-For", "198.51.100.9")
	if c.HTTP.ClientIP(r) != "203.0.113.8" {
		t.Fatal("untrusted forwarded header used")
	}
	t.Setenv("TRUST_PROXY", "1")
	if c.HTTP.ClientIP(r) != "198.51.100.9" {
		t.Fatal("trusted proxy address ignored")
	}
}

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/searchsubmit"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func TestParseSettingsInputKeepsEveryChannel(t *testing.T) {
	raw := map[string]any{
		"settings": map[string]any{
			"enabled":             true,
			"engines":             map[string]any{"baidu": true, "indexnow": true, "google": false},
			"indexNowKeyLocation": "https://blog.example.com/key.txt",
			"proxy":               "http://127.0.0.1:10881",
			"googleAcknowledged":  true,
		},
		"revision": float64(7),
	}
	input, err := parseSettingsInput(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !input.Settings.Enabled || !input.Settings.Engines[searchsubmit.EngineBaidu] {
		t.Fatalf("settings lost: %+v", input.Settings)
	}
	if input.Settings.Engines[searchsubmit.EngineGoogle] {
		t.Fatal("google must stay off when the client says false")
	}
	if input.Settings.IndexNowKeyLocation != "https://blog.example.com/key.txt" {
		t.Fatalf("key location lost: %q", input.Settings.IndexNowKeyLocation)
	}
	if !input.Settings.GoogleAcknowledged || input.Revision != 7 {
		t.Fatalf("acknowledgement or revision lost: %+v", input)
	}
}

func TestParseSettingsInputRejectsWrongShape(t *testing.T) {
	for _, raw := range []any{
		map[string]any{"settings": "not an object", "revision": 0},
		map[string]any{"settings": map[string]any{"engines": "baidu"}, "revision": 0},
	} {
		if _, err := parseSettingsInput(raw); err == nil {
			t.Fatalf("shape %v should be rejected", raw)
		}
	}
}

func TestParseSettingsInputDefaultsWhenBodyIsEmpty(t *testing.T) {
	input, err := parseSettingsInput(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if input.Settings.Enabled || input.Revision != 0 {
		t.Fatalf("empty body should mean all off at revision 0: %+v", input)
	}
}

func TestSearchPushRoutesAuthorizedAndSanitized(t *testing.T) {
	dir := t.TempDir()
	db, err := database.Open(filepath.Join(dir, "blog.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash, err := cryptox.HashPassword("SearchPushOwnerPass123!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), "INSERT INTO admins VALUES('owner',?)", hash); err != nil {
		t.Fatal(err)
	}
	app, err := New(db, Options{
		DataDir:        dir,
		AllowedOrigins: []string{"http://localhost"},
		Security:       security.Options{Origins: []string{"http://localhost"}, RPID: "localhost"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Login as owner.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"username":"owner","password":"SearchPushOwnerPass123!"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://localhost")
	loginW := httptest.NewRecorder()
	app.Handler().ServeHTTP(loginW, loginReq)
	if loginW.Code != 200 {
		t.Fatalf("login failed: %d %s", loginW.Code, loginW.Body.String())
	}
	cookies := loginW.Result().Cookies()
	var loginPayload struct {
		Data struct {
			CSRFToken string `json:"csrfToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(loginW.Body.Bytes(), &loginPayload); err != nil {
		t.Fatal(err)
	}

	// GET /api/admin/search-push must succeed (not 403 UNREGISTERED_CAPABILITY) and hide raw host paths.
	getReq := httptest.NewRequest(http.MethodGet, "/api/admin/search-push", nil)
	for _, c := range cookies {
		getReq.AddCookie(c)
	}
	getW := httptest.NewRecorder()
	app.Handler().ServeHTTP(getW, getReq)
	if getW.Code != 200 {
		t.Fatalf("GET /api/admin/search-push = %d %s", getW.Code, getW.Body.String())
	}
	if strings.Contains(getW.Body.String(), dir) {
		t.Fatalf("response leaked internal dataDir %q: %s", dir, getW.Body.String())
	}

	// PUT /api/admin/search-push must succeed with fresh password login (which counts as recent step-up)
	// and save settings cleanly.
	putBody := `{"settings":{"enabled":true,"engines":{"baidu":true,"indexnow":false,"google":false},"indexNowKeyLocation":"","proxy":"","googleAcknowledged":false},"revision":0}`
	putReq := httptest.NewRequest(http.MethodPut, "/api/admin/search-push", bytes.NewBufferString(putBody))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.Header.Set("Origin", "http://localhost")
	putReq.Header.Set("X-CSRF-Token", loginPayload.Data.CSRFToken)
	for _, c := range cookies {
		putReq.AddCookie(c)
	}
	putW := httptest.NewRecorder()
	app.Handler().ServeHTTP(putW, putReq)
	if putW.Code != 200 {
		t.Fatalf("PUT /api/admin/search-push = %d %s", putW.Code, putW.Body.String())
	}

	// GET /api/admin/releases/{id}/search-push must be registered in capabilityRoutes.
	relReq := httptest.NewRequest(http.MethodGet, "/api/admin/releases/nonexistent/search-push", nil)
	for _, c := range cookies {
		relReq.AddCookie(c)
	}
	relW := httptest.NewRecorder()
	app.Handler().ServeHTTP(relW, relReq)
	if relW.Code != 200 {
		t.Fatalf("GET /api/admin/releases/{id}/search-push = %d %s", relW.Code, relW.Body.String())
	}
}

func TestSearchSubmitCredentialDirResolution(t *testing.T) {
	t.Setenv("SEDGE_SEARCH_CREDENTIALS_DIR", "/custom/search-creds")
	t.Setenv("SEDGE_STORAGE_SECRETS_FILE", "/storage-secrets/credentials.json")
	if got := searchsubmit.CredentialDir("/data"); got != "/custom/search-creds" {
		t.Fatalf("explicit env override failed: %q", got)
	}
	t.Setenv("SEDGE_SEARCH_CREDENTIALS_DIR", "")
	if got := searchsubmit.CredentialDir("/data"); got != "/storage-secrets/search" {
		t.Fatalf("storage secrets fallback failed: %q", got)
	}
	t.Setenv("SEDGE_STORAGE_SECRETS_FILE", "")
	if got := searchsubmit.CredentialDir("/opt/sedge/data"); got != "/opt/sedge/credentials/search" {
		t.Fatalf("default host fallback failed: %q", got)
	}
}

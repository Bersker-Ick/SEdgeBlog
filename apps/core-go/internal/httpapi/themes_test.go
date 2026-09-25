package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func themeHTTPFixture(t *testing.T) (*App, string, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "site.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if _, e = db.Exec(ctx, "INSERT INTO admins VALUES('owner','synthetic-password-unusable')"); e != nil {
		t.Fatal(e)
	}
	app, e := New(db, Options{Security: security.Options{Origins: []string{"http://localhost"}, RPID: "localhost"}, Targets: []string{"test-target"}, PreviewOrigin: "http://{id}.preview.localhost:4372", ThemeRuntimeDigest: strings.Repeat("a", 64)})
	if e != nil {
		t.Fatal(e)
	}
	owner, e := app.Security.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	token, csrf := "synthetic-theme-session", "synthetic-theme-csrf"
	hash := cryptox.SHA256(token)
	if _, e = db.Exec(ctx, "INSERT INTO sessions VALUES(?,?,?,?)", hash, owner.Username, csrf, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO session_security VALUES(?,?,?,?,?,?,?,?)", hash, "password", database.Now(), database.Now(), owner.SecurityVersion, owner.PermissionsVersion, "fixture", owner.AccountID); e != nil {
		t.Fatal(e)
	}
	// Metadata-only fixture isolates HTTP authorization/CAS behavior; archive and
	// executor validation have separate package and Docker integration coverage.
	manifest, e := os.ReadFile("../../../../themes/paper/theme.json")
	if e != nil {
		t.Fatal(e)
	}
	schema, e := os.ReadFile("../../../../themes/paper/settings.schema.json")
	if e != nil {
		t.Fatal(e)
	}
	digest := strings.Repeat("b", 64)
	if _, e = db.Exec(ctx, "INSERT INTO themes VALUES(?,'sedge.paper','1.0.0',?,?,?,1,1,'fixture')", digest, string(manifest), string(schema), database.Now()); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO theme_configs VALUES(?,1,'{}',?)", digest, database.Now()); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO theme_state VALUES(1,?,1,'{}')", digest); e != nil {
		t.Fatal(e)
	}
	return app, token, csrf
}
func themeCall(app *App, token, csrf, method, path string, input any) *httptest.ResponseRecorder {
	var body io.Reader
	if input != nil {
		raw, _ := json.Marshal(input)
		body = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, "http://localhost"+path, body)
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.AddCookie(&http.Cookie{Name: "sedge_session", Value: token})
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	return w
}
func TestThemeHTTPAuthenticationSchemaAndConfigCAS(t *testing.T) {
	app, token, csrf := themeHTTPFixture(t)
	digest := strings.Repeat("b", 64)
	for _, route := range []struct{ method, path string }{{"GET", "/api/admin/themes"}, {"POST", "/api/admin/themes/install"}, {"PUT", "/api/admin/themes/selection"}, {"PUT", "/api/admin/themes/" + digest + "/config"}, {"GET", "/api/admin/themes/" + digest + "/screenshot"}, {"POST", "/api/admin/theme-previews"}, {"POST", "/api/admin/theme-previews/example/publish"}} {
		w := themeCall(app, "", "", route.method, route.path, nil)
		if w.Code != 401 {
			t.Fatalf("%s %s: %d", route.method, route.path, w.Code)
		}
	}
	input := map[string]any{"baseRevision": 1, "options": map[string]any{"accent": "#112233"}}
	if w := themeCall(app, token, "", "PUT", "/api/admin/themes/"+digest+"/config", input); w.Code != 403 {
		t.Fatal("missing CSRF accepted", w.Code)
	}
	if w := themeCall(app, token, csrf, "PUT", "/api/admin/themes/"+digest+"/config", input); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := themeCall(app, token, csrf, "PUT", "/api/admin/themes/"+digest+"/config", input); w.Code != 409 || !strings.Contains(w.Body.String(), "THEME_CONFIG_CONFLICT") {
		t.Fatal(w.Code, w.Body.String())
	}
	input["unexpected"] = true
	if w := themeCall(app, token, csrf, "PUT", "/api/admin/themes/"+digest+"/config", input); w.Code != 400 {
		t.Fatal("shared strict schema not applied", w.Code)
	}
	if w := themeCall(app, token, csrf, "DELETE", "/api/admin/themes/"+digest, nil); w.Code != 409 {
		t.Fatal("selected theme disabled", w.Code)
	}
	ctx := context.Background()
	if _, e := app.DB.Exec(ctx, "UPDATE account_profiles SET role='editor',permissions_version=permissions_version+1"); e != nil {
		t.Fatal(e)
	}
	if w := themeCall(app, token, csrf, "GET", "/api/admin/themes", nil); w.Code != 401 {
		t.Fatal("revoked session still accepted", w.Code)
	}
}
func TestRecoverySessionRequiresStepUpForSensitiveRoutes(t *testing.T) {
	app, _, _ := themeHTTPFixture(t)
	ctx := context.Background()
	owner, e := app.Security.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	token, csrf := "synthetic-recovery-session", "synthetic-recovery-csrf"
	hash := cryptox.SHA256(token)
	if _, e = app.DB.Exec(ctx, "INSERT INTO sessions VALUES(?,?,?,?)", hash, owner.Username, csrf, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)); e != nil {
		t.Fatal(e)
	}
	if _, e = app.DB.Exec(ctx, "INSERT INTO session_security VALUES(?,?,?,?,?,?,?,?)", hash, "recovery", database.Now(), nil, owner.SecurityVersion, owner.PermissionsVersion, "fixture", owner.AccountID); e != nil {
		t.Fatal(e)
	}
	for _, route := range []struct {
		method string
		path   string
	}{
		{"PUT", "/api/admin/settings"},
		{"PUT", "/api/admin/plugins/ai"},
		{"POST", "/api/admin/themes/install"},
		{"PUT", "/api/admin/analytics/settings"},
		{"POST", "/api/admin/contents/missing/summarize"},
	} {
		w := themeCall(app, token, csrf, route.method, route.path, map[string]any{})
		if w.Code != 403 || !strings.Contains(w.Body.String(), "STEP_UP_REQUIRED") {
			t.Fatalf("%s %s: %d %s", route.method, route.path, w.Code, w.Body.String())
		}
	}
	if w := themeCall(app, token, csrf, "GET", "/api/admin/plugins", nil); w.Code != 200 {
		t.Fatalf("recovery read: %d %s", w.Code, w.Body.String())
	}
}

func TestThemePublishGrantRollsBackAndPreviewHostSeparatesAPI(t *testing.T) {
	app, token, csrf := themeHTTPFixture(t)
	ctx := context.Background()
	digest := strings.Repeat("b", 64)
	_, e := app.DB.Exec(ctx, "INSERT INTO theme_previews(id,bundle,base_fingerprint,selection_revision,package_digest,config_revision,created_at,expires_at) VALUES('pending','{\"contents\":[]}', '',1,?,1,?,?)", digest, database.Now(), time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if e != nil {
		t.Fatal(e)
	}
	if w := themeCall(app, token, csrf, "POST", "/api/admin/theme-previews/pending/publish", map[string]any{"targets": []string{"unknown"}}); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := themeCall(app, token, csrf, "POST", "/api/admin/theme-previews/pending/publish", map[string]any{}); w.Code != 409 || !strings.Contains(w.Body.String(), "THEME_PREVIEW_NOT_READY") {
		t.Fatal(w.Code, w.Body.String())
	}
	row, e := app.DB.One(ctx, "SELECT count(*) AS n FROM publication_grants")
	if e != nil || row.Int("n") != 0 {
		t.Fatal("failed preview publication retained grant", row, e)
	}
	r := httptest.NewRequest("GET", "http://example.preview.localhost:4372/api/admin/themes", nil)
	r.AddCookie(&http.Cookie{Name: "sedge_session", Value: token})
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	if w.Code != 401 || strings.Contains(w.Body.String(), "selectedDigest") || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("preview origin entered admin router", w.Code, w.Body.String())
	}
}
func TestThemeMultipartSpoolsAndRemovesRejectedUploads(t *testing.T) {
	root := t.TempDir()
	makeRequest := func(name, trusted string, duplicate bool) *http.Request {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		m.WriteField("trusted", trusted)
		p, _ := m.CreateFormFile("file", name)
		p.Write([]byte("archive-fixture"))
		if duplicate {
			m.WriteField("trusted", "true")
		}
		m.Close()
		r := httptest.NewRequest("POST", "/api/admin/themes/install", &b)
		r.Header.Set("Content-Type", m.FormDataContentType())
		return r
	}
	path, e := receiveThemeArchive(makeRequest("theme.sedge-theme.zip", "true", false), root)
	if e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(path)
	if e != nil || string(b) != "archive-fixture" {
		t.Fatal("spooled bytes changed")
	}
	os.Remove(path)
	for _, r := range []*http.Request{makeRequest("theme.zip", "true", false), makeRequest("theme.sedge-theme.zip", "false", false), makeRequest("theme.sedge-theme.zip", "true", true)} {
		if _, e = receiveThemeArchive(r, root); e == nil {
			t.Fatal("invalid multipart accepted")
		}
		entries, e := os.ReadDir(root)
		if e != nil || len(entries) != 0 {
			t.Fatal("rejected upload file retained")
		}
	}
}

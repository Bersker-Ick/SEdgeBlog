package httpapi

import (
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestIntegratedRoutesRequireAuthentication(t *testing.T) {
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	app, e := New(db, Options{Security: security.Options{Origins: []string{"http://localhost"}, RPID: "localhost"}})
	if e != nil {
		t.Fatal(e)
	}

	for _, path := range []string{"/api/admin/plugins", "/api/admin/subscribers", "/api/admin/analytics/settings", "/api/admin/search-push"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}

	// Cross-site POST without Origin header must still be blocked via Sec-Fetch-Site.
	cross := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	crossW := httptest.NewRecorder()
	app.Handler().ServeHTTP(crossW, cross)
	if crossW.Code != 403 {
		t.Fatalf("expected 403 on cross-site POST, got %d %s", crossW.Code, crossW.Body.String())
	}
}

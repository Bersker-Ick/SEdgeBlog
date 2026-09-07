package httpapi

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminStaticHistoryAssetsAndTraversal(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "index.html"), []byte("<main>工作台</main>"), 0600)
	os.Mkdir(filepath.Join(root, "assets"), 0700)
	os.WriteFile(filepath.Join(root, "assets", "app.js"), []byte("export const x=1"), 0600)
	private := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(private, []byte("private value"), 0600)
	os.Symlink(private, filepath.Join(root, "escape.txt"))
	handler := adminStaticHandler(root)
	for _, tc := range []struct {
		path     string
		status   int
		contains string
	}{{"/admin/", 200, "工作台"}, {"/admin/settings", 200, "工作台"}, {"/admin/assets/app.js", 200, "export const"}, {"/admin/assets/missing.js", 404, ""}, {"/admin/%2e%2e/secret.txt", 404, ""}, {"/admin/escape.txt", 404, ""}, {"/admin/.env", 404, ""}, {"/admin/a%5cb", 404, ""}} {
		r := httptest.NewRequest("GET", tc.path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || tc.contains != "" && !strings.Contains(w.Body.String(), tc.contains) {
			t.Fatal(tc.path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private value") {
			t.Fatal("private file leaked")
		}
		if w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("missing admin security headers")
		}
	}
	r := httptest.NewRequest("HEAD", "/admin/assets/app.js", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") == "" {
		t.Fatal("HEAD semantics")
	}
	r = httptest.NewRequest("GET", "/admin/assets/app.js", nil)
	r.Header.Set("Range", "bytes=0-5")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "export" {
		t.Fatal("asset range semantics")
	}
}

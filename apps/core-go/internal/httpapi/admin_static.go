package httpapi

import (
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// registerAdminStatic hosts the built Vue application. The caller chooses the
// configured public directory; request paths can never select another root.
func (a *App) registerAdminStatic(directory string) error {
	root, e := filepath.Abs(directory)
	if e != nil {
		return e
	}
	a.mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/admin/", http.StatusFound) })
	a.mux.Handle("GET /admin/", adminStaticHandler(root))
	return nil
}
func adminStaticHandler(root string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; media-src 'self' https:; style-src 'self' 'unsafe-inline'; img-src 'self' https: data:; connect-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'self'")
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return
		}
		path, e := url.PathUnescape(r.URL.EscapedPath())
		if e != nil || !strings.HasPrefix(path, "/admin/") || strings.ContainsAny(path, "\\\x00") {
			http.NotFound(w, r)
			return
		}
		relative := strings.TrimPrefix(path, "/admin/")
		for _, part := range strings.Split(relative, "/") {
			if part == "." || part == ".." || strings.HasPrefix(part, ".") {
				http.NotFound(w, r)
				return
			}
		}
		real, e := filepath.EvalSymlinks(root)
		if e != nil {
			http.Error(w, "管理界面暂不可用，请联系站点管理员。", 503)
			return
		}
		candidate := filepath.Join(real, filepath.FromSlash(relative))
		resolved, e := filepath.EvalSymlinks(candidate)
		if e == nil {
			info, err := os.Stat(resolved)
			if err == nil && info.IsDir() {
				resolved, e = filepath.EvalSymlinks(filepath.Join(resolved, "index.html"))
			}
		}
		if e != nil {
			// Vue history routes fall back to index; a missing compiled asset remains a
			// 404 so a stale deployment cannot masquerade as a JavaScript response.
			if strings.Contains(filepath.Base(relative), ".") || strings.HasPrefix(relative, "assets/") {
				http.NotFound(w, r)
				return
			}
			resolved, e = filepath.EvalSymlinks(filepath.Join(real, "index.html"))
			if e != nil {
				http.Error(w, "管理界面暂不可用，请联系站点管理员。", 503)
				return
			}
		}
		if resolved != real && !strings.HasPrefix(resolved, real+string(filepath.Separator)) {
			http.NotFound(w, r)
			return
		}
		file, e := os.Open(resolved)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		defer file.Close()
		info, e := file.Stat()
		if e != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		contentType := mime.TypeByExtension(filepath.Ext(resolved))
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		http.ServeContent(w, r, filepath.Base(resolved), time.Time{}, file)
	})
}

package themes

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

var previewToken = regexp.MustCompile(`^[A-Za-z0-9_-]{40,100}$`)

func (s *Service) PreviewHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store, private")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
		h.Set("X-Frame-Options", "DENY")
		configured, e := url.Parse(s.PreviewOrigin("example", ""))
		if e != nil || configured.Host == "" {
			http.Error(w, "预览暂不可用，请从工作台重新打开。", 503)
			return
		}
		origin := configured.Scheme + "://" + r.Host
		if !s.IsPreviewOrigin(origin) {
			http.Error(w, "请从工作台打开预览。", 401)
			return
		}
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' https: data:; font-src 'self' data:; media-src 'self' https:; connect-src 'self'; form-action 'none'; frame-src 'none'; frame-ancestors 'none'; object-src 'none'; base-uri 'self'; worker-src "+origin+"/pagefind/pagefind-worker.js; sandbox allow-scripts allow-same-origin allow-forms")
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "预览仅供阅读。", 405)
			return
		}
		if r.Header.Get("Service-Worker") != "" || r.Header.Get("Sec-Fetch-Dest") == "serviceworker" {
			http.Error(w, "预览不支持离线缓存。", 403)
			return
		}
		if r.URL.Path == "/__preview/enter" {
			ticket := r.URL.Query().Get("ticket")
			if !previewToken.MatchString(ticket) {
				http.Error(w, "请从工作台打开预览。", 401)
				return
			}
			session, expires, e := s.ExchangePreviewTicket(r.Context(), ticket, origin)
			if e != nil {
				previewHTTPError(w, e)
				return
			}
			secure := configured.Scheme == "https"
			name := "sedge_preview"
			if secure {
				name = "__Host-sedge_preview"
			}
			expiry, _ := time.Parse(time.RFC3339Nano, expires)
			http.SetCookie(w, &http.Cookie{Name: name, Value: session, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, Path: "/", Expires: expiry})
			http.Redirect(w, r, "/", 303)
			return
		}
		cookieName := "sedge_preview"
		if configured.Scheme == "https" {
			cookieName = "__Host-sedge_preview"
		}
		cookie, _ := r.Cookie(cookieName)
		token := ""
		if cookie != nil {
			token = cookie.Value
		}
		_, directory, e := s.AuthenticatedPreview(r.Context(), token, origin)
		if e != nil {
			previewHTTPError(w, e)
			return
		}
		if directory == "" {
			http.Error(w, "预览会话已结束，请从工作台重新打开。", 401)
			return
		}
		requested, e := url.PathUnescape(r.URL.EscapedPath())
		if e != nil {
			http.Error(w, "页面地址无效。", 400)
			return
		}
		if strings.ContainsAny(requested, "\\\x00") {
			http.NotFound(w, r)
			return
		}
		for _, part := range strings.Split(requested, "/") {
			if part == "." || part == ".." {
				http.NotFound(w, r)
				return
			}
		}
		first := strings.Split(strings.TrimLeft(requested, "/"), "/")[0]
		if in(first, "api", "admin", "__preview") {
			http.NotFound(w, r)
			return
		}
		root, e := filepath.EvalSymlinks(directory)
		if e != nil {
			previewHTTPError(w, e)
			return
		}
		candidate := filepath.Join(root, filepath.FromSlash(strings.TrimLeft(requested, "/")))
		if !inside(root, candidate) {
			http.NotFound(w, r)
			return
		}
		status := 200
		info, e := os.Stat(candidate)
		if e == nil && info.IsDir() {
			candidate = filepath.Join(candidate, "index.html")
		}
		file, e := filepath.EvalSymlinks(candidate)
		if e != nil {
			file, e = filepath.EvalSymlinks(filepath.Join(root, "404.html"))
			status = 404
		}
		if e != nil || !inside(root, file) {
			http.NotFound(w, r)
			return
		}
		f, e := os.Open(file)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, e = f.Stat()
		if e != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		extension := strings.ToLower(filepath.Ext(file))
		contentType := mime.TypeByExtension(extension)
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		h.Set("Content-Type", contentType)
		h.Set("Accept-Ranges", "bytes")
		if extension == ".pdf" {
			h.Set("Content-Disposition", "attachment; filename=\"document.pdf\"")
			h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		}
		if status == 404 {
			h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
			w.WriteHeader(404)
			if r.Method != "HEAD" {
				_, _ = io.Copy(w, f)
			}
			return
		}
		// ServeContent handles validated single/multiple HTTP ranges and HEAD without
		// loading media into resident memory. No ETag allows stale private caching.
		http.ServeContent(w, r, filepath.Base(file), time.Time{}, f)
	})
}
func inside(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}
func previewHTTPError(w http.ResponseWriter, e error) {
	var typed *apierr.Error
	if errors.As(e, &typed) {
		http.Error(w, typed.Message, typed.Status)
		return
	}
	http.Error(w, "预览暂不可用，请从工作台重新打开。", 503)
}

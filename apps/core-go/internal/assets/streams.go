package assets

import (
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
)

var bundledURL = regexp.MustCompile(`^/_media/[a-f0-9-]{36}/(?:pdf/)?[a-zA-Z0-9_.-]+$`)
var singleRange = regexp.MustCompile(`^bytes=(\d*)-(\d*)$`)

func (s *Service) RegisterStreams(mux *http.ServeMux, writeError func(http.ResponseWriter, error)) {
	mux.Handle("GET /api/admin/assets/{id}/source", s.Security.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, e := routeID(r, "id")
		if e != nil {
			writeError(w, e)
			return
		}
		path, name, size, e := s.SourceDownload(r.Context(), security.FromContext(r.Context()), id)
		if e != nil {
			writeError(w, e)
			return
		}
		f, e := os.Open(path)
		if e != nil {
			writeError(w, e)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		if r.Method != "HEAD" {
			io.CopyN(w, f, size)
		}
	})))
	mux.HandleFunc("GET /_media/", func(w http.ResponseWriter, r *http.Request) {
		p, e := s.Security.Session(r)
		if e != nil {
			writeError(w, e)
			return
		}
		if p == nil {
			writeError(w, fail(401, "AUTH_REQUIRED", "请先登录"))
			return
		}
		if !bundledURL.MatchString(r.URL.Path) {
			writeError(w, fail(404, "LOCAL_MEDIA_MISSING", "素材不存在"))
			return
		}
		row, e := s.DB.One(r.Context(), "SELECT f.*,v.source_id FROM asset_files f JOIN asset_versions v ON v.id=f.version_id WHERE f.url=? AND f.remote_verified=1 AND v.state='ready'", r.URL.Path)
		if e != nil {
			writeError(w, e)
			return
		}
		if row == nil {
			writeError(w, fail(404, "LOCAL_MEDIA_MISSING", "素材不存在"))
			return
		}
		if _, e = s.AuthorizeAsset(r.Context(), p, row.String("source_id"), false); e != nil {
			writeError(w, e)
			return
		}
		if e = s.checkSourceScan(r.Context(), row.String("source_id")); e != nil {
			writeError(w, e)
			return
		}
		path, e := s.path(row.String("path"))
		if e != nil {
			writeError(w, fail(409, "LOCAL_MEDIA_INVALID", "素材路径无效"))
			return
		}
		size, digest, e := DigestFile(path)
		if e != nil || size != row.Int("size") || digest != row.String("sha256") {
			writeError(w, fail(409, "LOCAL_MEDIA_INVALID", "素材文件已改变，请从备份恢复"))
			return
		}
		if _, e = s.AuthorizeAsset(r.Context(), p, row.String("source_id"), false); e != nil {
			writeError(w, e)
			return
		}
		if e = s.checkSourceScan(r.Context(), row.String("source_id")); e != nil {
			writeError(w, e)
			return
		}
		f, e := os.Open(path)
		if e != nil {
			writeError(w, e)
			return
		}
		defer f.Close()
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Content-Type", row.String("mime"))
		w.Header().Set("Accept-Ranges", "bytes")
		if row.String("mime") == "application/pdf" {
			w.Header().Set("Content-Disposition", `attachment; filename="document.pdf"`)
			w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
		}
		start, end, status := int64(0), size-1, 200
		if value := r.Header.Get("Range"); value != "" {
			valid := true
			m := singleRange.FindStringSubmatch(value)
			if m == nil || (m[1] == "" && m[2] == "") {
				valid = false
			} else {
				if m[1] != "" {
					start, e = strconv.ParseInt(m[1], 10, 64)
					if e != nil {
						valid = false
					}
					if m[2] != "" {
						var n int64
						n, e = strconv.ParseInt(m[2], 10, 64)
						if e != nil {
							valid = false
						}
						end = min(n, end)
					}
				} else {
					var n int64
					n, e = strconv.ParseInt(m[2], 10, 64)
					if e != nil {
						valid = false
					}
					start = max(0, size-n)
				}
			}
			if !valid || start > end || start >= size {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
				w.WriteHeader(416)
				return
			}
			status = 206
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		}
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(status)
		if r.Method != "HEAD" {
			io.CopyN(w, io.NewSectionReader(f, start, end-start+1), end-start+1)
		}
	})
}

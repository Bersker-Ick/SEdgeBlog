package operations

import (
	"context"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func input(r *http.Request) (any, error) {
	raw, e := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024+1))
	if e != nil {
		return nil, e
	}
	if len(raw) > 2*1024*1024 {
		return nil, apierr.New(413, "TOO_LARGE", "请求内容过大")
	}
	return contracts.DecodeJSON(raw)
}
func (s *Service) RegisterRoutes(register func(string, bool, func(*http.Request) (any, int, error))) {
	add := func(pattern, capability string, fn func(*http.Request) (any, int, error)) {
		register(pattern, true, func(r *http.Request) (any, int, error) {
			if _, e := s.Security.Authorize(r.Context(), security.FromContext(r.Context()), capability, security.Resource{}); e != nil {
				return nil, 0, e
			}
			return fn(r)
		})
	}
	mutate := func(pattern, capability string, fn func(*http.Request) (any, int, error)) {
		add(pattern, capability, func(r *http.Request) (any, int, error) {
			if r.Body != nil {
				raw, e := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024+1))
				if e != nil {
					return nil, 0, e
				}
				if len(raw) > 2*1024*1024 {
					return nil, 0, apierr.New(413, "TOO_LARGE", "请求内容过大")
				}
				r.Body = io.NopCloser(strings.NewReader(string(raw)))
			}
			var out any
			status := 200
			e := s.DB.Tx(r.Context(), func(ctx context.Context) error {
				if _, e := s.Security.Authorize(ctx, security.FromContext(ctx), capability, security.Resource{}); e != nil {
					return e
				}
				var e error
				out, status, e = fn(r.WithContext(ctx))
				return e
			})
			return out, status, e
		})
	}
	add("GET /api/admin/operations", "backup.manage", func(r *http.Request) (any, int, error) { v, e := s.State(r.Context()); return v, 200, e })
	mutate("PUT /api/admin/operations", "backup.manage", func(r *http.Request) (any, int, error) {
		v, e := input(r)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.Update(r.Context(), v)
		return out, 200, e
	})
	mutate("POST /api/admin/operations/backups", "backup.manage", func(r *http.Request) (any, int, error) {
		v, e := input(r)
		if e != nil {
			return nil, 0, e
		}
		body, e := contracts.ParseObject("BackupOperationInputSchema", v)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.EnqueueBackup(r.Context(), security.FromContext(r.Context()), str(body, "operationId"))
		return out, 201, e
	})
	for _, action := range []string{"retry", "reconcile"} {
		mutate("POST /api/admin/operations/backups/{id}/"+action, "backup.manage", func(r *http.Request) (any, int, error) {
			e := s.RetryBackup(r.Context(), r.PathValue("id"), action == "reconcile", security.FromContext(r.Context()))
			return map[string]bool{"accepted": true}, 200, e
		})
	}
	mutate("POST /api/admin/operations/alerts/{id}/acknowledge", "backup.manage", func(r *http.Request) (any, int, error) {
		e := s.AcknowledgeAlert(r.Context(), r.PathValue("id"))
		return map[string]bool{"acknowledged": true}, 200, e
	})
	add("GET /api/admin/publish-schedules", "content.publish", func(r *http.Request) (any, int, error) {
		v, e := s.Schedules(r.Context(), r.URL.Query().Get("contentId"))
		return v, 200, e
	})
	// Schedule publication preparation may call an executor; service methods hold
	// only their final mutation under the writer.
	add("POST /api/admin/publish-schedules", "content.publish", func(r *http.Request) (any, int, error) {
		v, e := input(r)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.SchedulePublish(r.Context(), security.FromContext(r.Context()), v)
		return out, 201, e
	})
	add("POST /api/admin/publish-schedules/{id}/reschedule", "content.publish", func(r *http.Request) (any, int, error) {
		v, e := input(r)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.ReschedulePublish(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), v)
		return out, 200, e
	})
	mutate("DELETE /api/admin/publish-schedules/{id}", "content.publish", func(r *http.Request) (any, int, error) {
		v, e := input(r)
		if e != nil {
			return nil, 0, e
		}
		body, e := contracts.ParseObject("ScheduleCancelInputSchema", v)
		if e != nil {
			return nil, 0, e
		}
		e = s.CancelSchedule(r.Context(), r.PathValue("id"), num(body, "baseRevision"))
		return map[string]bool{"cancelled": true}, 200, e
	})
	add("POST /api/admin/backups", "backup.manage", func(r *http.Request) (any, int, error) {
		v, e := s.CreateFullBackup(r.Context(), func() bool {
			_, e := s.Security.Authorize(r.Context(), security.FromContext(r.Context()), "backup.manage", security.Resource{})
			return e == nil
		})
		return v, 201, e
	})
	add("GET /api/admin/backups", "backup.manage", func(r *http.Request) (any, int, error) {
		rows, e := s.DB.Query(r.Context(), "SELECT id,path,created_at AS createdAt,size FROM backups ORDER BY created_at DESC")
		if e != nil {
			return nil, 0, e
		}
		out := []any{}
		for _, row := range rows {
			format := "sqlite"
			if strings.HasSuffix(row.String("path"), ".tar.gz") {
				format = "tar.gz"
			}
			delete(row, "path")
			row["format"] = format
			out = append(out, row)
		}
		return out, 200, nil
	})
}

// Download routes return files or the legacy bare JSON export, not an API data envelope.
func (s *Service) RegisterDownloads(mux *http.ServeMux) {
	mux.Handle("GET /api/admin/export", s.Security.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, e := s.ExportData(r.Context())
		if e != nil {
			security.WriteError(w, e)
			return
		}
		w.Header().Set("Content-Disposition", "attachment; filename=\"sedgeblog-export.json\"")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, encode(v))
	})))
	mux.Handle("GET /api/admin/backups/{id}", s.Security.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !idPattern.MatchString(id) {
			security.WriteError(w, apierr.New(400, "INVALID_ID", "备份编号无效"))
			return
		}
		row, e := s.DB.One(r.Context(), "SELECT path FROM backups WHERE id=?", id)
		if e != nil {
			security.WriteError(w, e)
			return
		}
		if row == nil {
			security.WriteError(w, apierr.New(404, "NOT_FOUND", "备份不存在"))
			return
		}
		path := row.String("path")
		meta, e := os.Lstat(path)
		if e != nil || !meta.Mode().IsRegular() {
			security.WriteError(w, apierr.New(404, "BACKUP_MISSING", "备份文件已不可用，请重新创建备份"))
			return
		}
		f, e := os.Open(path)
		if e != nil {
			security.WriteError(w, apierr.New(404, "BACKUP_MISSING", "备份文件已不可用，请重新创建备份"))
			return
		}
		defer f.Close()
		opened, e := f.Stat()
		if e != nil || !os.SameFile(meta, opened) {
			security.WriteError(w, apierr.New(409, "BACKUP_CHANGED", "备份文件已变更，请重新读取"))
			return
		}
		if _, e = s.Security.Authorize(r.Context(), security.FromContext(r.Context()), "backup.manage", security.Resource{}); e != nil {
			security.WriteError(w, e)
			return
		}
		if e = s.Security.RequireStepUp(r.Context(), security.FromContext(r.Context())); e != nil {
			security.WriteError(w, e)
			return
		}
		format, mime := "sqlite", "application/vnd.sqlite3"
		if strings.HasSuffix(path, ".tar.gz") {
			format, mime = "tar.gz", "application/gzip"
		}
		w.Header().Set("Content-Disposition", "attachment; filename=\""+id+"."+format+"\"")
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Content-Length", strconv.FormatInt(meta.Size(), 10))
		_, _ = io.Copy(w, f)
	})))
}

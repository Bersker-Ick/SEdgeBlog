package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (a *App) registerContent() {
	a.route("GET /api/admin/contents", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		fresh, e := a.Security.Authorize(r.Context(), p, "content.read", security.Resource{})
		if e != nil {
			return response{}, e
		}
		q := r.URL.Query()
		query := content.ListQueryFromValues(q.Get("kind"), q.Get("q"), q.Get("status"), q.Get("group"), q.Get("page"), q.Get("pageSize"))
		// Unpaged callers keep the flat list; the admin table asks for a page
		// so neither side loads or filters the whole library at once.
		if q.Get("page") == "" && q.Get("pageSize") == "" {
			query.Unpaged = true
			query.PageSize = 1
			page, e := a.Content.List(r.Context(), fresh, query)
			if e != nil {
				return response{}, e
			}
			return response{Data: page.Items}, nil
		}
		page, e := a.Content.List(r.Context(), fresh, query)
		if e != nil {
			return response{}, e
		}
		return response{Data: page}, nil
	})
	a.route("GET /api/admin/contents/{id}", true, func(r *http.Request) (response, error) {
		v, e := a.Content.Get(r.Context(), r.PathValue("id"))
		return response{Data: v}, e
	})
	for _, method := range []string{"POST", "PUT"} {
		pattern := method + " /api/admin/contents"
		if method == "PUT" {
			pattern += "/{id}"
		}
		a.route(pattern, true, func(r *http.Request) (response, error) {
			raw, e := body(r)
			if e != nil {
				return response{}, e
			}
			var saved *content.AdminContent
			e = a.DB.Tx(r.Context(), func(ctx context.Context) error {
				p, e := a.Security.Authorize(ctx, security.FromContext(r.Context()), "content.write", security.Resource{ContentID: r.PathValue("id")})
				if e != nil {
					return e
				}
				saved, e = a.Content.Save(ctx, raw, r.PathValue("id"), p.AccountID)
				return e
			})
			status := 200
			if r.Method == "POST" {
				status = 201
			}
			return response{Data: saved, Status: status}, e
		})
	}
	a.route("GET /api/admin/contents/{id}/revisions", true, func(r *http.Request) (response, error) {
		if _, e := a.Content.Row(r.Context(), r.PathValue("id")); e != nil {
			return response{}, e
		}
		rows, e := a.DB.Query(r.Context(), "SELECT revision,value,created_at FROM revisions WHERE content_id=? ORDER BY revision DESC", r.PathValue("id"))
		if e != nil {
			return response{}, e
		}
		out := make([]any, 0, len(rows))
		for _, row := range rows {
			out = append(out, map[string]any{"revision": row.Int("revision"), "createdAt": row.String("created_at"), "content": json.RawMessage(row.String("value"))})
		}
		return response{Data: out}, nil
	})
	a.route("GET /api/admin/settings", true, func(r *http.Request) (response, error) {
		v, e := a.settings(r.Context())
		if e != nil {
			return response{}, e
		}
		b, e := encoded(v)
		return response{Data: b}, e
	})
	a.route("PUT /api/admin/settings", true, func(r *http.Request) (response, error) {
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		v, e := contracts.ParseObject("SiteSettingsSchema", raw)
		if e != nil {
			return response{}, e
		}
		b, e := encoded(v)
		if e != nil {
			return response{}, e
		}
		e = a.DB.Tx(r.Context(), func(ctx context.Context) error {
			if _, e := a.Security.Recheck(ctx, security.FromContext(r.Context())); e != nil {
				return e
			}
			if _, e := a.DB.Exec(ctx, "UPDATE settings SET value=? WHERE id=1", string(b)); e != nil {
				return e
			}
			a.invalidateAllowedOrigins()
			auditID, e := database.NewID()
			if e != nil {
				return e
			}
			_, e = a.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,NULL,?)", auditID, "settings.save", database.Now())
			return e
		})
		return response{Data: b}, e
	})
}

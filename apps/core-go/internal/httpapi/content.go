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
		rows, e := a.DB.Query(r.Context(), "SELECT id FROM contents ORDER BY updated_at DESC")
		if e != nil {
			return response{}, e
		}
		out := make([]*content.AdminContent, 0, len(rows))
		p := security.FromContext(r.Context())
		for _, row := range rows {
			if _, e = a.Security.Authorize(r.Context(), p, "content.read", security.Resource{ContentID: row.String("id")}); e != nil {
				if pe, ok := e.(publicError); ok && pe.HTTPStatus() == 403 {
					continue
				}
				return response{}, e
			}
			item, e := a.Content.Get(r.Context(), row.String("id"))
			if e != nil {
				return response{}, e
			}
			kind := r.URL.Query().Get("kind")
			if kind != "" {
				var raw map[string]any
				json.Unmarshal(item.Content, &raw)
				if raw["kind"] != kind {
					continue
				}
			}
			out = append(out, item)
		}
		return response{Data: out}, nil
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
			_, e := a.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,NULL,?)", database.ID(), "settings.save", database.Now())
			return e
		})
		return response{Data: b}, e
	})
}

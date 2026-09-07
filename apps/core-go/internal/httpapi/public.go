package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func (a *App) ip(r *http.Request) string {
	if a.options.ClientIP != nil {
		return a.options.ClientIP(r)
	}
	return "direct"
}
func (a *App) registerPublic() {
	a.route("POST /api/public/visitor", false, func(r *http.Request) (response, error) {
		if e := a.Interactions.RateLimit(r.Context(), "visitor:"+cryptox.SHA256(a.ip(r)), 60, 600); e != nil {
			return response{}, e
		}
		token, e := a.Interactions.NewVisitor(r.Context())
		return response{Data: map[string]string{"token": token}, Status: 201}, e
	})
	a.route("GET /api/public/subjects/{id}", false, func(r *http.Request) (response, error) {
		id := r.PathValue("id")
		public, e := a.Content.PublicSubject(r.Context(), id)
		if e != nil {
			return response{}, e
		}
		liked := false
		sequence := int64(0)
		if token := r.Header.Get("X-Visitor-Token"); token != "" {
			actor, e := a.Interactions.Actor(r.Context(), token)
			if e != nil {
				return response{}, e
			}
			row, e := a.DB.One(r.Context(), "SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?", id, actor)
			if e != nil {
				return response{}, e
			}
			if row != nil {
				liked, sequence = row.Bool("liked"), row.Int("sequence")
			}
		}
		snapshot, e := a.Content.Snapshot(r.Context(), id)
		return response{Data: map[string]any{"snapshot": snapshot, "commentEnabled": public["commentEnabled"], "liked": liked, "likeSequence": sequence}}, e
	})
	a.route("GET /api/public/subjects/{id}/comments", false, func(r *http.Request) (response, error) {
		id := r.PathValue("id")
		if _, e := a.Content.PublicSubject(r.Context(), id); e != nil {
			return response{}, e
		}
		all, e := a.Content.PublicComments(r.Context(), id)
		if e != nil {
			return response{}, e
		}
		start := 0
		if cursor := r.URL.Query().Get("cursor"); cursor != "" {
			for i, c := range all {
				if c.ID == cursor {
					start = i + 1
					break
				}
			}
		}
		end := start + 50
		if end > len(all) {
			end = len(all)
		}
		var next any
		if end < len(all) {
			next = all[end-1].ID
		}
		return response{Data: map[string]any{"comments": all[start:end], "nextCursor": next}}, nil
	})
	a.route("POST /api/public/subjects/{id}/comments", false, func(r *http.Request) (response, error) {
		if e := a.Interactions.RateLimit(r.Context(), "comment-ip:"+cryptox.SHA256(a.ip(r)), 120, 600); e != nil {
			return response{}, e
		}
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, repeated, e := a.Interactions.AddComment(r.Context(), r.PathValue("id"), actor, raw)
		status := 201
		if repeated {
			status = 200
		}
		return response{Data: data, Status: status}, e
	})
	a.route("GET /api/public/operations/{id}", false, func(r *http.Request) (response, error) {
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		row, e := a.DB.One(r.Context(), "SELECT result FROM operations WHERE actor=? AND operation_id=?", actor, r.PathValue("id"))
		if e != nil {
			return response{}, e
		}
		if row == nil {
			return response{}, apierr.New(404, "OPERATION_NOT_FOUND", "尚未找到这次提交，请使用原内容重试")
		}
		var value map[string]any
		if e = json.Unmarshal([]byte(row.String("result")), &value); e != nil {
			return response{}, e
		}
		if id, ok := value["commentId"].(string); ok && id != "" {
			c, e := a.DB.One(r.Context(), "SELECT status FROM comments WHERE id=?", id)
			if e != nil {
				return response{}, e
			}
			if c != nil {
				value["status"] = c.String("status")
			}
		}
		return response{Data: value}, nil
	})
	a.route("PUT /api/public/subjects/{id}/like", false, func(r *http.Request) (response, error) {
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, e := a.Interactions.Like(r.Context(), r.PathValue("id"), actor, raw)
		return response{Data: data}, e
	})
	a.route("POST /api/public/subjects/{id}/view", false, func(r *http.Request) (response, error) {
		id := r.PathValue("id")
		if _, e := a.Content.PublicSubject(r.Context(), id); e != nil {
			return response{}, e
		}
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		e = a.DB.Tx(r.Context(), func(ctx context.Context) error {
			changed, e := a.DB.Exec(ctx, "INSERT OR IGNORE INTO views VALUES(?,?,?)", id, actor, database.Now()[:10])
			if e != nil {
				return e
			}
			n, e := changed.RowsAffected()
			if e != nil {
				return e
			}
			if n > 0 {
				_, e = a.DB.Exec(ctx, "INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)", time.Now().UnixMilli())
			}
			return e
		})
		if e != nil {
			return response{}, e
		}
		snapshot, e := a.Content.Snapshot(r.Context(), id)
		if e != nil {
			return response{}, e
		}
		return response{Data: map[string]any{"views": snapshot.Views}}, nil
	})
}

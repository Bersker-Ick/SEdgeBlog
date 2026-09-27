package httpapi

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"net/http"
)

func (a *App) registerComments() {
	a.Interactions.Security = a.Security
	a.Interactions.Invalidate = a.Publishing.Invalidate
	a.Interactions.QueueReply = a.Notifications.QueueReply
	a.Interactions.Refresh = func(ctx context.Context, targets []string) (any, error) {
		copy := *a.Publishing
		copy.Prepare = nil
		return copy.QueueServiceRefresh(ctx, targets)
	}
	a.moduleRoute("GET /api/admin/comments", true, func(r *http.Request) (any, int, error) {
		q := r.URL.Query()
		// A moderation backlog is read one page at a time; callers that want the
		// flat list keep asking for it without a cursor.
		if q.Get("limit") != "" || q.Get("cursor") != "" {
			v, e := a.Interactions.AdminCommentPage(r.Context(), security.FromContext(r.Context()), q.Get("status"), q.Get("limit"), q.Get("cursor"))
			return v, 200, e
		}
		v, e := a.Interactions.ListComments(r.Context(), security.FromContext(r.Context()), q.Get("status"))
		return v, 200, e
	})
	a.moduleRoute("PATCH /api/admin/comments/{id}", true, func(r *http.Request) (any, int, error) {
		raw, e := body(r)
		if e != nil {
			return nil, 0, e
		}
		input, e := contracts.ParseObject("CommentModerationInputSchema", raw)
		if e != nil {
			return nil, 0, e
		}
		status := content.Text(input, "status")
		ctx := r.Context()
		actor := security.FromContext(ctx)
		if _, e = a.Security.Authorize(ctx, actor, "comments.manage", security.Resource{}); e != nil {
			return nil, 0, e
		}
		current, e := a.DB.One(ctx, "SELECT status FROM comments WHERE id=?", r.PathValue("id"))
		if e != nil {
			return nil, 0, e
		}
		if current.String("status") == "approved" && status != "approved" {
			ctx, e = a.Publishing.Prepare(ctx, nil)
			if e != nil {
				return nil, 0, e
			}
		}
		targets, e := a.providerTargets(ctx)
		if e != nil {
			return nil, 0, e
		}
		ids := []string{}
		for _, target := range targets {
			ids = append(ids, target.ID)
		}
		v, e := a.Interactions.Moderate(ctx, actor, r.PathValue("id"), status, ids)
		return v, 200, e
	})
	a.moduleRoute("POST /api/admin/comments/{id}/reply", true, func(r *http.Request) (any, int, error) {
		raw, e := body(r)
		if e != nil {
			return nil, 0, e
		}
		v, e := a.Interactions.Reply(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), raw)
		return v, 201, e
	})
}

package httpapi

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"net/http"
	"path/filepath"
)

func (a *App) publicationTargets(requested []string) ([]string, error) {
	return publishing.ResolveTargets(requested, a.options.Targets)
}
func publicationReason(r *http.Request) (string, error) {
	var raw any = map[string]any{}
	if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		var e error
		raw, e = body(r)
		if e != nil {
			return "", e
		}
	}
	o, e := contracts.ParseObject("PublicationReasonInputSchema", raw)
	return content.Text(o, "reason"), e
}
func (a *App) registerPublication() {
	a.moduleRoute("POST /api/admin/publish", true, func(r *http.Request) (any, int, error) {
		raw, e := body(r)
		if e != nil {
			return nil, 0, e
		}
		out, e := a.Publishing.QueueAuthorizedPublication(r.Context(), security.FromContext(r.Context()), a.options.Targets, raw)
		return out, 202, e
	})
	a.moduleRoute("GET /api/admin/publish-operations/{id}", true, func(r *http.Request) (any, int, error) {
		v, e := a.Publishing.PublicationOperation(r.Context(), security.FromContext(r.Context()), r.PathValue("id"))
		return v, 200, e
	})
	a.moduleRoute("POST /api/admin/contents/{id}/withdraw", true, func(r *http.Request) (any, int, error) {
		v, e := a.Publishing.AuthorizedWithdraw(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), a.options.Targets)
		return v, 202, e
	})
	a.moduleRoute("POST /api/admin/releases/{id}/rollback", true, func(r *http.Request) (any, int, error) {
		reason, e := publicationReason(r)
		if e != nil {
			return nil, 0, e
		}
		v, e := a.Publishing.AuthorizedRollback(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), a.options.Targets, reason)
		return v, 202, e
	})
	a.moduleRoute("POST /api/admin/releases/{id}/retry", true, func(r *http.Request) (any, int, error) {
		reason, e := publicationReason(r)
		if e != nil {
			return nil, 0, e
		}
		id := r.PathValue("id")
		row, e := a.DB.One(r.Context(), "SELECT targets FROM releases WHERE id=?", id)
		if e != nil {
			return nil, 0, e
		}
		if row == nil {
			return nil, 0, apierr.New(404, "NOT_FOUND", "发布不存在")
		}
		var requested []string
		if e = json.Unmarshal([]byte(row.String("targets")), &requested); e != nil {
			return nil, 0, e
		}
		targets, e := a.publicationTargets(requested)
		if e != nil {
			return nil, 0, e
		}
		e = a.Publishing.RetryRelease(r.Context(), security.FromContext(r.Context()), id, targets, reason, func(ctx context.Context, id string) error {
			data := a.options.DataDir
			if data == "" {
				data = filepath.Dir(a.DB.Path)
			}
			directory := filepath.Join(data, "releases", id)
			row, e := a.DB.One(ctx, "SELECT b.executor_task_id,t.state FROM go_artifact_builds b LEFT JOIN go_executor_tasks t ON t.id=b.executor_task_id WHERE b.output_dir=?", directory)
			if e != nil {
				return e
			}
			if row == nil {
				return nil
			}
			switch row.String("state") {
			case "failed", "cancelled", "accepted", "released", "":
				_, e = a.DB.Exec(ctx, "DELETE FROM go_artifact_builds WHERE output_dir=?", directory)
				return e
			default:
				return apierr.New(409, "BUILD_RESULT_PENDING", "构建仍在执行或核对结果，请稍后重试")
			}

		})
		return map[string]bool{"queued": true}, 202, e
	})
	a.moduleRoute("GET /api/admin/releases", true, func(r *http.Request) (any, int, error) {
		query := r.URL.Query()
		page, e := a.Publishing.ReleasePageResult(r.Context(), security.FromContext(r.Context()), query.Get("limit"), query.Get("before"), query.Get("attention") == "1")
		return page, 200, e
	})
	a.moduleRoute("GET /api/admin/releases/{id}", true, func(r *http.Request) (any, int, error) {
		v, e := a.Publishing.ReleaseDetail(r.Context(), security.FromContext(r.Context()), r.PathValue("id"))
		return v, 200, e
	})
}

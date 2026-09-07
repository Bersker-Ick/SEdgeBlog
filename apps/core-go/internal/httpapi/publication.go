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
	if requested == nil {
		return append([]string{}, a.options.Targets...), nil
	}
	known := map[string]bool{}
	for _, id := range a.options.Targets {
		known[id] = true
	}
	for _, id := range requested {
		if !known[id] {
			return nil, apierr.New(400, "TARGET_UNKNOWN", "发布目标未配置")
		}
	}
	return requested, nil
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
		o, e := contracts.ParseObject("PublicationSelectionInputSchema", raw)
		if e != nil {
			return nil, 0, e
		}
		var input struct {
			Selections []publishing.Selection `json:"selections"`
			Targets    []string               `json:"targets"`
			Reason     string                 `json:"reason"`
		}
		b, _ := json.Marshal(o)
		if e = json.Unmarshal(b, &input); e != nil {
			return nil, 0, e
		}
		targets, e := a.publicationTargets(input.Targets)
		if e != nil {
			return nil, 0, e
		}
		out, e := a.Publishing.QueueAuthorizedRelease(r.Context(), security.FromContext(r.Context()), input.Selections, targets, input.Reason)
		return out, 202, e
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
		if _, e := a.Security.Authorize(r.Context(), security.FromContext(r.Context()), "content.publish", security.Resource{}); e != nil {
			return nil, 0, e
		}
		rows, e := a.DB.Query(r.Context(), "SELECT id,generation,created_at,state,error,revoked,bundle FROM releases ORDER BY generation DESC LIMIT 100")
		if e != nil {
			return nil, 0, e
		}
		out := []any{}
		for _, row := range rows {
			var b map[string]any
			if e = json.Unmarshal([]byte(row.String("bundle")), &b); e != nil {
				return nil, 0, e
			}
			deploys, e := a.DB.Query(r.Context(), "SELECT id,target,state,url,error FROM deployments WHERE release_id=? ORDER BY target", row.String("id"))
			if e != nil {
				return nil, 0, e
			}
			clean, e := a.DB.Query(r.Context(), "SELECT id,target,state,error FROM cleanup_jobs WHERE release_id=?", row.String("id"))
			if e != nil {
				return nil, 0, e
			}
			out = append(out, map[string]any{"id": row.String("id"), "generation": row.Int("generation"), "createdAt": row.String("created_at"), "state": row.String("state"), "error": row["error"], "revoked": row.Bool("revoked"), "theme": b["theme"], "deployments": deploys, "cleanup": clean})
		}
		return out, 200, nil
	})
}

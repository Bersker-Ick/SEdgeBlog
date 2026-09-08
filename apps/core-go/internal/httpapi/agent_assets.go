package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (a *App) agentOwnedJob(ctx context.Context, p *security.Principal, kind, id string) error {
	r, e := a.DB.One(ctx, "SELECT grant_id FROM agent_job_grants WHERE kind=? AND job_id=?", kind, id)
	if e != nil {
		return e
	}
	if r == nil || r.String("grant_id") != p.AgentGrantID {
		return apierr.New(404, "AGENT_JOB_MISSING", "此任务不属于当前 AI 授权")
	}
	return nil
}
func (a *App) agentBeginUpload(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	policy := agentapi.String(m, "storagePolicyId")
	if policy == "" {
		return nil, apierr.New(400, "STORAGE_POLICY_REQUIRED", "上传必须明确选择授权内的存储位置")
	}
	if _, e := a.Security.Authorize(ctx, p, "media.write", security.Resource{StoragePolicyID: policy, UploadBytes: agentNum(m, "size")}); e != nil {
		return nil, e
	}
	return a.Assets.CreateUpload(ctx, p, m)
}
func (a *App) registerAgentAssets() {
	a.Agents.Bind("uploads.begin", agentapi.Binding{Run: a.agentBeginUpload, External: true})
	a.Agents.Bind("uploads.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		if e := a.agentOwnedJob(ctx, p, "asset-upload", id); e != nil {
			return nil, e
		}
		return a.Assets.UploadReceipt(ctx, p, id)
	}})
	a.Agents.Bind("asset-jobs.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		if e := a.agentOwnedJob(ctx, p, "asset", id); e != nil {
			return nil, e
		}
		return a.Assets.Job(ctx, p, id)
	}})
	a.Agents.Bind("assets.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Assets.Get(ctx, p, agentapi.String(m, "id"))
	}})
	a.Agents.Bind("assets.search", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if _, e := a.Security.Authorize(ctx, p, "media.read", security.Resource{}); e != nil {
			return nil, e
		}
		filter := "archived=0 AND instr(lower(name||' '||alt||' '||group_name),lower(?))>0"
		args := []any{m["query"]}
		if p.Role != "owner" && p.Role != "admin" {
			filter += " AND (account_id=? OR shared=1)"
			args = append(args, p.AccountID)
		}
		count, e := a.DB.One(ctx, "SELECT count(*) total FROM asset_sources WHERE "+filter, args...)
		if e != nil {
			return nil, e
		}
		args = append(args, m["pageSize"], (agentNum(m, "page")-1)*agentNum(m, "pageSize"))
		rows, e := a.DB.Query(ctx, "SELECT id FROM asset_sources WHERE "+filter+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", args...)
		if e != nil {
			return nil, e
		}
		items := []any{}
		for _, r := range rows {
			v, e := a.Assets.Get(ctx, p, r.String("id"))
			if e != nil {
				return nil, e
			}
			items = append(items, v)
		}
		return map[string]any{"items": items, "page": m["page"], "pageSize": m["pageSize"], "total": count.Int("total")}, nil
	}})
	a.Agents.Bind("assets.references", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		// Read content references only; global theme/settings inventories are separate permissions.
		refs, e := a.Assets.MediaReferences(ctx, p, agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		out := []any{}
		for _, v := range refs {
			item := agentapi.Object(v)
			if item["kind"] == "revision" {
				out = append(out, item)
			}
		}
		return out, nil
	}})
	a.Agents.Bind("assets.rescan", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Assets.Rescan(ctx, p, agentapi.String(m, "id"), m["rescan"])
	}})
	a.Agents.Bind("assets.rescan.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		if e := a.agentOwnedJob(ctx, p, "asset-rescan", id); e != nil {
			return nil, e
		}
		return a.Assets.RescanJob(ctx, p, id)
	}})
	a.Agents.Bind("assets.retry", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		if e := a.agentOwnedJob(ctx, p, "asset", id); e != nil {
			return nil, e
		}
		return a.Assets.RetryJob(ctx, p, id, m["reconcile"] == true)
	}})
	a.Agents.Bind("assets.transfer.plan", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Assets.TransferVersion(ctx, p, agentapi.String(m, "id"), agentapi.String(m, "versionId"), m["transfer"])
	}, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		transfer := agentapi.Object(m["transfer"])
		if _, e := a.Security.Authorize(ctx, p, "media.write", security.Resource{StoragePolicyID: agentapi.String(transfer, "storagePolicyId")}); e != nil {
			return nil, e
		}
		return a.Assets.Get(ctx, p, agentapi.String(m, "id"))
	}, Summary: func(m map[string]any) (string, []agentapi.Change) {
		return "创建新的素材存储版本；文章中的现有地址保持原样", []agentapi.Change{{Label: "转存位置", Before: nil, After: agentapi.Object(m["transfer"])["storagePolicyId"]}}
	}})
}
func (a *App) agentUploadRoutes(mux *http.ServeMux, route func(string, func(*http.Request) (any, error))) {
	route("POST /api/agent/v1/uploads", func(r *http.Request) (any, error) {
		raw, e := body(r)
		if e != nil {
			return nil, e
		}
		return a.Agents.Invoke(r.Context(), security.FromContext(r.Context()), "uploads.begin", agentJSON(raw))
	})
	route("GET /api/agent/v1/uploads/{id}", func(r *http.Request) (any, error) {
		return a.Agents.Invoke(r.Context(), security.FromContext(r.Context()), "uploads.get", agentJSON(map[string]any{"id": r.PathValue("id")}))
	})
	route("GET /api/agent/v1/asset-jobs/{id}", func(r *http.Request) (any, error) {
		return a.Agents.Invoke(r.Context(), security.FromContext(r.Context()), "asset-jobs.get", agentJSON(map[string]any{"id": r.PathValue("id")}))
	})
	authenticate := func(r *http.Request) (*security.Principal, error) {
		p := *security.FromContext(r.Context())
		p.AgentOperation = "uploads.begin"
		if e := a.Security.AuthorizeAgentOperation(r.Context(), &p, "uploads.begin"); e != nil {
			return nil, e
		}
		if e := a.agentOwnedJob(r.Context(), &p, "asset-upload", r.PathValue("id")); e != nil {
			return nil, e
		}
		return &p, nil
	}
	route("PUT /api/agent/v1/uploads/{id}/parts/{part}", func(r *http.Request) (any, error) {
		p, e := authenticate(r)
		if e != nil {
			return nil, e
		}
		part, e := strconv.ParseInt(r.PathValue("part"), 10, 64)
		if e != nil || part < 0 {
			return nil, apierr.New(400, "INVALID_PART", "分片编号无效")
		}
		return a.Assets.ReceivePart(r.Context(), p, r.PathValue("id"), part, r.Header.Get("X-Part-SHA256"), http.MaxBytesReader(nil, r.Body, (5<<20)+1))
	})
	route("POST /api/agent/v1/uploads/{id}/complete", func(r *http.Request) (any, error) {
		p, e := authenticate(r)
		if e != nil {
			return nil, e
		}
		return a.Assets.CompleteUpload(r.Context(), p, r.PathValue("id"))
	})
	route("DELETE /api/agent/v1/uploads/{id}", func(r *http.Request) (any, error) {
		p, e := authenticate(r)
		if e != nil {
			return nil, e
		}
		return a.Assets.CancelUpload(r.Context(), p, r.PathValue("id"))
	})
}

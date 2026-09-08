package httpapi

import (
	"context"
	"encoding/json"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/diagnostics"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (a *App) registerAgentDiagnostics() {
	d := &diagnostics.Service{DB: a.DB, Security: a.Security}
	a.Agents.Bind("diagnostics.create", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return d.Diagnose(ctx, p, agentapi.String(m, "runbookId"), agentapi.String(m, "objectId"))
	}})
	a.Agents.Bind("diagnostics.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return d.Evidence(ctx, p, agentapi.String(m, "id"))
	}})
	report := func(ctx context.Context, p *security.Principal, id string) (diagnostics.Report, error) {
		v, e := d.Evidence(ctx, p, id)
		if e != nil {
			return diagnostics.Report{}, e
		}
		var r diagnostics.Report
		e = json.Unmarshal(agentJSON(v), &r)
		return r, e
	}
	repairActor := func(ctx context.Context, p *security.Principal, action string) (*security.Principal, error) {
		clone := *p
		switch action {
		case "asset.retry":
			clone.AgentOperation = "assets.retry"
		case "release.reconcile", "release.retry":
			clone.AgentOperation = "release.reconcile"
		default:
			return nil, apierr.New(400, "RUNBOOK_UNAVAILABLE", "此诊断未提供可执行修复")
		}
		if e := a.Security.AuthorizeAgentOperation(ctx, &clone, clone.AgentOperation); e != nil {
			return nil, e
		}
		return &clone, nil
	}
	a.Agents.Bind("repairs.plan", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		actor, e := repairActor(ctx, p, agentapi.String(m, "action"))
		if e != nil {
			return nil, e
		}
		id := agentapi.String(m, "objectId")
		switch m["action"] {
		case "asset.retry":
			if e = a.agentOwnedJob(ctx, actor, "asset", id); e != nil {
				return nil, e
			}
			return a.Assets.RetryJob(ctx, actor, id, false)
		case "release.reconcile":
			return a.agentReconcileRelease(ctx, actor, id)
		case "release.retry":
			return a.agentRetryRelease(ctx, actor, id)
		}
		return nil, apierr.New(400, "RUNBOOK_UNAVAILABLE", "此修复不可用")
	}, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		r, e := report(ctx, p, agentapi.String(m, "diagnosticId"))
		if e != nil {
			return nil, e
		}
		action := agentapi.String(m, "action")
		id := agentapi.String(m, "objectId")
		allowed := map[string]string{"asset.retry": "asset-retry-v1", "release.retry": "release-retry-v1", "release.reconcile": "deployment-reconcile-v1"}[action]
		found := false
		for _, v := range r.AllowedRunbooks {
			if v == allowed {
				found = true
			}
		}
		if !found {
			return nil, apierr.New(409, "RUNBOOK_NOT_SUPPORTED", "诊断证据不支持这项修复")
		}
		// Only an object present in the stored evidence can be acted upon.
		present := r.ObjectID == id
		for _, item := range r.Evidence {
			for _, v := range item.Values {
				if v["id"] == id || v["release_id"] == id || v["job_id"] == id {
					present = true
				}
			}
		}
		if !present {
			return nil, apierr.New(403, "REPAIR_OBJECT_MISMATCH", "修复对象不在诊断证据中")
		}
		actor, e := repairActor(ctx, p, action)
		if e != nil {
			return nil, e
		}
		if action == "asset.retry" {
			if e = a.agentOwnedJob(ctx, actor, "asset", id); e != nil {
				return nil, e
			}
			return a.DB.One(ctx, "SELECT id,state,attempts,updated_at FROM asset_jobs WHERE id=?", id)
		}
		if _, e = a.agentReleaseScope(ctx, actor, id); e != nil {
			return nil, e
		}
		return a.DB.Query(ctx, "SELECT id,target,state,generation FROM deployments WHERE release_id=? ORDER BY target", id)
	}, Summary: func(m map[string]any) (string, []agentapi.Change) {
		return "按诊断证据处理原任务", []agentapi.Change{{Label: "诊断", Before: nil, After: m["diagnosticId"]}, {Label: "修复对象", Before: m["objectId"], After: m["action"]}}
	}})
	a.Agents.Bind("repairs.verify", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		r, e := report(ctx, p, agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		return d.Diagnose(ctx, p, r.RunbookID, r.ObjectID)
	}})
}

package httpapi

import (
	"context"
	"encoding/json"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func updateContains(values []string, s string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}
func updateClean(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if len(k) > 0 && k[0] != '_' {
			out[k] = v
		}
	}
	return out
}
func (a *App) agentUpdateGuard(ctx context.Context, p *security.Principal, m map[string]any, action string) error {
	g, e := a.agentGrant(ctx, p)
	if e != nil {
		return e
	}
	if p.Role != "owner" || g.UpdateScope == nil {
		return apierr.New(403, "AGENT_UPDATE_SCOPE_REQUIRED", "请由站长明确授权更新范围")
	}
	scope := g.UpdateScope
	if action == "source-probe" {
		if m["candidate"] != nil {
			return apierr.New(403, "SOURCE_APPROVAL_REQUIRED", "新地址须经本人批准后才能测试")
		}
		if !updateContains(scope.SourceIDs, agentapi.String(m, "profileId")) || agentInt(m, "maxProbeBytes") > scope.MaxProbeBytes {
			return apierr.New(403, "AGENT_UPDATE_SCOPE_EXCEEDED", "来源或测试流量超出授权")
		}
	}
	if action == "repair-plan" || action == "repair" {
		if !updateContains(scope.AllowedRepairActions, agentapi.String(m, "action")) {
			return apierr.New(403, "AGENT_UPDATE_SCOPE_EXCEEDED", "此修复不在授权范围内")
		}
	}
	if action == "download" && scope.MaxDownloadBytes == 0 {
		return apierr.New(403, "AGENT_UPDATE_SCOPE_EXCEEDED", "此授权没有下载预算")
	}
	if action == "source-plan" {
		return nil
	} // local formatting only until approved execution
	if action == "operation" || action == "diagnose" || action == "verify" || action == "source-list" || action == "status" || action == "progress-grant" {
		return nil
	}
	status, e := a.callUpdate(ctx, "status", p, map[string]any{})
	if e != nil {
		return e
	}
	s, _ := status.(map[string]any)
	profile, _ := s["sourceProfile"].(map[string]any)
	if profile == nil || !updateContains(scope.SourceIDs, agentapi.String(profile, "id")) {
		return apierr.New(403, "AGENT_UPDATE_SCOPE_EXCEEDED", "当前更新来源不在授权范围内")
	}
	releaseID := agentapi.String(m, "releaseId")
	if releaseID != "" {
		found := false
		releases, _ := s["releases"].([]any)
		for _, v := range releases {
			r, _ := v.(map[string]any)
			if agentapi.String(r, "releaseId") == releaseID {
				found = updateContains(scope.ReleaseKinds, agentapi.String(r, "kind")) && updateContains(scope.Channels, agentapi.String(r, "channel"))
				if want := agentapi.String(m, "manifestDigest"); want != "" {
					if got := agentapi.String(r, "manifestDigest"); got != "" && want != got {
						found = false
					}
				}
				break
			}
		}
		if !found {
			return apierr.New(403, "AGENT_UPDATE_SCOPE_EXCEEDED", "目标发行不在授权范围内")
		}
	}
	return nil
}
func (a *App) registerAgentUpdates() {
	if a.options.Updates.Caller == nil {
		return
	}
	a.Agents.ReconcileUpdate = a.reconcileAgentUpdate
	for name, action := range map[string]string{"updates.status": "status", "updates.check": "check", "updates.analyze": "analyze", "updates.sources.list": "source-list", "updates.sources.probe": "source-probe", "updates.download": "download", "updates.operation.get": "operation", "updates.diagnose": "diagnose", "updates.verify": "verify", "theme-updates.list": "theme-list", "theme-updates.analyze": "analyze"} {
		a.Agents.Bind(name, agentapi.Binding{External: true, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
			if e := a.agentUpdateGuard(ctx, p, m, action); e != nil {
				return nil, e
			}
			return a.callUpdate(ctx, action, p, m)
		}})
	}
	for _, spec := range []struct{ name, prepare, execute string }{
		{"updates.apply.plan", "plan", "apply"},
		{"updates.sources.change.plan", "source-plan", "source-apply"},
		{"updates.repair.plan", "repair-plan", "repair"},
		{"theme-updates.install.plan", "theme-plan", "theme-install"},
	} {
		a.Agents.Bind(spec.name, agentapi.Binding{External: true,
			Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
				if e := a.agentUpdateGuard(ctx, p, m, spec.prepare); e != nil {
					return nil, e
				}
				plan, e := a.callUpdate(ctx, spec.prepare, p, updateClean(m))
				if e != nil {
					return nil, e
				}
				hp, ok := plan.(map[string]any)
				if !ok || agentapi.String(hp, "planId") == "" || agentapi.String(hp, "digest") == "" {
					return nil, apierr.New(503, "UPDATE_PLAN_INVALID", "更新计划暂时不可用")
				}
				m["_hostPlan"] = hp
				agentBefore(m, "审核更新目标、维护影响和恢复方式", agentapi.Change{Label: "更新计划", After: agentPick(hp, "releaseId", "version", "changes", "backupImpact", "maintenance", "blockers")})
				status, e := a.callUpdate(ctx, "status", p, map[string]any{})
				if e != nil {
					return nil, e
				}
				s, _ := status.(map[string]any)
				return map[string]any{"hostPlanId": hp["planId"], "digest": hp["digest"], "current": s["current"], "sourceRevision": s["sourceProfileRevision"], "source": s["sourceProfile"]}, nil
			},
			Summary: agentChanges,
			Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
				if e := a.agentUpdateGuard(ctx, p, m, spec.prepare); e != nil {
					return nil, e
				}
				if e := a.Agents.ApprovalCheck(ctx, p); e != nil {
					return nil, e
				}
				hp, ok := m["_hostPlan"].(map[string]any)
				if !ok {
					return nil, apierr.New(409, "PLAN_STALE", "请重新准备更新计划")
				}
				id := agentapi.String(m, "operationId")
				payload := map[string]any{"operationId": id, "planId": hp["planId"], "digest": hp["digest"]}
				if spec.execute == "repair" {
					payload["action"] = m["action"]
					payload["hostOperationId"] = m["hostOperationId"]
					payload["diagnosticId"] = m["diagnosticId"]
					payload["evidenceDigest"] = m["evidenceDigest"]
				}
				if spec.execute == "theme-install" {
					return a.runThemeUpdate(ctx, p, payload)
				}
				// Reserve the host association before a checkpoint can copy this database.
				if _, e := a.DB.Exec(ctx, "INSERT OR IGNORE INTO update_audit_links VALUES(?,?,?,?,?,?)", id, p.AccountID, p.AgentGrantID, id, p.AgentApprovalID, database.Now()); e != nil {
					return nil, e
				}
				return a.callUpdate(ctx, spec.execute, p, payload)
			},
		})
	}
}
func (a *App) updateAgentProgressGrant(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	if e := a.Security.AuthorizeAgentOperation(ctx, p, "updates.apply.plan"); e != nil {
		return nil, e
	}
	id := agentapi.String(m, "agentPlanId")
	if id == "" {
		return a.callUpdate(ctx, "progress-grant", p, map[string]any{"operationId": m["hostOperationId"], "kind": "agent"})
	}
	row, e := a.DB.One(ctx, "SELECT * FROM agent_plans WHERE id=? AND grant_id=? AND account_id=? AND operation='updates.apply.plan' AND state='approved' AND expires_at>?", id, p.AgentGrantID, p.AccountID, database.Now())
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, apierr.New(409, "PLAN_NOT_APPROVED", "请先在后台批准本次安装计划")
	}
	var input map[string]any
	if e = json.Unmarshal([]byte(row.String("input_json")), &input); e != nil {
		return nil, e
	}
	hp, _ := input["_hostPlan"].(map[string]any)
	if hp == nil {
		return nil, apierr.New(409, "PLAN_STALE", "更新计划无效")
	}
	actor := *p
	actor.AgentApprovalID = id
	operationID := agentapi.String(input, "operationId")
	v, e := a.callUpdate(ctx, "progress-grant", &actor, map[string]any{"operationId": operationID, "planId": hp["planId"], "digest": hp["digest"], "kind": "agent"})
	if e != nil {
		return nil, e
	}
	_, e = a.DB.Exec(ctx, "INSERT OR IGNORE INTO update_audit_links VALUES(?,?,?,?,?,?)", operationID, p.AccountID, p.AgentGrantID, operationID, id, database.Now())
	return v, e
}

func (a *App) reconcileAgentUpdate(ctx context.Context, p *security.Principal, m map[string]any) (any, bool, error) {
	g, e := a.agentGrant(ctx, p)
	if e != nil {
		return nil, false, e
	}
	if g.UpdateScope == nil {
		return nil, false, nil
	}
	planID := agentapi.String(m, "planId")
	if planID == "" {
		return nil, false, nil
	}
	row, e := a.DB.One(ctx, "SELECT operation,digest FROM agent_plans WHERE id=? AND grant_id=? AND account_id=?", planID, p.AgentGrantID, p.AccountID)
	if e != nil {
		return nil, false, e
	}
	if row != nil && row.String("operation") != "updates.apply.plan" && row.String("operation") != "updates.repair.plan" {
		return nil, false, nil
	}
	if row != nil {
		if e := a.Security.AuthorizeAgentOperation(ctx, p, row.String("operation")); e != nil {
			return nil, false, e
		}
	}
	if row != nil && row.String("digest") != agentapi.String(m, "digest") {
		return nil, false, apierr.New(409, "PLAN_STALE", "计划摘要不一致")
	}
	clone := *p
	clone.AgentApprovalID = planID
	actor, e := a.updateDelegation(ctx, &clone)
	if e != nil {
		return nil, false, e
	}
	raw, e := a.options.Updates.Caller.Call(ctx, "agent-reconcile", actor, map[string]any{})
	if e != nil {
		return nil, false, apierr.New(503, "UPDATER_UNAVAILABLE", "请先核对原更新结果")
	}
	var result map[string]any
	if e = json.Unmarshal(raw, &result); e != nil {
		return nil, false, e
	}
	found, _ := result["found"].(bool)
	if !found {
		return nil, false, nil
	}
	operation, ok := result["operation"].(map[string]any)
	if !ok {
		return nil, false, apierr.New(409, "PLAN_STALE", "原更新回执无效")
	}
	originalOperation := ""
	switch operation["kind"] {
	case "apply":
		originalOperation = "updates.apply.plan"
	case "repair":
		originalOperation = "updates.repair.plan"
	}
	if originalOperation == "" || (row != nil && row.String("operation") != originalOperation) {
		return nil, false, apierr.New(409, "PLAN_STALE", "原更新操作不匹配")
	}
	if e := a.Security.AuthorizeAgentOperation(ctx, p, originalOperation); e != nil {
		return nil, false, e
	}
	delete(result, "found")
	return result, true, nil
}

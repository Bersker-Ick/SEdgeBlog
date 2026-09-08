package httpapi

import (
	"context"
	"encoding/json"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/themes"
)

func (a *App) agentPreviewRow(ctx context.Context, p *security.Principal, id string) (database.Row, error) {
	if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
		return nil, e
	}
	linked, e := a.DB.One(ctx, "SELECT 1 FROM agent_job_grants WHERE kind='theme-preview' AND job_id=? AND grant_id=?", id, p.AgentGrantID)
	if e != nil {
		return nil, e
	}
	if linked == nil {
		return nil, apierr.New(404, "PREVIEW_NOT_FOUND", "此连接没有该预览")
	}
	r, e := a.DB.One(ctx, "SELECT id,state,bundle,base_fingerprint,selection_revision,package_digest,config_revision,created_at,expires_at,published_release_id FROM theme_previews WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "PREVIEW_NOT_FOUND", "预览不存在")
	}
	var bundle struct {
		Contents []publishing.Selection `json:"contents"`
	}
	if e = json.Unmarshal([]byte(r.String("bundle")), &bundle); e != nil {
		return nil, e
	}
	for _, sel := range bundle.Contents {
		if _, e = a.Security.Authorize(ctx, p, "settings.manage", security.Resource{ContentID: sel.ID}); e != nil {
			return nil, e
		}
	}
	return r, nil
}
func (a *App) agentThemePreview(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	selections := []publishing.Selection{}
	objects := []themes.Object{}
	for _, raw := range func() []any { v, _ := m["selections"].([]any); return v }() {
		item := agentapi.Object(raw)
		selections = append(selections, publishing.Selection{ID: agentapi.String(item, "id"), Revision: agentInt(item, "revision")})
		o, e := toObject(item)
		if e != nil {
			return nil, e
		}
		objects = append(objects, o)
	}
	authorize := func(ctx context.Context) error {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return e
		}
		effective, e := a.Publishing.Selected(ctx, selections)
		if e != nil {
			return e
		}
		for _, item := range effective {
			if _, e = a.Security.Authorize(ctx, p, "content.read", security.Resource{ContentID: content.Text(item, "id")}); e != nil {
				return e
			}
		}
		return nil
	}
	if e := authorize(ctx); e != nil {
		return nil, e
	}
	input := themes.PreviewInput{PackageDigest: agentapi.String(m, "packageDigest"), ConfigRevision: agentInt(m, "configRevision"), SelectionRevision: agentInt(m, "selectionRevision"), Selections: objects}
	result, e := a.Themes.CreatePreviewAuthorized(security.WithPrincipal(ctx, p), input, a.options.Security.AgentIssuer, authorize)
	if e != nil {
		return nil, e
	}
	safe := agentPick(result, "id", "state", "createdAt", "expiresAt", "stale", "contentCount")
	safe["reviewUrl"] = "/admin/ai?preview=" + agentapi.String(result, "id")
	return safe, nil
}
func (a *App) agentThemePublishFingerprint(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	r, e := a.agentPreviewRow(ctx, p, agentapi.String(m, "id"))
	if e != nil {
		return nil, e
	}
	preview, e := a.Themes.Preview(ctx, r.String("id"))
	if e != nil {
		return nil, e
	}
	if preview["state"] != "ready" || preview["stale"] == true {
		return nil, apierr.New(409, "THEME_PREVIEW_STALE", "请先生成有效的主题预览")
	}
	if r.String("published_release_id") != "" {
		return nil, apierr.New(409, "THEME_ALREADY_PUBLISHED", "该预览已用于发布，请查询原发布结果")
	}
	targets, e := a.agentTargets(ctx, p, m["targets"])
	if e != nil {
		return nil, e
	}
	var bundle struct {
		Contents []publishing.Selection `json:"contents"`
	}
	if e = json.Unmarshal([]byte(r.String("bundle")), &bundle); e != nil {
		return nil, e
	}
	for _, sel := range bundle.Contents {
		if _, e = a.Security.Authorize(ctx, p, "content.publish", security.Resource{ContentID: sel.ID}); e != nil {
			return nil, e
		}
	}
	configured, e := a.providerTargets(ctx)
	if e != nil {
		return nil, e
	}
	bindings := []any{}
	for _, id := range targets {
		found := false
		for _, target := range configured {
			if target.ID == id {
				head, e := a.DB.One(ctx, "SELECT max(generation) generation FROM deployments WHERE target=?", id)
				if e != nil {
					return nil, e
				}
				bindings = append(bindings, map[string]any{"id": id, "bindingDigest": agentapi.Hash(target), "head": head})
				found = true
				break
			}
		}
		if !found {
			return nil, apierr.New(409, "TARGET_UNAVAILABLE", "发布位置当前不可用")
		}
	}
	state, e := a.DB.One(ctx, "SELECT selected_digest,selection_revision,published_snapshot FROM theme_state WHERE id=1")
	if e != nil {
		return nil, e
	}
	before := map[string]any{}
	var snapshot map[string]any
	_ = json.Unmarshal([]byte(state.String("published_snapshot")), &snapshot)
	before = agentPick(snapshot, "packageDigest", "configRevision", "selectionRevision")
	agentBefore(m, "发布已预览的外观与冻结内容", agentapi.Change{Label: "已发布外观", Before: before, After: map[string]any{"packageDigest": r["package_digest"], "configRevision": r["config_revision"]}}, agentapi.Change{Label: "发布位置", Before: nil, After: targets}, agentapi.Change{Label: "冻结内容修订", Before: nil, After: bundle.Contents}, agentapi.Change{Label: "外观预览", Before: nil, After: "/admin/ai?preview=" + r.String("id")})
	return map[string]any{"preview": r, "selection": state, "targets": bindings}, nil
}
func (a *App) agentThemePublish(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	r, e := a.agentPreviewRow(ctx, p, agentapi.String(m, "id"))
	if e != nil {
		return nil, e
	}
	targets, e := a.agentTargets(ctx, p, m["targets"])
	if e != nil {
		return nil, e
	}
	var bundle struct {
		Contents []publishing.Selection `json:"contents"`
	}
	if e = json.Unmarshal([]byte(r.String("bundle")), &bundle); e != nil {
		return nil, e
	}
	grant, e := a.Publishing.CreatePublicationGrant(ctx, p, bundle.Contents, targets, agentapi.String(m, "reason"), nil)
	if e != nil {
		return nil, e
	}
	published, e := a.Themes.PublishPreview(ctx, r.String("id"), targets)
	if e != nil {
		return nil, e
	}
	releaseID := content.Text(published, "releaseId")
	if _, e = a.DB.Exec(ctx, "INSERT INTO release_review_links VALUES(?,?)", releaseID, grant); e != nil {
		return nil, e
	}
	if e = a.Security.BindAgentJob(ctx, p, "release", releaseID); e != nil {
		return nil, e
	}
	return map[string]any{"releaseId": releaseID, "generation": content.Number(content.Value(published, "generation")), "state": "queued", "targets": targets}, nil
}
func (a *App) agentStorageProbeFingerprint(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	id := agentapi.String(m, "id")
	if _, e := a.Security.Authorize(ctx, p, "storage.manage", security.Resource{StoragePolicyID: id}); e != nil {
		return nil, e
	}
	binding, e := a.Storage.Select(ctx, p, id, "", true)
	if e != nil {
		return nil, e
	}
	cfg, e := a.Storage.Config(ctx, binding)
	if e != nil {
		return nil, e
	}
	fingerprint := ""
	if binding.Driver != "local-bundle" {
		fingerprint, e = a.Storage.CredentialFingerprint(ctx, cfg.CredentialRef)
		if e != nil {
			return nil, e
		}
	}
	policy, e := a.DB.One(ctx, "SELECT id,name,driver,revision,enabled FROM storage_policies WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	impact := "核对存储读取权限"
	if m["mode"] == "write" {
		impact = "上传一个固定小图片，核对内容与交付响应后按归属删除；清理未完成时保留原操作核对"
	}
	if binding.Driver == "local-bundle" {
		impact = "检查本地随站发布策略，不创建远端对象"
	}
	agentBefore(m, "检查“"+policy.String("name")+"”的存储访问", agentapi.Change{Label: "存储位置", Before: policy.String("name"), After: policy.String("name")}, agentapi.Change{Label: "检查影响", Before: nil, After: impact})
	return map[string]any{"binding": binding, "credentialsDigest": fingerprint, "policy": policy}, nil
}
func (a *App) agentStorageProbeReceipt(ctx context.Context, p *security.Principal, id string) (any, error) {
	if e := a.agentGuard(ctx, p, "storage.manage"); e != nil {
		return nil, e
	}
	// A browser-created probe is not readable by an unrelated machine grant.
	plan, e := a.DB.One(ctx, "SELECT id,state,input_json,result_json FROM agent_plans WHERE account_id=? AND grant_id=? AND operation='storage.probe.plan' AND json_extract(input_json,'$.operationId')=? ORDER BY created_at DESC LIMIT 1", p.AccountID, p.AgentGrantID, id)
	if e != nil {
		return nil, e
	}
	if plan == nil {
		return nil, apierr.New(404, "PROBE_NOT_FOUND", "找不到此连接的探测记录")
	}
	var input map[string]any
	if e = json.Unmarshal([]byte(plan.String("input_json")), &input); e != nil {
		return nil, e
	}
	if _, e = a.Security.Authorize(ctx, p, "storage.manage", security.Resource{StoragePolicyID: agentapi.String(input, "id")}); e != nil {
		return nil, e
	}
	row, e := a.DB.One(ctx, "SELECT state,result,lease_until FROM storage_policy_probes WHERE actor_id=? AND operation_id=?", p.AccountID, id)
	if e != nil {
		return nil, e
	}
	if row == nil {
		var result map[string]any
		_ = json.Unmarshal([]byte(plan.String("result_json")), &result)
		return map[string]any{"operationId": id, "planId": plan["id"], "state": plan["state"], "result": agentPick(result, "ok", "message", "retrySameOperation")}, nil
	}
	var result map[string]any
	_ = json.Unmarshal([]byte(row.String("result")), &result)
	if row.String("state") == "cleanup" {
		result = map[string]any{"ok": false, "message": "探针清理尚未完成，请继续核对清理结果", "retrySameOperation": true}
	}
	return map[string]any{"operationId": id, "planId": plan["id"], "state": row["state"], "leaseUntil": row["lease_until"], "cleanupPending": row.String("state") == "cleanup", "result": agentPick(result, "ok", "message", "retrySameOperation")}, nil
}
func (a *App) agentStorageProbeResume(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	id := agentapi.String(m, "probeOperationId")
	if _, e := a.agentStorageProbeReceipt(ctx, p, id); e != nil {
		return nil, e
	}
	plan, e := a.DB.One(ctx, "SELECT input_json,state FROM agent_plans WHERE account_id=? AND grant_id=? AND operation='storage.probe.plan' AND json_extract(input_json,'$.operationId')=? ORDER BY created_at DESC LIMIT 1", p.AccountID, p.AgentGrantID, id)
	if e != nil {
		return nil, e
	}
	if plan == nil || plan.String("state") != "executed" {
		return nil, apierr.New(409, "PROBE_NOT_EXECUTED", "原检查尚未执行完成，请先查询原操作")
	}
	row, e := a.DB.One(ctx, "SELECT state FROM storage_policy_probes WHERE actor_id=? AND operation_id=?", p.AccountID, id)
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("state") == "completed" {
		return a.agentStorageProbeReceipt(ctx, p, id)
	}
	if row.String("state") != "cleanup" {
		return nil, apierr.New(409, "PROBE_NOT_CLEANUP", "原检查仍在进行，请先查询原操作")
	}
	var input map[string]any
	if e = json.Unmarshal([]byte(plan.String("input_json")), &input); e != nil {
		return nil, e
	}
	// Reuse only the approved policy, mode and domain operation identity. The
	// storage service checks ownership, frozen binding and credentials on resume.
	if _, e = a.Storage.Probe(ctx, p, agentapi.String(input, "id"), map[string]any{"operationId": id, "mode": input["mode"]}); e != nil {
		return nil, e
	}
	return a.agentStorageProbeReceipt(ctx, p, id)
}
func (a *App) registerAgentManagementExtra() {
	a.Agents.Bind("themes.preview", agentapi.Binding{External: true, Run: a.agentThemePreview})
	a.Agents.Bind("themes.preview.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		r, e := a.agentPreviewRow(ctx, p, agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		v, e := a.Themes.Preview(ctx, r.String("id"))
		if e != nil {
			return nil, e
		}
		out := agentPick(v, "id", "state", "createdAt", "expiresAt", "stale", "contentCount", "publishedReleaseId")
		out["reviewUrl"] = "/admin/ai?preview=" + r.String("id")
		out["packageDigest"] = r["package_digest"]
		out["configRevision"] = r["config_revision"]
		return out, nil
	}})
	a.Agents.Bind("themes.publish.plan", agentapi.Binding{Fingerprint: a.agentThemePublishFingerprint, Summary: agentChanges, Run: a.agentThemePublish})
	a.Agents.Bind("extensions.job.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return nil, e
		}
		id := agentapi.String(m, "id")
		r, e := a.DB.One(ctx, "SELECT 1 FROM agent_job_grants WHERE kind='extension' AND job_id=? AND grant_id=?", id, p.AgentGrantID)
		if e != nil {
			return nil, e
		}
		if r == nil {
			return nil, apierr.New(404, "JOB_NOT_FOUND", "此连接没有该扩展任务")
		}
		job, e := a.Extensions.JobDetail(ctx, id)
		if e != nil {
			return nil, e
		}
		if cid := job.String("contentId"); cid != "" {
			if _, e = a.Security.Authorize(ctx, p, "settings.manage", security.Resource{ContentID: cid}); e != nil {
				return nil, e
			}
		}
		return agentPick(map[string]any(job), "id", "pluginId", "kind", "state", "attempts", "createdAt", "contentId"), nil
	}})
	a.Agents.Bind("storage.probe.plan", agentapi.Binding{External: true, Fingerprint: a.agentStorageProbeFingerprint, Summary: agentChanges, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		if _, e := a.Security.Authorize(ctx, p, "storage.manage", security.Resource{StoragePolicyID: id}); e != nil {
			return nil, e
		}
		result, e := a.Storage.Probe(ctx, p, id, map[string]any{"operationId": m["operationId"], "mode": m["mode"]})
		if e != nil {
			return nil, e
		}
		safe := agentPick(result, "ok", "message", "retrySameOperation")
		safe["operationId"] = m["operationId"]
		return safe, nil
	}})
	a.Agents.Bind("storage.probe.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.agentStorageProbeReceipt(ctx, p, agentapi.String(m, "id"))
	}})
	a.Agents.Bind("storage.probe.resume", agentapi.Binding{External: true, Run: a.agentStorageProbeResume})
}

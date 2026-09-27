package httpapi

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func agentInt(m map[string]any, k string) int64 {
	switch v := m[k].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}
func agentStrings(v any) []string {
	out := []string{}
	switch values := v.(type) {
	case []any:
		for _, v := range values {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, values...)
	}
	return out
}
func agentPick(m map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}
func agentChanges(m map[string]any) (string, []agentapi.Change) {
	changes, _ := m["_agentChanges"].([]agentapi.Change)
	if changes == nil {
		raw, _ := json.Marshal(m["_agentChanges"])
		_ = json.Unmarshal(raw, &changes)
	}
	summary, _ := m["_agentSummary"].(string)
	return summary, changes
}
func agentBefore(m map[string]any, summary string, changes ...agentapi.Change) {
	m["_agentSummary"] = summary
	m["_agentChanges"] = changes
}
func agentDiff(before, after map[string]any) []agentapi.Change {
	keys := []string{}
	for k := range before {
		keys = append(keys, k)
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := []agentapi.Change{}
	for _, k := range keys {
		if agentapi.Hash(before[k]) != agentapi.Hash(after[k]) {
			out = append(out, agentapi.Change{Label: k, Before: before[k], After: after[k]})
		}
	}
	return out
}
func (a *App) agentGuard(ctx context.Context, p *security.Principal, capability string) error {
	_, err := a.Security.Authorize(ctx, p, capability, security.Resource{})
	return err
}
func (a *App) agentGrant(ctx context.Context, p *security.Principal) (*security.AgentGrant, error) {
	v, e := a.Security.AgentGrantFor(ctx, p)
	if e != nil {
		return nil, e
	}
	return v.(*security.AgentGrant), nil
}
func (a *App) agentManagementContentFilter(ctx context.Context, p *security.Principal, column string) (string, []any, error) {
	g, e := a.agentGrant(ctx, p)
	if e != nil {
		return "", nil, e
	}
	where := "1=1"
	args := []any{}
	if g.ContentScope == "own" || p.Role == "author" {
		where += " AND " + column + " IN(SELECT content_id FROM content_ownership WHERE account_id=?)"
		args = append(args, p.AccountID)
	}
	if g.ContentScope == "selected" {
		if len(g.ContentIDs) == 0 {
			where += " AND 0=1"
		} else {
			where += " AND " + column + " IN(" + strings.TrimRight(strings.Repeat("?,", len(g.ContentIDs)), ",") + ")"
			for _, id := range g.ContentIDs {
				args = append(args, id)
			}
		}
	}
	return where, args, nil
}
func (a *App) agentComment(ctx context.Context, p *security.Principal, id string) (database.Row, error) {
	r, e := a.DB.One(ctx, "SELECT id,subject_id,body,status,created_at FROM comments WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "NOT_FOUND", "评论不存在")
	}
	if _, e = a.Security.Authorize(ctx, p, "comments.manage", security.Resource{ContentID: r.String("subject_id")}); e != nil {
		return nil, e
	}
	return r, nil
}
func (a *App) agentComments(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	if e := a.agentGuard(ctx, p, "comments.manage"); e != nil {
		return nil, e
	}
	where, args, e := a.agentManagementContentFilter(ctx, p, "subject_id")
	if e != nil {
		return nil, e
	}
	if query := agentapi.String(m, "query"); query != "" {
		where += " AND body LIKE ? ESCAPE '\\'"
		args = append(args, "%"+strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(query)+"%")
	}
	count, e := a.DB.One(ctx, "SELECT count(*) total FROM comments WHERE "+where, args...)
	if e != nil {
		return nil, e
	}
	page, size := agentInt(m, "page"), agentInt(m, "pageSize")
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 20
	}
	rows, e := a.DB.Query(ctx, "SELECT id,subject_id subjectId,parent_id parentId,body,status,is_admin isAdmin,created_at createdAt FROM comments WHERE "+where+" ORDER BY created_at DESC,id LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	return map[string]any{"items": rows, "total": count.Int("total"), "page": page, "pageSize": size}, e
}

// Target changes are never inferred from the grant alone. A public hide must
// explicitly cover every currently deployed target, and cannot add a new one.
func (a *App) agentCommentTargets(ctx context.Context, p *security.Principal, m map[string]any, needsRefresh bool) (any, error) {
	requested := agentStrings(m["targets"])
	configured, e := a.providerTargets(ctx)
	if e != nil {
		return nil, e
	}
	snapshots := map[string]string{}
	for _, t := range configured {
		snapshots[t.ID] = agentapi.Hash(t)
	}
	active, e := a.DB.Query(ctx, "SELECT DISTINCT target FROM deployments WHERE state='succeeded' ORDER BY target")
	if e != nil {
		return nil, e
	}
	activeSet := map[string]bool{}
	for _, r := range active {
		activeSet[r.String("target")] = true
	}
	if needsRefresh {
		if len(requested) != len(activeSet) {
			return nil, apierr.New(409, "COMMENT_TARGETS_REQUIRED", "隐藏已公开评论需要明确覆盖当前全部发布位置，请重新准备计划")
		}
	}
	seen := map[string]bool{}
	bound := []any{}
	for _, id := range requested {
		if seen[id] || snapshots[id] == "" || !activeSet[id] {
			return nil, apierr.New(400, "TARGET_SCOPE", "目标重复、未配置或尚未发布")
		}
		seen[id] = true
		if _, e = a.Security.Authorize(ctx, p, "comments.manage", security.Resource{TargetID: id}); e != nil {
			return nil, e
		}
		bound = append(bound, map[string]any{"id": id, "bindingDigest": snapshots[id]})
	}
	return map[string]any{"active": active, "targets": bound}, nil
}
func (a *App) agentModerationFingerprint(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	rows := []database.Row{}
	changes := []agentapi.Change{}
	needsRefresh := false
	status := agentapi.String(m, "status")
	if status != "approved" && status != "pending" && status != "hidden" {
		return nil, apierr.New(400, "INVALID_STATUS", "审核状态无效")
	}
	for _, id := range agentStrings(m["ids"]) {
		r, e := a.agentComment(ctx, p, id)
		if e != nil {
			return nil, e
		}
		rows = append(rows, r)
		changes = append(changes, agentapi.Change{Label: "评论 " + id, Before: map[string]any{"body": r["body"], "status": r["status"]}, After: map[string]any{"status": status}})
		if r.String("status") == "approved" && status != "approved" {
			needsRefresh = true
		}
	}
	targets, e := a.agentCommentTargets(ctx, p, m, needsRefresh)
	if e != nil {
		return nil, e
	}
	if needsRefresh {
		changes = append(changes, agentapi.Change{Label: "更新发布位置", Before: nil, After: agentStrings(m["targets"])})
	}
	agentBefore(m, "修改所选评论的审核状态", changes...)
	return map[string]any{"comments": rows, "targets": targets}, nil
}
func (a *App) agentSettings(ctx context.Context) (map[string]any, error) {
	r, e := a.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	var raw any
	if e = json.Unmarshal([]byte(r.String("value")), &raw); e != nil {
		return nil, e
	}
	parsed, e := contracts.ParseObject("SiteSettingsSchema", raw)
	if e != nil {
		return nil, e
	}
	return agentapi.Object(contracts.Plain(parsed)), nil
}

// Public settings contain no server credentials. Filter URLs that carry userinfo
// or sensitive query keys before exposing them to an external client.
func agentPublicValue(v any) any {
	switch value := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, x := range value {
			out[k] = agentPublicValue(x)
		}
		return out
	case []any:
		out := []any{}
		for _, x := range value {
			out = append(out, agentPublicValue(x))
		}
		return out
	case string:
		u, e := url.Parse(value)
		if e == nil && (u.Scheme == "http" || u.Scheme == "https") {
			if u.User != nil {
				return "[受保护的地址]"
			}
			for k := range u.Query() {
				lower := strings.ToLower(k)
				if strings.Contains(lower, "token") || strings.Contains(lower, "signature") || strings.Contains(lower, "credential") || strings.Contains(lower, "secret") || strings.Contains(lower, "authorization") {
					return "[受保护的地址]"
				}
			}
		}
		return value
	default:
		return v
	}
}
func (a *App) registerAgentManagement() {
	a.registerAgentManagementExtra()
	bind := func(name, capability string, run agentapi.Command) {
		a.Agents.Bind(name, agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
			if e := a.agentGuard(ctx, p, capability); e != nil {
				return nil, e
			}
			return run(ctx, p, m)
		}})
	}
	bind("comments.list", "comments.manage", a.agentComments)
	a.Agents.Bind("comments.moderate.plan", agentapi.Binding{Fingerprint: a.agentModerationFingerprint, Summary: agentChanges, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if _, e := a.agentModerationFingerprint(ctx, p, m); e != nil {
			return nil, e
		}
		out := []any{}
		for _, id := range agentStrings(m["ids"]) {
			r, e := a.Interactions.Moderate(ctx, p, id, agentapi.String(m, "status"), agentStrings(m["targets"]))
			if e != nil {
				return nil, e
			}
			out = append(out, map[string]any{"id": id, "updated": r["updated"]})
		}
		return map[string]any{"items": out}, nil
	}})
	a.Agents.Bind("comments.reply.plan", agentapi.Binding{Summary: agentChanges, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		r, e := a.agentComment(ctx, p, agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		agentBefore(m, "公开回复所选评论；已订阅回复通知的作者可能收到通知", agentapi.Change{Label: "原评论", Before: r["body"], After: r["body"]}, agentapi.Change{Label: "公开回复", Before: nil, After: m["body"]})
		return r, nil
	}, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if _, e := a.agentComment(ctx, p, agentapi.String(m, "id")); e != nil {
			return nil, e
		}
		return a.Interactions.Reply(ctx, p, agentapi.String(m, "id"), map[string]any{"operationId": m["operationId"], "body": m["body"]})
	}})
	bind("themes.list", "settings.manage", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		rows, e := a.DB.Query(ctx, "SELECT package_digest packageDigest,theme_id themeId,version,enabled,installed_at installedAt FROM themes ORDER BY theme_id,version")
		if e != nil {
			return nil, e
		}
		out := []any{}
		for _, r := range rows {
			cfg, e := a.DB.One(ctx, "SELECT revision,options FROM theme_configs WHERE package_digest=? ORDER BY revision DESC LIMIT 1", r.String("packageDigest"))
			if e != nil {
				return nil, e
			}
			var options any
			_ = json.Unmarshal([]byte(cfg.String("options")), &options)
			r["configRevision"] = cfg.Int("revision")
			r["options"] = agentPublicValue(options)
			out = append(out, r)
		}
		state, e := a.DB.One(ctx, "SELECT selected_digest selectedDigest,selection_revision selectionRevision FROM theme_state WHERE id=1")
		return map[string]any{"items": out, "selection": state}, e
	})
	a.Agents.Bind("themes.configure.plan", agentapi.Binding{Summary: agentChanges, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return nil, e
		}
		r, e := a.DB.One(ctx, "SELECT revision,options FROM theme_configs WHERE package_digest=? ORDER BY revision DESC LIMIT 1", agentapi.String(m, "digest"))
		if e != nil {
			return nil, e
		}
		if r == nil {
			return nil, apierr.New(404, "NOT_FOUND", "主题不存在")
		}
		if r.Int("revision") != agentInt(m, "baseRevision") {
			return nil, apierr.New(409, "THEME_CONFIG_CONFLICT", "主题配置已改变")
		}
		var before map[string]any
		_ = json.Unmarshal([]byte(r.String("options")), &before)
		changes := agentDiff(agentapi.Object(agentPublicValue(before)), agentapi.Object(agentPublicValue(m["options"])))
		agentBefore(m, "保存主题配置；公开外观仍需预览并发布", changes...)
		return r, nil
	}, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return nil, e
		}
		_, e := a.Themes.SaveConfig(ctx, agentapi.String(m, "digest"), agentInt(m, "baseRevision"), m["options"])
		return map[string]any{"packageDigest": m["digest"], "configRevision": agentInt(m, "baseRevision") + 1, "saved": e == nil}, e
	}})
	bind("settings.get", "settings.manage", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		v, e := a.agentSettings(ctx)
		return map[string]any{"digest": agentapi.Hash(v), "settings": agentPublicValue(v)}, e
	})
	a.Agents.Bind("settings.update.plan", agentapi.Binding{Summary: agentChanges, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return nil, e
		}
		v, e := a.agentSettings(ctx)
		if e != nil {
			return nil, e
		}
		if agentapi.Hash(v) != agentapi.String(m, "baseDigest") {
			return nil, apierr.New(409, "SETTINGS_CHANGED", "站点设置已改变，请重新读取")
		}
		agentBefore(m, "修改站点设置", agentDiff(agentapi.Object(agentPublicValue(v)), agentapi.Object(agentPublicValue(m["settings"])))...)
		return v, nil
	}, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return nil, e
		}
		if e := a.Security.RequireStepUp(ctx, p); e != nil {
			return nil, e
		}
		parsed, e := contracts.ParseObject("SiteSettingsSchema", m["settings"])
		if e != nil {
			return nil, e
		}
		data, e := encoded(parsed)
		if e != nil {
			return nil, e
		}
		if _, e = a.DB.Exec(ctx, "UPDATE settings SET value=? WHERE id=1", string(data)); e != nil {
			return nil, e
		}
		a.invalidateAllowedOrigins()
		auditID, e := database.NewID()
		if e != nil {
			return nil, e
		}
		_, e = a.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,NULL,?)", auditID, "settings.save", database.Now())
		return map[string]any{"saved": e == nil, "digest": agentapi.Hash(contracts.Plain(parsed))}, e
	}})
	bind("storage.list", "storage.manage", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		g, e := a.agentGrant(ctx, p)
		if e != nil {
			return nil, e
		}
		rows, e := a.DB.Query(ctx, "SELECT id,name,driver,revision,enabled,CASE WHEN id=(SELECT default_policy_id FROM storage_policy_state WHERE id=1) THEN 1 ELSE 0 END isDefault FROM storage_policies ORDER BY id")
		if e != nil {
			return nil, e
		}
		out := []database.Row{}
		for _, r := range rows {
			for _, id := range g.StoragePolicyIDs {
				if r.String("id") == id {
					out = append(out, r)
					break
				}
			}
		}
		return out, nil
	})
	bind("extensions.list", "settings.manage", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		plugins, e := a.Extensions.ListPlugins(ctx)
		if e != nil {
			return nil, e
		}
		out := []any{}
		for _, x := range plugins {
			out = append(out, agentPlugin(x))
		}
		feeds, e := a.DB.Query(ctx, "SELECT id,title,enabled,revision,last_fetched_at lastFetchedAt,next_fetch_at nextFetchAt FROM feed_sources ORDER BY id LIMIT 100")
		return map[string]any{"items": out, "feeds": feeds}, e
	})
	a.Agents.Bind("extensions.configure.plan", agentapi.Binding{Summary: agentChanges, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return nil, e
		}
		plugin, e := a.Extensions.Plugin(ctx, agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		update := agentEffectivePluginUpdate(m["update"], plugin.Settings)
		if plugin.Revision != agentInt(update, "baseRevision") {
			return nil, apierr.New(409, "REVISION_CONFLICT", "扩展配置已改变")
		}
		before := map[string]any{"enabled": plugin.Enabled, "settings": agentPluginSettings(plugin.Settings)}
		after := map[string]any{"enabled": update["enabled"], "settings": agentPluginSettings(agentapi.Object(update["settings"]))}
		changes := agentDiff(before, after)
		nextSettings := agentapi.Object(update["settings"])
		for _, field := range []string{"endpoint", "from"} {
			if plugin.Settings[field] != nextSettings[field] {
				previous := any("未配置")
				if agentapi.String(plugin.Settings, field) != "" {
					previous = "已配置"
				}
				changes = append(changes, agentapi.Change{Label: map[string]string{"endpoint": "服务地址", "from": "发件邮箱"}[field], Before: previous, After: agentPublicValue(nextSettings[field])})
			}
		}
		agentBefore(m, "修改“"+plugin.Name+"”的配置", changes...)
		return plugin, nil
	}, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "settings.manage"); e != nil {
			return nil, e
		}
		before, e := a.Extensions.Plugin(ctx, agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		plugin, e := a.Extensions.UpdatePlugin(ctx, agentapi.String(m, "id"), agentEffectivePluginUpdate(m["update"], before.Settings))
		if e != nil {
			return nil, e
		}
		return agentPlugin(*plugin), nil
	}})
	bind("extensions.refresh", "settings.manage", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Extensions.QueueFeed(ctx, agentapi.String(m, "id"), extensions.Identity{Actor: p})
	})
	bind("analytics.query", "analytics.read", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Analytics.AgentQuery(ctx, p, int(agentInt(m, "days")), agentapi.String(m, "contentId"))
	})
	bind("backups.list", "backup.manage", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.DB.Query(ctx, "SELECT id,state,created_at createdAt,finished_at finishedAt,size,remote_required remoteRequired,remote_verified remoteVerified,attempts FROM ops_backups ORDER BY created_at DESC LIMIT 100")
	})
	a.Agents.Bind("backups.create", agentapi.Binding{Summary: agentChanges, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "backup.manage"); e != nil {
			return nil, e
		}
		r, e := a.DB.One(ctx, "SELECT revision,value FROM ops_settings WHERE id=1")
		agentBefore(m, "创建站点一致性备份", agentapi.Change{Label: "备份", Before: nil, After: "按当前备份策略创建完整备份；远端核对通过前保留本地副本"})
		return r, e
	}, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.Security.RequireStepUp(ctx, p); e != nil {
			return nil, e
		}
		return a.Operations.EnqueueBackup(ctx, p, agentapi.String(m, "operationId"))
	}})
	bind("alerts.list", "diagnostics.read", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.DB.Query(ctx, "SELECT id,kind,severity,state,occurrences,first_seen_at firstSeenAt,last_seen_at lastSeenAt,acknowledged_at acknowledgedAt FROM ops_alerts ORDER BY last_seen_at DESC LIMIT 100")
	})
	bind("alerts.acknowledge", "diagnostics.read", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		r, e := a.DB.One(ctx, "SELECT state FROM ops_alerts WHERE id=?", agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		if r == nil {
			return nil, apierr.New(404, "NOT_FOUND", "告警不存在")
		}
		if r.String("state") != "open" && r.String("state") != "acknowledged" {
			return nil, apierr.New(409, "ALERT_CHANGED", "告警已解决，请刷新")
		}
		e = a.Operations.AcknowledgeAlert(ctx, agentapi.String(m, "id"))
		return map[string]any{"id": m["id"], "state": "acknowledged"}, e
	})
	bind("team.list", "team.manage", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.DB.Query(ctx, "SELECT account_id id,role,status,permissions_version permissionsVersion FROM account_profiles ORDER BY created_at LIMIT 100")
	})
	a.Agents.Bind("team.role.plan", agentapi.Binding{Summary: agentChanges, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if e := a.agentGuard(ctx, p, "team.manage"); e != nil {
			return nil, e
		}
		r, e := a.DB.One(ctx, "SELECT account_id id,role,status,permissions_version permissionsVersion FROM account_profiles WHERE account_id=?", agentapi.String(m, "id"))
		if e != nil {
			return nil, e
		}
		if r == nil {
			return nil, apierr.New(404, "NOT_FOUND", "账号不存在")
		}
		role := agentapi.String(m, "role")
		if r.String("role") == "owner" {
			return nil, apierr.New(403, "OWNER_TRANSFER_REQUIRED", "所有者变更需要本人转让流程")
		}
		if p.Role != "owner" && (r.String("role") == "admin" || role == "admin") {
			return nil, apierr.New(403, "FORBIDDEN", "管理员只能管理作者和编辑")
		}
		if r.Int("permissionsVersion") != agentInt(m, "basePermissionsVersion") {
			return nil, apierr.New(409, "ACCOUNT_CHANGED", "账号权限已改变")
		}
		agentBefore(m, "调整成员角色并使其旧会话和授权失效", agentapi.Change{Label: "成员 " + agentapi.String(m, "id"), Before: r["role"], After: role})
		return r, nil
	}, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Security.AgentChangeRole(ctx, p, agentapi.String(m, "id"), agentapi.String(m, "role"), agentInt(m, "basePermissionsVersion"))
	}})
	bind("sessions.list", "security.self", func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.DB.Query(ctx, "SELECT x.auth_method authMethod,x.auth_time authenticatedAt,x.step_up_time verifiedAt,s.expires_at expiresAt FROM sessions s JOIN session_security x ON x.token_hash=s.token_hash WHERE x.account_id=? AND s.expires_at>? ORDER BY x.auth_time DESC LIMIT 100", p.AccountID, database.Now())
	})
}
func agentPluginSettings(m map[string]any) map[string]any {
	out := agentPick(m, "title", "pageSize", "intervalMinutes", "model", "tracks")
	out = agentapi.Object(agentPublicValue(out))
	out["endpointConfigured"] = agentapi.String(m, "endpoint") != ""
	out["senderConfigured"] = agentapi.String(m, "from") != ""
	return out
}
func agentPlugin(p extensions.Plugin) map[string]any {
	return map[string]any{"id": p.ID, "name": p.Name, "version": p.Version, "enabled": p.Enabled, "revision": p.Revision, "configured": p.Configured, "settings": agentPluginSettings(p.Settings)}
}

// Redacted read-side fields omitted by an AI must not clear existing sender or
// endpoint configuration. A nonempty explicit replacement remains reviewable.
func agentEffectivePluginUpdate(raw any, before map[string]any) map[string]any {
	update := agentapi.Object(raw)
	settings := agentapi.Object(update["settings"])
	for _, field := range []string{"endpoint", "from"} {
		if agentapi.String(settings, field) == "" {
			settings[field] = before[field]
		}
	}
	update["settings"] = settings
	return update
}

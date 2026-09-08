package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
)

type UpdateOptions struct {
	Caller                                                                                                   updateprotocol.Caller
	ReadConfigRevision                                                                                       func() (string, error)
	InstanceID, Epoch, Generation, Version, Platform, GateFile, SecretFile, ResourceRevision, ConfigRevision string
}

func (a *App) updateActor(p *security.Principal) updateprotocol.Actor {
	return updateprotocol.Actor{ID: p.AccountID, SecurityVersion: p.SecurityVersion, PermissionsVersion: p.PermissionsVersion, Operation: p.AgentOperation, GrantID: p.AgentGrantID, AgentPlanID: p.AgentApprovalID}
}
func (a *App) callUpdate(ctx context.Context, action string, p *security.Principal, payload any) (any, error) {
	if a.options.Updates.Caller == nil {
		if action == "status" {
			return map[string]any{"managed": false, "enabled": false, "current": map[string]string{"version": a.options.Updates.Version, "generation": "unmanaged", "platform": a.options.Updates.Platform}, "releases": []any{}, "blockers": []string{"请在服务器启用受管更新"}}, nil
		}
		return nil, apierr.New(409, "UPDATE_NOT_MANAGED", "请先在服务器启用受管更新")
	}
	if action == "theme-plan" {
		if m, ok := payload.(map[string]any); ok {
			if e := a.validateThemeUpdateSource(ctx, m); e != nil {
				return nil, e
			}
		}
	}
	actor, e := a.updateDelegation(ctx, p)
	if e != nil {
		return nil, e
	}
	if m, ok := payload.(map[string]any); ok {
		actor.AgentOperationID, _ = m["operationId"].(string)
	}
	raw, e := a.options.Updates.Caller.Call(ctx, action, actor, payload)
	if e != nil {
		var ue *updateprotocol.Error
		if errors.As(e, &ue) {
			return nil, apierr.New(409, ue.Code, ue.Message)
		}
		return nil, apierr.New(503, "UPDATER_UNAVAILABLE", "更新服务暂时不可用，请稍后查看原操作进度")
	}
	var v any
	if e = json.Unmarshal(raw, &v); e != nil {
		return nil, e
	}
	if action == "theme-plan" {
		if plan, ok := v.(map[string]any); ok {
			input, _ := payload.(map[string]any)
			_, e = a.DB.Exec(ctx, "INSERT OR IGNORE INTO theme_update_plans VALUES(?,?,?,?,?,?,?,?)", plan["planId"], plan["digest"], p.AccountID, input["releaseId"], plan["sourceProfileRevision"], input["sourcePackageDigest"], input["sourceConfigRevision"], input["themeId"])
			if e != nil {
				return nil, e
			}
		}
	}
	return v, nil
}
func (a *App) updateGuard(ctx context.Context, p *security.Principal, step bool) error {
	fresh, e := a.Security.Recheck(ctx, p)
	if e != nil {
		return e
	}
	if fresh.Role != "owner" || fresh.AgentGrantID != "" {
		return apierr.New(403, "OWNER_REQUIRED", "请由站点所有者操作")
	}
	if step {
		return a.Security.RequireStepUp(ctx, fresh)
	}
	return nil
}
func (a *App) registerUpdates() {
	for _, spec := range []struct {
		pattern, action, schema string
		status                  int
		step, theme             bool
	}{
		{"GET /api/admin/updates/status", "status", "", 200, false, false},
		{"POST /api/admin/updates/check", "check", "UpdateCheckInputSchema", 202, false, false},
		{"PUT /api/admin/updates/policy", "policy", "UpdatePolicyInputSchema", 200, false, false},
		{"POST /api/admin/updates/plans", "plan", "UpdatePlanInputSchema", 201, false, false},
		{"POST /api/admin/updates/downloads", "download", "UpdateExecuteInputSchema", 202, false, false},
		{"POST /api/admin/updates/apply", "apply", "UpdateExecuteInputSchema", 202, true, false},
		{"GET /api/admin/updates/operations/{id}", "operation", "", 200, false, false},
		{"POST /api/admin/updates/operations/{id}/cancel", "cancel", "UpdateCancelInputSchema", 200, false, false},
		{"POST /api/admin/updates/recovery-plans", "recovery-plan", "UpdateRecoveryPlanInputSchema", 201, false, false},
		{"POST /api/admin/updates/recover", "recover", "UpdateRecoverInputSchema", 202, true, false},
		{"GET /api/admin/updates/sources", "source-list", "", 200, false, false},
		{"POST /api/admin/updates/sources/probe", "source-probe", "UpdateSourceProbeInputSchema", 200, false, false},
		{"POST /api/admin/updates/sources/plans", "source-plan", "UpdateSourcePlanInputSchema", 201, false, false},
		{"POST /api/admin/updates/sources/apply", "source-apply", "UpdateExecuteInputSchema", 200, true, false},
		{"POST /api/admin/updates/progress-grants", "progress-grant", "UpdateExecuteInputSchema", 201, true, false},
		{"GET /api/admin/theme-updates", "theme-list", "", 200, false, true},
		{"POST /api/admin/theme-updates/plans", "theme-plan", "ThemeUpdatePlanInputSchema", 201, false, true},
	} {
		a.route(spec.pattern, true, func(r *http.Request) (response, error) {
			p := security.FromContext(r.Context())
			var e error
			if spec.theme {
				e = a.themeGuard(r.Context(), p)
			} else {
				e = a.updateGuard(r.Context(), p, spec.step)
			}
			if e != nil {
				return response{}, e
			}
			payload := map[string]any{}
			if spec.schema != "" {
				raw, e := body(r)
				if e != nil {
					return response{}, e
				}
				parsed, e := contracts.ParseObject(spec.schema, raw)
				if e != nil {
					return response{}, e
				}
				b, _ := json.Marshal(contracts.Plain(parsed))
				_ = json.Unmarshal(b, &payload)
			}
			if id := r.PathValue("id"); id != "" {
				payload["hostOperationId"] = id
				if spec.action == "operation" {
					payload["operationId"] = id
				}
			}
			if spec.action == "progress-grant" {
				payload["origin"] = requestOrigin(r)
			}
			v, e := a.callUpdate(r.Context(), spec.action, p, payload)
			return response{Data: v, Status: spec.status}, e
		})
	}
	a.route("GET /api/admin/theme-updates/operations/{id}", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		if e := a.themeGuard(r.Context(), p); e != nil {
			return response{}, e
		}
		row, e := a.DB.One(r.Context(), "SELECT * FROM theme_update_operations WHERE operation_id=? AND actor_id=?", r.PathValue("id"), p.AccountID)
		if e != nil {
			return response{}, e
		}
		if row == nil {
			return response{}, apierr.New(404, "NOT_FOUND", "主题更新记录不存在")
		}
		if row.String("result_json") != "" {
			var v any
			_ = json.Unmarshal([]byte(row.String("result_json")), &v)
			return response{Data: v}, nil
		}
		return response{Data: map[string]any{"operationId": row.String("operation_id"), "kind": "theme", "phase": row.String("state"), "sequence": 0, "createdAt": row.String("created_at"), "updatedAt": row.String("updated_at"), "checks": []any{}, "recoveryActions": []string{}}}, nil
	})
	a.route("POST /api/admin/theme-updates/install", true, a.installThemeUpdate)
}

func (a *App) updateDelegation(ctx context.Context, p *security.Principal) (updateprotocol.Actor, error) {
	actor := a.updateActor(p)
	if p.AgentGrantID != "" {
		g, e := a.agentGrant(ctx, p)
		if e != nil {
			return actor, e
		}
		if g.UpdateScope == nil {
			return actor, apierr.New(403, "AGENT_UPDATE_SCOPE_REQUIRED", "此授权没有更新范围")
		}
		b, _ := json.Marshal(g.UpdateScope)
		_ = json.Unmarshal(b, &actor.UpdateScope)
	}
	return actor, nil
}

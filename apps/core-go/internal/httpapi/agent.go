package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mcpadapter"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (a *App) agentContext(ctx context.Context, p *security.Principal) (any, error) {
	row, e := a.DB.One(ctx, "SELECT instance_id FROM ops_settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	grant, e := a.Security.AgentGrantFor(ctx, p)
	if e != nil {
		return nil, e
	}
	return map[string]any{"instanceId": row.String("instance_id"), "apiVersion": "1", "capabilityRevision": "1", "runbookVersion": "1", "account": map[string]any{"id": p.AccountID, "username": p.Username, "role": p.Role}, "grant": grant}, nil
}
func (a *App) agentAuthenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, e := a.Security.AuthenticateAgent(r)
		if e != nil {
			if len(a.options.Security.AgentOAuthClients) > 0 {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+a.options.Security.AgentIssuer+`/.well-known/oauth-protected-resource"`)
			} else {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			writeError(w, e)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		// Both transports share durable limits. Rotating credentials or opening
		// another MCP session must not reset the account's request budget.
		for _, budget := range []struct {
			key   string
			limit int64
		}{
			{"agent:requests:account:" + p.AccountID, 2400},
			{"agent:requests:grant:" + p.AgentGrantID, 1200},
		} {
			if e := a.Security.RateLimit(r.Context(), budget.key, budget.limit, 60); e != nil {
				var public interface{ HTTPStatus() int }
				if errors.As(e, &public) && public.HTTPStatus() == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "60")
				}
				writeError(w, e)
				return
			}
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			found := false
			for _, allowed := range a.options.AllowedOrigins {
				if origin == allowed {
					found = true
				}
			}
			if !found {
				writeError(w, apierr.New(403, "ORIGIN_FORBIDDEN", "请求来源不受信任"))
				return
			}
		}
		row, e := a.DB.One(r.Context(), "SELECT instance_id FROM ops_settings WHERE id=1")
		if e != nil {
			writeError(w, e)
			return
		}
		if want := r.Header.Get("X-SEdge-Instance-ID"); want != "" && want != row.String("instance_id") {
			writeError(w, apierr.New(409, "INSTANCE_MISMATCH", "连接的站点实例不匹配"))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r.WithContext(security.WithPrincipal(r.Context(), p)))
	})
}
func (a *App) registerAgents() {
	a.Agents = agentapi.New(a.DB, a.Security)
	a.Agents.Bind("context.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, _ map[string]any) (any, error) {
		return a.agentContext(ctx, p)
	}})
	a.Agents.Bind("capabilities.list", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, _ map[string]any) (any, error) {
		ops, e := a.Agents.Catalog(ctx, p)
		return map[string]any{"operations": ops}, e
	}})
	a.Agents.Bind("operations.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Agents.Receipt(ctx, p, agentapi.String(m, "id"))
	}})
	a.Agents.Bind("plans.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Agents.Plan(ctx, p, agentapi.String(m, "id"))
	}})
	a.Agents.Bind("plans.execute", agentapi.Binding{Run: a.Agents.ExecutePlan, External: true})
	a.registerAgentContent()
	a.registerAgentAssets()
	a.registerAgentManagement()
	a.registerAgentPublishing()
	a.registerAgentDiagnostics()
	a.registerAgentUpdates()
	mux := http.NewServeMux()
	route := func(pattern string, h func(*http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			data, e := h(r)
			if e != nil {
				writeError(w, e)
				return
			}
			writeJSON(w, 200, map[string]any{"data": data})
		})
	}
	route("GET /api/agent/v1/context", func(r *http.Request) (any, error) {
		return a.agentContext(r.Context(), security.FromContext(r.Context()))
	})
	route("GET /api/agent/v1/capabilities", func(r *http.Request) (any, error) {
		ops, e := a.Agents.Catalog(r.Context(), security.FromContext(r.Context()))
		return map[string]any{"operations": ops}, e
	})
	route("POST /api/agent/v1/operations/{name}", func(r *http.Request) (any, error) {
		raw, e := io.ReadAll(http.MaxBytesReader(nil, r.Body, 3<<20))
		if e != nil {
			return nil, apierr.New(413, "REQUEST_TOO_LARGE", "请求内容过大")
		}
		return a.Agents.Invoke(r.Context(), security.FromContext(r.Context()), r.PathValue("name"), raw)
	})
	route("GET /api/agent/v1/operations/{id}", func(r *http.Request) (any, error) {
		return a.Agents.Receipt(r.Context(), security.FromContext(r.Context()), r.PathValue("id"))
	})
	route("POST /api/agent/v1/update-progress-grants", func(r *http.Request) (any, error) {
		raw, e := body(r)
		if e != nil {
			return nil, e
		}
		v, e := contracts.ParseObject("UpdateProgressGrantInputSchema", raw)
		if e != nil {
			return nil, e
		}
		b, _ := json.Marshal(contracts.Plain(v))
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return a.updateAgentProgressGrant(r.Context(), security.FromContext(r.Context()), m)
	})
	a.agentUploadRoutes(mux, route)
	a.mux.Handle("/api/agent/v1/", a.agentAuthenticate(mux))
	a.mux.Handle("/mcp", a.agentAuthenticate(mcpadapter.NewHTTP(a.Agents)))
	a.route("GET /api/admin/agent-catalog", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		ops, e := a.Agents.Catalog(r.Context(), p)
		if e != nil {
			return response{}, e
		}
		row, e := a.DB.One(r.Context(), "SELECT instance_id FROM ops_settings WHERE id=1")
		if e != nil {
			return response{}, e
		}
		policies, e := a.DB.Query(r.Context(), "SELECT id,name FROM storage_policies WHERE enabled=1 ORDER BY name")
		if e != nil {
			return response{}, e
		}
		targets := []map[string]string{}
		for _, id := range a.options.Targets {
			targets = append(targets, map[string]string{"id": id, "name": id})
		}
		return response{Data: map[string]any{"operations": ops, "instanceId": row.String("instance_id"), "availableTargets": targets, "availableStoragePolicies": policies}}, nil
	})
	a.route("GET /api/admin/agent-plans", true, func(r *http.Request) (response, error) {
		v, e := a.Agents.OwnPlans(r.Context(), security.FromContext(r.Context()))
		return response{Data: v}, e
	})
	a.route("GET /api/admin/agent-operations", true, func(r *http.Request) (response, error) {
		v, e := a.Agents.OwnOperations(r.Context(), security.FromContext(r.Context()))
		return response{Data: v}, e
	})
	for _, decision := range []string{"approve", "reject"} {
		a.route("POST /api/admin/agent-plans/{id}/"+decision, true, func(r *http.Request) (response, error) {
			raw, e := body(r)
			if e != nil {
				return response{}, e
			}
			m := agentapi.Object(raw)
			if len(m) != 1 || len(agentapi.String(m, "digest")) != 64 {
				return response{}, apierr.New(400, "INVALID_DIGEST", "请提供计划摘要")
			}
			v, e := a.Agents.Decide(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), agentapi.String(m, "digest"), strings.HasSuffix(r.URL.Path, "/approve"))
			return response{Data: v}, e
		})
	}
}
func agentJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

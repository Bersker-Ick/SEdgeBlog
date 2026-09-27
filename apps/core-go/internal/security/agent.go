package security

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"net/http"
	"strings"
	"time"
)

type AgentOperationPermission struct {
	Name, Capability    string
	ReadOnly            bool
	AllowedCapabilities []string
}
type UpdateScope struct {
	SourceIDs            []string `json:"sourceIds"`
	ReleaseKinds         []string `json:"releaseKinds"`
	Channels             []string `json:"channels"`
	MaxDownloadBytes     int64    `json:"maxDownloadBytes"`
	MaxProbeBytes        int64    `json:"maxProbeBytes"`
	AllowedRepairActions []string `json:"allowedRepairActions"`
}

type AgentGrant struct {
	UpdateScope      *UpdateScope `json:"updateScope,omitempty"`
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Operations       []string     `json:"operations"`
	ContentScope     string       `json:"contentScope"`
	ContentIDs       []string     `json:"contentIds"`
	TargetIDs        []string     `json:"targetIds"`
	StoragePolicyIDs []string     `json:"storagePolicyIds"`
	MaxUploadBytes   int64        `json:"maxUploadBytes"`
	MaxBatchItems    int64        `json:"maxBatchItems"`
	ExpiresAt        string       `json:"expiresAt"`
	CreatedAt        string       `json:"createdAt"`
	RevokedAt        *string      `json:"revokedAt"`
}

func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// SetAgentOperations is called once during host initialization before serving requests.
func (s *Service) SetAgentOperations(ops []AgentOperationPermission) {
	s.agentOperations = map[string]AgentOperationPermission{}
	for _, op := range ops {
		s.agentOperations[op.Name] = op
	}
}
func (s *Service) SetAgentApprovalCheck(fn func(context.Context, *Principal) error) {
	s.agentApprovalCheck = fn
}
func (s *Service) agentInstance(ctx context.Context) (string, error) {
	row, err := s.db.One(ctx, "SELECT instance_id FROM ops_settings WHERE id=1")
	return row.String("instance_id"), err
}
func (s *Service) agentGrant(ctx context.Context, p *Principal) (*AgentGrant, error) {
	row, err := s.db.One(ctx, "SELECT * FROM agent_grants WHERE id=?", p.AgentGrantID)
	if err != nil {
		return nil, err
	}
	instance, err := s.agentInstance(ctx)
	if err != nil {
		return nil, err
	}
	if row == nil || row.String("account_id") != p.AccountID || row.String("instance_id") != instance || row.String("revoked_at") != "" || row.String("expires_at") <= s.now() || row.Int("security_version") != p.SecurityVersion || row.Int("permissions_version") != p.PermissionsVersion {
		return nil, failure(401, "AGENT_GRANT_INVALID", "AI 授权已过期或撤销，请重新授权")
	}
	var g AgentGrant
	if err = json.Unmarshal([]byte(row.String("grant_json")), &g); err != nil {
		return nil, err
	}
	return &g, nil
}
func (s *Service) AgentGrantFor(ctx context.Context, p *Principal) (any, error) {
	if _, err := s.Recheck(ctx, p); err != nil {
		return nil, err
	}
	return s.agentGrant(ctx, p)
}
func (s *Service) AuthenticateAgent(r *http.Request) (*Principal, error) {
	h := strings.Fields(r.Header.Get("Authorization"))
	if len(h) != 2 || !strings.EqualFold(h[0], "Bearer") || len(h[1]) > 4096 {
		return nil, failure(401, "AGENT_AUTH_REQUIRED", "请提供 AI 访问凭据")
	}
	row, err := s.db.One(r.Context(), "SELECT g.id,a.username FROM agent_grants g JOIN account_ids a ON a.id=g.account_id WHERE g.token_hash=?", cryptox.SHA256(h[1]))
	if err != nil {
		return nil, err
	}
	if row == nil {
		return s.authenticateAgentOAuth(r.Context(), h[1])
	}
	p, err := s.ResolveActor(r.Context(), row.String("username"))
	if err != nil {
		return nil, err
	}
	p.AgentGrantID = row.String("id")
	p.AuthMethod = "agent"
	return s.Recheck(r.Context(), p)
}
func containsAgent(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}
func (s *Service) AuthorizeAgentOperation(ctx context.Context, p *Principal, name string) error {
	if p == nil || p.AgentGrantID == "" {
		return failure(401, "AGENT_AUTH_REQUIRED", "请提供 AI 访问凭据")
	}
	fresh, err := s.Recheck(ctx, p)
	if err != nil {
		return err
	}
	g, err := s.agentGrant(ctx, fresh)
	if err != nil {
		return err
	}
	if (strings.HasPrefix(name, "updates.") || strings.HasPrefix(name, "theme-updates.")) && g.UpdateScope == nil {
		return failure(403, "AGENT_UPDATE_SCOPE_REQUIRED", "请由站长明确授权更新范围")
	}
	op, ok := s.agentOperations[name]
	if !ok || !containsAgent(g.Operations, name) || (p.AgentOAuthScopes != nil && !containsAgent(p.AgentOAuthScopes, name)) || !capabilities[fresh.Role][op.Capability] {
		return failure(403, "AGENT_OPERATION_FORBIDDEN", "此操作不在 AI 授权范围内")
	}
	return nil
}
func (s *Service) agentCan(ctx context.Context, p *Principal, action string, r Resource) (bool, error) {
	if err := s.AuthorizeAgentOperation(ctx, p, p.AgentOperation); err != nil {
		return false, err
	}
	g, err := s.agentGrant(ctx, p)
	if err != nil {
		return false, err
	}
	// An operation may invoke read helpers for its own domain, but cannot cross capabilities.
	op := s.agentOperations[p.AgentOperation]
	if action != op.Capability && !containsAgent(op.AllowedCapabilities, action) && !(strings.TrimSuffix(op.Capability, ".write")+".read" == action) {
		return false, nil
	}
	if r.ContentID != "" {
		if g.ContentScope == "selected" && !containsAgent(g.ContentIDs, r.ContentID) {
			return false, nil
		}
		if g.ContentScope == "own" {
			row, e := s.db.One(ctx, "SELECT 1 FROM content_ownership WHERE content_id=? AND account_id=?", r.ContentID, p.AccountID)
			if e != nil || row == nil {
				return false, e
			}
		}
	}
	if r.TargetID != "" && !containsAgent(g.TargetIDs, r.TargetID) {
		return false, nil
	}
	if r.StoragePolicyID != "" && !containsAgent(g.StoragePolicyIDs, r.StoragePolicyID) {
		return false, nil
	}
	if r.UploadBytes > g.MaxUploadBytes || r.BatchItems > g.MaxBatchItems {
		return false, nil
	}
	return true, nil
}
func (s *Service) registerAgentGrants(mux *http.ServeMux) {
	s.route(mux, "GET /api/admin/agent-grants", true, func(c *call) (any, error) {
		p, e := c.current()
		if e != nil {
			return nil, e
		}
		rows, e := s.db.Query(c.ctx, "SELECT grant_json,revoked_at FROM agent_grants WHERE account_id=? ORDER BY created_at DESC", p.AccountID)
		if e != nil {
			return nil, e
		}
		out := []AgentGrant{}
		for _, r := range rows {
			var g AgentGrant
			if e = json.Unmarshal([]byte(r.String("grant_json")), &g); e != nil {
				return nil, e
			}
			if v := r.String("revoked_at"); v != "" {
				g.RevokedAt = &v
			}
			out = append(out, g)
		}
		return out, nil
	})
	s.route(mux, "POST /api/admin/agent-grants", true, s.createAgentGrant)
	s.route(mux, "DELETE /api/admin/agent-grants/{id}", true, func(c *call) (any, error) {
		p, e := c.current()
		if e != nil {
			return nil, e
		}
		return c.transaction(func(c *call) (any, error) {
			if e := s.RequireStepUp(c.ctx, p); e != nil {
				return nil, e
			}
			result, e := s.db.Exec(c.ctx, "UPDATE agent_grants SET revoked_at=COALESCE(revoked_at,?) WHERE id=? AND account_id=?", s.now(), c.r.PathValue("id"), p.AccountID)
			if e != nil {
				return nil, e
			}
			n, e := result.RowsAffected()
			if e != nil {
				return nil, e
			}
			if n == 0 {
				return nil, failure(404, "NOT_FOUND", "授权不存在")
			}
			return map[string]any{"revoked": true}, s.audit(c.ctx, "agent.grant.revoke", c.r.PathValue("id"))
		})
	})
}
func (s *Service) createAgentGrant(c *call) (any, error) {
	b, e := c.body("name", "operations", "contentScope", "contentIds", "targetIds", "storagePolicyIds", "maxUploadBytes", "maxBatchItems", "expiresAt", "updateScope")
	if e != nil {
		return nil, e
	}
	if scope, ok := b["updateScope"]; ok {
		if _, e := contracts.ParseObject("AgentUpdateScopeSchema", scope); e != nil {
			return nil, validation("updateScope", "Invalid update scope")
		}
	}
	encoded, e := json.Marshal(b)
	if e != nil {
		return nil, e
	}
	var g AgentGrant
	if e = json.Unmarshal(encoded, &g); e != nil {
		return nil, validation("", "Invalid grant")
	}
	p, e := c.current()
	if e != nil {
		return nil, e
	}
	g.Name = strings.TrimSpace(g.Name)
	if len(g.Name) < 1 || len(g.Name) > 120 || len(g.Operations) < 1 || len(g.Operations) > 200 {
		return nil, validation("name", "Invalid grant")
	}
	if g.ContentScope != "own" && g.ContentScope != "all" && g.ContentScope != "selected" {
		return nil, validation("contentScope", "Invalid scope")
	}
	if g.ContentScope == "selected" && len(g.ContentIDs) == 0 {
		return nil, validation("contentIds", "Select content")
	}
	if len(g.ContentIDs) > 500 || len(g.TargetIDs) > 100 || len(g.StoragePolicyIDs) > 100 || g.MaxUploadBytes < 0 || g.MaxUploadBytes > 10*1024*1024*1024 || g.MaxBatchItems < 1 || g.MaxBatchItems > 500 {
		return nil, validation("maxBatchItems", "Invalid limits")
	}
	expires, e := time.Parse(time.RFC3339, g.ExpiresAt)
	if e != nil || !expires.After(s.nowTime()) || expires.After(s.nowTime().Add(365*24*time.Hour)) {
		return nil, validation("expiresAt", "Expiry must be within one year")
	}
	g.ExpiresAt = s.stamp(expires)
	if g.ContentIDs == nil {
		g.ContentIDs = []string{}
	}
	if g.TargetIDs == nil {
		g.TargetIDs = []string{}
	}
	if g.StoragePolicyIDs == nil {
		g.StoragePolicyIDs = []string{}
	}
	c.status = 201
	return c.transaction(func(c *call) (any, error) {
		fresh, e := s.Recheck(c.ctx, p)
		if e != nil {
			return nil, e
		}
		if e = s.RequireStepUp(c.ctx, fresh); e != nil {
			return nil, e
		}
		if g.UpdateScope != nil && (fresh.Role != "owner" || len(g.UpdateScope.SourceIDs) > 10 || len(g.UpdateScope.ReleaseKinds) > 3 || len(g.UpdateScope.Channels) > 10 || g.UpdateScope.MaxDownloadBytes < 0 || g.UpdateScope.MaxProbeBytes < 0) {
			return nil, validation("updateScope", "Invalid update scope")
		}
		for _, name := range g.Operations {
			if (strings.HasPrefix(name, "updates.") || strings.HasPrefix(name, "theme-updates.")) && g.UpdateScope == nil {
				return nil, validation("updateScope", "Update scope required")
			}
			op, ok := s.agentOperations[name]
			if !ok || !capabilities[fresh.Role][op.Capability] {
				return nil, validation("operations", "Operation unavailable for this account")
			}
		}
		for _, id := range g.ContentIDs {
			if _, e = s.Authorize(c.ctx, fresh, "content.read", Resource{ContentID: id}); e != nil {
				return nil, e
			}
		}
		token, e := cryptox.RandomToken(32)
		if e != nil {
			return nil, e
		}
		token = "sedge_pat_" + token
		g.ID, e = database.NewID()
		if e != nil {
			return nil, e
		}
		g.CreatedAt = s.now()
		instance, e := s.agentInstance(c.ctx)
		if e != nil {
			return nil, e
		}
		payload, e := json.Marshal(g)
		if e != nil {
			return nil, e
		}
		_, e = s.db.Exec(c.ctx, "INSERT INTO agent_grants(id,account_id,instance_id,token_hash,grant_json,security_version,permissions_version,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?)", g.ID, fresh.AccountID, instance, cryptox.SHA256(token), string(payload), fresh.SecurityVersion, fresh.PermissionsVersion, g.CreatedAt, g.ExpiresAt)
		if e != nil {
			return nil, e
		}
		if e = s.audit(c.ctx, "agent.grant.create", g.ID); e != nil {
			return nil, e
		}
		c.status = 201
		return map[string]any{"grant": g, "token": token}, nil
	})
}

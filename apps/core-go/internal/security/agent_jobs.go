package security

import (
	"context"
	"encoding/json"
)

// BindAgentJob runs inside the domain enqueue transaction. It retains the
// original delegation even when a human later retries the same durable job.
func (s *Service) BindAgentJob(ctx context.Context, p *Principal, kind, id string) error {
	if p == nil || p.AgentGrantID == "" {
		return nil
	}
	if err := s.AuthorizeAgentOperation(ctx, p, p.AgentOperation); err != nil {
		return err
	}
	old, err := s.db.One(ctx, "SELECT * FROM agent_job_grants WHERE kind=? AND job_id=?", kind, id)
	if err != nil {
		return err
	}
	if old != nil {
		if old.String("grant_id") != p.AgentGrantID || old.String("operation") != p.AgentOperation || old.String("approval_id") != p.AgentApprovalID {
			return failure(409, "AGENT_JOB_CONFLICT", "任务已绑定其他 AI 授权，请创建新任务")
		}
		return nil
	}
	var scopes any
	if p.AgentOAuthScopes != nil {
		encoded, e := json.Marshal(p.AgentOAuthScopes)
		if e != nil {
			return e
		}
		scopes = string(encoded)
	}
	_, err = s.db.Exec(ctx, "INSERT INTO agent_job_grants(kind,job_id,grant_id,operation,approval_id,oauth_scopes) VALUES(?,?,?,?,?,?)", kind, id, p.AgentGrantID, p.AgentOperation, p.AgentApprovalID, scopes)
	return err
}
func (s *Service) RecheckAgentJob(ctx context.Context, p *Principal, kind, id string) (*Principal, error) {
	row, err := s.db.One(ctx, "SELECT * FROM agent_job_grants WHERE kind=? AND job_id=?", kind, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return p, nil
	}
	grant, err := s.db.One(ctx, "SELECT a.username FROM agent_grants g JOIN account_ids a ON a.id=g.account_id WHERE g.id=?", row.String("grant_id"))
	if err != nil {
		return nil, err
	}
	if grant == nil {
		return nil, failure(401, "AGENT_GRANT_INVALID", "任务的 AI 授权已失效，请重新授权")
	}
	fresh, err := s.ResolveActor(ctx, grant.String("username"))
	if err != nil {
		return nil, err
	}
	if p != nil && (fresh.AccountID != p.AccountID || fresh.SecurityVersion != p.SecurityVersion || fresh.PermissionsVersion != p.PermissionsVersion) {
		return nil, failure(401, "AGENT_GRANT_INVALID", "任务账号权限已改变，请重新创建任务")
	}
	fresh.AgentGrantID = row.String("grant_id")
	fresh.AgentOperation = row.String("operation")
	fresh.AgentApprovalID = row.String("approval_id")
	fresh.AuthMethod = "agent_job"
	if raw := row.String("oauth_scopes"); raw != "" {
		if err = json.Unmarshal([]byte(raw), &fresh.AgentOAuthScopes); err != nil {
			return nil, err
		}
	}
	if err = s.AuthorizeAgentOperation(ctx, fresh, fresh.AgentOperation); err != nil {
		return nil, err
	}
	if fresh.AgentApprovalID != "" {
		if err = s.RequireStepUp(ctx, fresh); err != nil {
			return nil, err
		}
	}
	return fresh, nil
}

package agentapi

import (
	"context"
	"encoding/json"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (s *Service) fingerprint(ctx context.Context, p *security.Principal, m map[string]any, b Binding) (string, error) {
	if b.Fingerprint == nil {
		return "", fail(500, "PLAN_BINDING_MISSING", "操作尚未提供变更检查")
	}
	v, e := b.Fingerprint(ctx, p, m)
	if e != nil {
		return "", e
	}
	g, e := s.Security.AgentGrantFor(ctx, p)
	if e != nil {
		return "", e
	}
	return Hash(map[string]any{"state": v, "grant": g, "securityVersion": p.SecurityVersion, "permissionsVersion": p.PermissionsVersion}), nil
}
func (s *Service) CreatePlan(ctx context.Context, p *security.Principal, op contracts.AgentOperation, m map[string]any, b Binding) (any, error) {
	fp, e := s.fingerprint(ctx, p, m, b)
	if e != nil {
		return nil, e
	}
	title := op.Title
	changes := []Change{}
	if b.Summary != nil {
		title, changes = b.Summary(m)
	}
	now, end := database.Now(), expires()
	id, e := database.NewID()
	if e != nil {
		return nil, e
	}
	digest := Hash(map[string]any{"id": id, "operation": op.Name, "input": m, "fingerprint": fp, "expiresAt": end})
	plan := map[string]any{"id": id, "operation": op.Name, "title": op.Title, "state": "pending", "digest": digest, "createdAt": now, "expiresAt": end, "summary": title, "changes": changes, "requiresStepUp": op.Approval == "step_up"}
	if review := String(m, "_reviewUrl"); review != "" {
		plan["reviewUrl"] = review
	}
	encoded, _ := json.Marshal(plan)
	input, _ := json.Marshal(m)
	_, e = s.DB.Exec(ctx, "INSERT INTO agent_plans VALUES(?,?,?,?,?,'pending',?,?,?,?,?,NULL,NULL,NULL)", id, p.AgentGrantID, p.AccountID, op.Name, digest, string(encoded), string(input), fp, now, end)
	return plan, e
}
func planView(row database.Row) map[string]any {
	out := map[string]any{}
	if err := json.Unmarshal([]byte(row.String("plan_json")), &out); err != nil || out == nil {
		out = map[string]any{}
	}
	out["state"] = row["state"]
	if row.String("result_json") != "" {
		var v any
		if err := json.Unmarshal([]byte(row.String("result_json")), &v); err == nil {
			out["result"] = v
		}
	}
	return out
}
func (s *Service) Plan(ctx context.Context, p *security.Principal, id string) (any, error) {
	if _, e := s.Security.Recheck(ctx, p); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM agent_plans WHERE id=? AND account_id=? AND grant_id=?", id, p.AccountID, p.AgentGrantID)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, fail(404, "PLAN_MISSING", "计划不存在")
	}
	if e := s.Security.AuthorizeAgentOperation(ctx, p, row.String("operation")); e != nil {
		return nil, e
	}
	return planView(row), nil
}
func (s *Service) OwnPlans(ctx context.Context, p *security.Principal) (any, error) {
	if p.AgentGrantID != "" {
		return nil, fail(403, "BROWSER_REQUIRED", "请在后台查看计划")
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM agent_plans WHERE account_id=? ORDER BY created_at DESC LIMIT 100", p.AccountID)
	out := []any{}
	for _, r := range rows {
		out = append(out, planView(r))
	}
	return out, e
}
func (s *Service) Decide(ctx context.Context, p *security.Principal, id, digest string, approve bool) (any, error) {
	if p.AgentGrantID != "" || p.TokenHash == "" {
		return nil, fail(403, "BROWSER_REQUIRED", "请在后台本人确认")
	}
	preflight, e := s.planExternalFingerprint(ctx, p, id)
	if e != nil {
		return nil, e
	}
	var result any
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Recheck(ctx, p); e != nil {
			return e
		}
		row, e := s.DB.One(ctx, "SELECT * FROM agent_plans WHERE id=? AND account_id=?", id, p.AccountID)
		if e != nil {
			return e
		}
		if row == nil {
			return fail(404, "PLAN_MISSING", "计划不存在")
		}
		if row.String("digest") != digest || row.String("state") != "pending" || row.String("expires_at") <= database.Now() {
			return fail(409, "PLAN_STALE", "计划已改变或过期，请重新准备")
		}
		op := s.catalog[row.String("operation")]
		if op.Approval == "step_up" {
			if e = s.Security.RequireStepUp(ctx, p); e != nil {
				return e
			}
		}
		delegated := *p
		delegated.AgentGrantID = row.String("grant_id")
		delegated.AgentOperation = op.Name
		delegated.AuthMethod = "agent"
		delegated.TokenHash = ""
		if e = s.Security.AuthorizeAgentOperation(ctx, &delegated, op.Name); e != nil {
			return e
		}
		var m map[string]any
		if e = json.Unmarshal([]byte(row.String("input_json")), &m); e != nil {
			return e
		}
		fp := preflight
		if !s.bindings[op.Name].External {
			fp, e = s.fingerprint(ctx, &delegated, m, s.bindings[op.Name])
		}
		if e != nil {
			return e
		}
		if fp != row.String("fingerprint") {
			return fail(409, "PLAN_STALE", "内容、权限或目标已改变，请重新准备")
		}
		state := "rejected"
		if approve {
			state = "approved"
		}
		_, e = s.DB.Exec(ctx, "UPDATE agent_plans SET state=?,approved_at=? WHERE id=?", state, database.Now(), id)
		if e != nil {
			return e
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "agent.plan."+state, id, database.Now())
		if e != nil {
			return e
		}
		row["state"] = state
		result = planView(row)
		return nil
	})
	return result, e
}
func (s *Service) ExecutePlan(ctx context.Context, p *security.Principal, m map[string]any) (result any, err error) {
	id := String(m, "planId")
	preflight, e := s.planExternalFingerprint(ctx, p, id)
	if e != nil {
		return nil, e
	}
	var original map[string]any
	var binding Binding
	var delegated security.Principal
	claim := func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT * FROM agent_plans WHERE id=? AND grant_id=? AND account_id=?", id, p.AgentGrantID, p.AccountID)
		if e != nil {
			return e
		}
		if row == nil {
			return fail(404, "PLAN_MISSING", "计划不存在")
		}
		if row.String("digest") != String(m, "digest") {
			return fail(409, "PLAN_STALE", "计划摘要不一致")
		}
		delegated = *p
		delegated.AgentOperation = row.String("operation")
		delegated.AgentApprovalID = id
		if e = s.Security.AuthorizeAgentOperation(ctx, &delegated, delegated.AgentOperation); e != nil {
			return e
		}
		if row.String("state") == "executed" {
			return json.Unmarshal([]byte(row.String("result_json")), &result)
		}
		if row.String("state") != "approved" || row.String("expires_at") <= database.Now() {
			return fail(409, "PLAN_NOT_APPROVED", "计划尚未批准、已经执行或已过期")
		}
		binding = s.bindings[delegated.AgentOperation]
		if e = json.Unmarshal([]byte(row.String("input_json")), &original); e != nil {
			return e
		}
		fp := preflight
		if !binding.External {
			fp, e = s.fingerprint(ctx, &delegated, original, binding)
		}
		if e != nil {
			return e
		}
		if fp != row.String("fingerprint") {
			return fail(409, "PLAN_STALE", "内容、权限或目标已改变，请重新准备")
		}
		_, e = s.DB.Exec(ctx, "UPDATE agent_plans SET state='executing' WHERE id=? AND state='approved'", id)
		return e
	}
	// Claim and local mutation share one transaction. External work claims first and
	// must use its domain's persistent operation/job identity for reconciliation.
	row, e := s.DB.One(ctx, "SELECT operation FROM agent_plans WHERE id=? AND grant_id=?", id, p.AgentGrantID)
	if e != nil {
		return nil, e
	}
	ext := s.bindings[row.String("operation")].External
	run := func(ctx context.Context) error {
		if !ext {
			if e := claim(ctx); e != nil {
				return e
			}
		}
		if original == nil {
			return nil
		}
		var e error
		result, e = binding.Run(security.WithPrincipal(ctx, &delegated), &delegated, original)
		if e != nil {
			return e
		}
		raw, e := json.Marshal(result)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE agent_plans SET state='executed',executed_at=?,result_json=? WHERE id=?", database.Now(), string(raw), id)
		return e
	}
	if ext {
		if err = s.DB.Tx(ctx, claim); err == nil {
			err = run(ctx)
		}
	} else {
		err = s.DB.Tx(ctx, run)
	}
	return result, err
}
func (s *Service) ApprovalCheck(ctx context.Context, p *security.Principal) error {
	row, e := s.DB.One(ctx, "SELECT * FROM agent_plans WHERE id=? AND account_id=? AND grant_id=? AND operation=? AND state IN ('executing','executed')", p.AgentApprovalID, p.AccountID, p.AgentGrantID, p.AgentOperation)
	if e != nil {
		return e
	}
	if row == nil || row.String("approved_at") == "" || (row.String("state") != "executed" && row.String("expires_at") <= database.Now()) {
		return fail(403, "AGENT_APPROVAL_REQUIRED", "此操作需要本人批准有效计划")
	}
	return nil
}

// External bindings may inspect immutable files and capacity without holding the
// single SQLite writer. Execution still performs the domain's final CAS.
func (s *Service) planExternalFingerprint(ctx context.Context, p *security.Principal, id string) (string, error) {
	row, e := s.DB.One(ctx, "SELECT * FROM agent_plans WHERE id=? AND account_id=?", id, p.AccountID)
	if e != nil {
		return "", e
	}
	if row == nil {
		return "", fail(404, "PLAN_MISSING", "计划不存在")
	}
	if p.AgentGrantID != "" && p.AgentGrantID != row.String("grant_id") {
		return "", fail(404, "PLAN_MISSING", "计划不存在")
	}
	binding := s.bindings[row.String("operation")]
	if !binding.External || row.String("state") == "executed" {
		return "", nil
	}
	delegated := *p
	delegated.AgentGrantID = row.String("grant_id")
	delegated.AgentOperation = row.String("operation")
	delegated.TokenHash = ""
	if e = s.Security.AuthorizeAgentOperation(ctx, &delegated, delegated.AgentOperation); e != nil {
		return "", e
	}
	var input map[string]any
	if e = json.Unmarshal([]byte(row.String("input_json")), &input); e != nil {
		return "", e
	}
	return s.fingerprint(ctx, &delegated, input, binding)
}

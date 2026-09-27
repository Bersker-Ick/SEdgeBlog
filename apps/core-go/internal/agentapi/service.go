// Package agentapi coordinates delegated commands; domain services remain the source of truth.
package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mcpadapter"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Command func(context.Context, *security.Principal, map[string]any) (any, error)
type Binding struct {
	Run         Command
	Fingerprint func(context.Context, *security.Principal, map[string]any) (any, error)
	Summary     func(map[string]any) (string, []Change)
	External    bool
}
type Change struct {
	Label  string `json:"label"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}
type Service struct {
	ReconcileUpdate func(context.Context, *security.Principal, map[string]any) (any, bool, error)
	DB              *database.Store
	Security        *security.Service
	bindings        map[string]Binding
	catalog         map[string]contracts.AgentOperation
}

func New(db *database.Store, sec *security.Service) *Service {
	s := &Service{DB: db, Security: sec, bindings: map[string]Binding{}, catalog: map[string]contracts.AgentOperation{}}
	permissions := []security.AgentOperationPermission{}
	for _, op := range contracts.AgentOperations() {
		s.catalog[op.Name] = op
		extra := []string{}
		switch op.Capability {
		case "content.publish", "content.review":
			extra = []string{"content.read"}
		case "content.write":
			extra = []string{"content.read", "media.read"}
		case "content.read":
			if op.Name == "content.preview" {
				extra = []string{"media.read"}
			}
		case "media.read":
			if op.Name == "assets.references" {
				extra = []string{"content.read"}
			}
		case "template.write":
			extra = []string{"content.read", "media.read"}
		case "diagnostics.read":
			extra = []string{"content.read", "media.read"}
		}
		if op.Name == "themes.preview" {
			extra = append(extra, "content.read", "media.read")
		}
		if op.Name == "themes.publish.plan" {
			extra = append(extra, "settings.manage", "media.read")
		}
		if op.Name == "storage.probe.plan" || op.Name == "storage.probe.get" || op.Name == "storage.probe.resume" {
			extra = append(extra, "media.write", "media.read")
		}
		permissions = append(permissions, security.AgentOperationPermission{Name: op.Name, Capability: op.Capability, ReadOnly: op.ReadOnly, AllowedCapabilities: extra})
	}
	sec.SetAgentOperations(permissions)
	sec.SetAgentApprovalCheck(s.ApprovalCheck)
	return s
}
func (s *Service) Bind(name string, b Binding) {
	if _, ok := s.catalog[name]; !ok {
		panic("unknown agent operation: " + name)
	}
	s.bindings[name] = b
}
func (s *Service) Catalog(ctx context.Context, p *security.Principal) ([]contracts.AgentOperation, error) {
	fresh, err := s.Security.Recheck(ctx, p)
	if err != nil {
		return nil, err
	}
	p = fresh
	out := []contracts.AgentOperation{}
	for _, op := range contracts.AgentOperations() {
		if _, ok := s.bindings[op.Name]; !ok {
			continue
		}
		if p.AgentGrantID != "" {
			if err := s.Security.AuthorizeAgentOperation(ctx, p, op.Name); err != nil {
				continue
			}
		} else {
			allowed, err := s.Security.Can(ctx, p, op.Capability, security.Resource{})
			if err != nil {
				return nil, err
			}
			if !allowed {
				continue
			}
		}
		out = append(out, op)
	}
	return out, nil
}
func (s *Service) Tools(ctx context.Context) ([]mcpadapter.Tool, error) {
	ops, err := s.Catalog(ctx, security.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	out := []mcpadapter.Tool{}
	for _, op := range ops {
		out = append(out, mcpadapter.Tool{Name: op.ToolName, Title: op.Title, Description: op.Description, InputSchema: op.InputSchema, ReadOnly: op.ReadOnly, Destructive: op.Approval != "none", Idempotent: !op.ReadOnly})
	}
	return out, nil
}
func (s *Service) Call(ctx context.Context, tool string, input json.RawMessage) (any, error) {
	for _, op := range s.catalog {
		if op.ToolName == tool {
			return s.Invoke(ctx, security.FromContext(ctx), op.Name, input)
		}
	}
	return nil, fail(404, "AGENT_TOOL_MISSING", "此工具不可用")
}
func fail(status int, code, msg string) error  { return apierr.New(status, code, msg) }
func Hash(v any) string                        { b, _ := json.Marshal(v); return cryptox.SHA256(string(b)) }
func String(m map[string]any, k string) string { v, _ := m[k].(string); return v }
func Object(v any) map[string]any {
	b, _ := json.Marshal(v)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}
func (s *Service) Invoke(ctx context.Context, p *security.Principal, name string, raw json.RawMessage) (result any, err error) {
	op, ok := s.catalog[name]
	b, bound := s.bindings[name]
	if !ok || !bound {
		return nil, fail(404, "AGENT_OPERATION_MISSING", "此操作不可用")
	}
	if err = s.Security.AuthorizeAgentOperation(ctx, p, name); err != nil {
		return nil, err
	}
	clone := *p
	clone.AgentOperation = name
	p = &clone
	ctx = security.WithPrincipal(ctx, p)
	var input any
	if err = json.Unmarshal(raw, &input); err != nil {
		return nil, fail(400, "INVALID_JSON", "请求不是有效 JSON")
	}
	parsed, err := contracts.ParseObject(op.SchemaName, input)
	if err != nil {
		return nil, err
	}
	m := Object(contracts.Plain(parsed))
	if op.ReadOnly {
		return b.Run(ctx, p, m)
	}
	id := String(m, "operationId")
	if id == "" {
		var e error
		id, e = database.NewID()
		if e != nil {
			return nil, e
		}
		m["operationId"] = id
	}
	digest := Hash(m)
	if name == "plans.execute" && s.ReconcileUpdate != nil {
		v, found, e := s.ReconcileUpdate(ctx, p, m)
		if e != nil {
			return nil, e
		}
		if found {
			encoded, e := json.Marshal(v)
			if e != nil {
				return nil, e
			}
			e = s.DB.Tx(ctx, func(ctx context.Context) error {
				row, e := s.DB.One(ctx, "SELECT * FROM agent_operations WHERE grant_id=? AND id=?", p.AgentGrantID, id)
				if e != nil {
					return e
				}
				if row != nil && (row.String("request_hash") != digest || row.String("operation") != name) {
					return fail(409, "OPERATION_CONFLICT", "同一操作号的参数已改变")
				}
				_, e = s.DB.Exec(ctx, "INSERT INTO agent_operations(id,grant_id,account_id,operation,request_hash,state,result_json,created_at,updated_at,request_json) VALUES(?,?,?,?,?,'succeeded',?,?,?,?) ON CONFLICT(grant_id,id) DO UPDATE SET state='succeeded',result_json=excluded.result_json,updated_at=excluded.updated_at", id, p.AgentGrantID, p.AccountID, name, digest, string(encoded), database.Now(), database.Now(), string(raw))
				return e
			})
			return v, e
		}
	}
	var replay bool
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if err := s.Security.AuthorizeAgentOperation(ctx, p, name); err != nil {
			return err
		}
		row, e := s.DB.One(ctx, "SELECT * FROM agent_operations WHERE grant_id=? AND id=?", p.AgentGrantID, id)
		if e != nil {
			return e
		}
		if row != nil {
			if row.String("request_hash") != digest || row.String("operation") != name {
				return fail(409, "OPERATION_CONFLICT", "同一操作号的参数已改变")
			}
			if e := s.authorizeReceipt(ctx, p, row); e != nil {
				return e
			}
			if row.String("state") == "succeeded" {
				replay = true
				return json.Unmarshal([]byte(row.String("result_json")), &result)
			}
			if row.String("state") == "failed" {
				return fail(409, "OPERATION_FAILED", "此前操作失败；读取回执并重新准备操作")
			}
			return fail(409, "OPERATION_PENDING", "该操作仍在执行或等待核对，请读取原回执")
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO agent_operations(id,grant_id,account_id,operation,request_hash,state,result_json,error_code,created_at,updated_at,request_json) VALUES(?,?,?,?,?,'running',NULL,NULL,?,?,?)", id, p.AgentGrantID, p.AccountID, name, digest, database.Now(), database.Now(), string(raw))
		return e
	})
	if err != nil || replay {
		return result, err
	}
	execute := func(ctx context.Context) error {
		if e := s.Security.AuthorizeAgentOperation(ctx, p, name); e != nil {
			return e
		}
		var e error
		if op.Approval != "none" {
			result, e = s.CreatePlan(ctx, p, op, m, b)
		} else {
			result, e = b.Run(ctx, p, m)
		}
		if e != nil {
			return e
		}
		data, e := json.Marshal(result)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE agent_operations SET state='succeeded',result_json=?,updated_at=? WHERE grant_id=? AND id=?", string(data), database.Now(), p.AgentGrantID, id)
		return e
	}
	if b.External {
		err = execute(ctx)
	} else {
		err = s.DB.Tx(ctx, execute)
	}
	if err != nil {
		code := "OPERATION_ERROR"
		var pub interface{ ErrorCode() string }
		if errors.As(err, &pub) {
			code = pub.ErrorCode()
		}
		state := "failed"
		if b.External {
			state = "unknown"
		}
		_, _ = s.DB.Exec(context.WithoutCancel(ctx), "UPDATE agent_operations SET state=?,error_code=?,updated_at=? WHERE grant_id=? AND id=?", state, code, database.Now(), p.AgentGrantID, id)
	}
	return result, err
}
func (s *Service) Receipt(ctx context.Context, p *security.Principal, id string) (any, error) {
	if _, e := s.Security.Recheck(ctx, p); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT id,operation,state,result_json,error_code,created_at,updated_at,request_json FROM agent_operations WHERE grant_id=? AND id=? AND account_id=?", p.AgentGrantID, id, p.AccountID)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, fail(404, "OPERATION_MISSING", "操作记录不存在")
	}
	if e := s.authorizeReceipt(ctx, p, row); e != nil {
		return nil, e
	}
	return receipt(row), nil
}
func receipt(r database.Row) map[string]any {
	var result any
	if r.String("result_json") != "" {
		_ = json.Unmarshal([]byte(r.String("result_json")), &result)
	}
	return map[string]any{"id": r["id"], "operation": r["operation"], "state": r["state"], "result": result, "errorCode": r["error_code"], "createdAt": r["created_at"], "updatedAt": r["updated_at"]}
}
func (s *Service) OwnOperations(ctx context.Context, p *security.Principal) (any, error) {
	if p.AgentGrantID != "" {
		return nil, fail(403, "BROWSER_REQUIRED", "请在后台查看操作记录")
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM agent_operations WHERE account_id=? ORDER BY created_at DESC LIMIT 100", p.AccountID)
	out := []any{}
	for _, r := range rows {
		out = append(out, receipt(r))
	}
	return out, e
}
func expires() string { return time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339Nano) }

func (s *Service) authorizeReceipt(ctx context.Context, p *security.Principal, row database.Row) error {
	if e := s.Security.AuthorizeAgentOperation(ctx, p, row.String("operation")); e != nil {
		return e
	}
	if row.String("operation") != "plans.execute" {
		return nil
	}
	var input map[string]any
	if e := json.Unmarshal([]byte(row.String("request_json")), &input); e != nil {
		return e
	}
	plan, e := s.DB.One(ctx, "SELECT operation FROM agent_plans WHERE id=? AND grant_id=? AND account_id=?", String(input, "planId"), p.AgentGrantID, p.AccountID)
	if e != nil {
		return e
	}
	if plan == nil {
		return fail(404, "PLAN_MISSING", "计划不存在")
	}
	return s.Security.AuthorizeAgentOperation(ctx, p, plan.String("operation"))
}

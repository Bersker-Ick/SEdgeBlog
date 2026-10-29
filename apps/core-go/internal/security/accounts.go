package security

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

var usernamePattern = regexp.MustCompile(`^[\p{L}\p{N}_.@-]{1,80}$`)
var uuidPattern = regexp.MustCompile(`^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)

func uuidField(b map[string]any, name string) (string, error) {
	v, err := textField(b, name, 1, 100)
	if err != nil {
		return "", err
	}
	if !uuidPattern.MatchString(v) {
		return "", validation(name, "Invalid UUID")
	}
	return v, nil
}
func roleValid(role string) bool {
	return role == "owner" || role == "admin" || role == "editor" || role == "author"
}
func (s *Service) audit(ctx context.Context, action, id string) error {
	auditID, err := database.NewID()
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, action, id, s.now())
	return err
}
func (s *Service) targetAccount(ctx context.Context, id string, username bool) (database.Row, error) {
	column := "a.id"
	if username {
		column = "u.username"
	}
	row, err := s.db.One(ctx, "SELECT a.id,u.username,p.* FROM admins u JOIN account_ids a ON a.username=u.username JOIN account_profiles p ON p.account_id=a.id WHERE "+column+"=?", id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, failure(404, "NOT_FOUND", "账号不存在")
	}
	return row, nil
}
func manageTarget(actor *Principal, targetRole, newRole string) error {
	if actor.Role != "owner" && ((targetRole != "author" && targetRole != "editor") || (newRole != "" && newRole != "author" && newRole != "editor")) {
		return failure(403, "FORBIDDEN", "管理员只能管理作者和编辑账号")
	}
	return nil
}
func (s *Service) preserveOwner(ctx context.Context, target database.Row, role, status string) error {
	if target.String("role") == "owner" && target.String("status") == "active" && (role != "owner" || status != "active") {
		row, err := s.db.One(ctx, "SELECT count(*) AS n FROM account_profiles WHERE role='owner' AND status='active'")
		if err != nil {
			return err
		}
		if row.Int("n") <= 1 {
			return failure(409, "LAST_OWNER", "至少保留一位有效所有者，请先转让所有权")
		}
	}
	return nil
}
func (s *Service) revokeAccount(ctx context.Context, id, username string, security bool) error {
	q := "UPDATE account_profiles SET permissions_version=permissions_version+1"
	if security {
		q += ",security_version=security_version+1"
	}
	q += " WHERE account_id=?"
	for _, statement := range []struct {
		query string
		args  []any
	}{{q, []any{id}}, {"DELETE FROM sessions WHERE username=?", []any{username}}, {"DELETE FROM auth_challenges WHERE account_id=?", []any{id}}, {"UPDATE publication_grants SET state='revoked' WHERE actor_id=?", []any{id}}} {
		if _, err := s.db.Exec(ctx, statement.query, statement.args...); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) verifyCurrent(ctx context.Context, p *Principal, password string) (string, error) {
	if err := s.RateLimit(ctx, "account:"+p.Username, 10, 600); err != nil {
		return "", err
	}
	row, err := s.db.One(ctx, "SELECT password_hash FROM admins WHERE username=?", p.Username)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", failure(403, "PASSWORD_INVALID", "当前密码不正确")
	}
	valid, err := s.verifyPassword(ctx, password, row.String("password_hash"))
	if err != nil {
		return "", err
	}
	if !valid {
		return "", failure(403, "PASSWORD_INVALID", "当前密码不正确")
	}
	return row.String("password_hash"), nil
}
func (s *Service) recheckPassword(ctx context.Context, username, expected string) error {
	row, err := s.db.One(ctx, "SELECT password_hash FROM admins WHERE username=?", username)
	if err != nil {
		return err
	}
	if row == nil || row.String("password_hash") != expected {
		return failure(409, "ACCOUNT_CHANGED", "账号已更新，请重新登录")
	}
	return nil
}

func (s *Service) teamOperation(c *call, p *Principal, operationID string, input cryptox.OrderedObject, run route) (any, error) {
	digest, err := cryptox.LegacyJSONHash(input)
	if err != nil {
		return nil, err
	}
	return c.transaction(func(c *call) (any, error) {
		if _, err := s.Authorize(c.ctx, p, "team.manage", Resource{}); err != nil {
			return nil, err
		}
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		old, err := s.db.One(c.ctx, "SELECT * FROM team_operations WHERE actor_id=? AND operation_id=?", p.AccountID, operationID)
		if err != nil {
			return nil, err
		}
		if old != nil {
			if old.String("request_hash") != digest {
				return nil, failure(409, "OPERATION_CONFLICT", "这次操作内容已改变")
			}
			var result any
			err := json.Unmarshal([]byte(old.String("result")), &result)
			return result, err
		}
		result, err := run(c)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		_, err = s.db.Exec(c.ctx, "INSERT INTO team_operations VALUES(?,?,?,?)", p.AccountID, operationID, digest, string(encoded))
		return result, err
	})
}

func (s *Service) registerAccounts(mux *http.ServeMux) {
	s.route(mux, "GET /api/admin/accounts", true, s.listAccounts)
	s.route(mux, "POST /api/admin/accounts", true, s.createAccount)
	s.route(mux, "PUT /api/admin/accounts/password", true, s.changePassword)
	s.route(mux, "PATCH /api/admin/accounts/{id}/role", true, func(c *call) (any, error) { return s.changeAccount(c, "role") })
	s.route(mux, "PATCH /api/admin/accounts/{id}/status", true, func(c *call) (any, error) { return s.changeAccount(c, "status") })
	s.route(mux, "PATCH /api/admin/contents/{id}/owner", true, s.transferContent)
	s.route(mux, "DELETE /api/admin/accounts/{username}", true, s.deleteAccount)
	s.route(mux, "GET /api/admin/account/sessions", true, func(c *call) (any, error) {
		p, err := c.current()
		if err != nil {
			return nil, err
		}
		rows, err := s.db.Query(c.ctx, "SELECT token_hash,csrf,expires_at FROM sessions WHERE username=? AND expires_at>? ORDER BY expires_at DESC", p.Username, s.now())
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, len(rows))
		for _, row := range rows {
			out = append(out, map[string]any{"id": row.String("token_hash"), "expiresAt": row.String("expires_at"), "current": constantEqual(row.String("csrf"), p.CSRFToken)})
		}
		return out, nil
	})
	s.route(mux, "DELETE /api/admin/account/sessions/{id}", true, func(c *call) (any, error) {
		p, err := c.current()
		if err != nil {
			return nil, err
		}
		return c.transaction(func(c *call) (any, error) {
			if _, err := s.Recheck(c.ctx, p); err != nil {
				return nil, err
			}
			if _, err := s.db.Exec(c.ctx, "DELETE FROM sessions WHERE username=? AND token_hash=?", p.Username, c.r.PathValue("id")); err != nil {
				return nil, err
			}
			err := s.audit(c.ctx, "account.session.revoke", p.Username)
			return map[string]any{"revoked": true}, err
		})
	})
}

func (s *Service) listAccounts(c *call) (any, error) {
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(c.ctx, "SELECT a.id,p.*,u.username,(SELECT count(*) FROM content_ownership WHERE account_id=a.id) AS content_count,(SELECT count(*) FROM media_ownership WHERE account_id=a.id)+(SELECT count(*) FROM asset_sources WHERE account_id=a.id AND kind!='image') AS media_count FROM admins u JOIN account_ids a ON a.username=u.username JOIN account_profiles p ON p.account_id=a.id ORDER BY u.username")
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		if p.Role != "owner" && row.String("role") != "author" && row.String("role") != "editor" && row.String("id") != p.AccountID {
			continue
		}
		out = append(out, map[string]any{"id": row.String("id"), "username": row.String("username"), "role": row.String("role"), "status": row.String("status"), "version": row.Int("permissions_version"), "contentCount": row.Int("content_count"), "mediaCount": row.Int("media_count")})
	}
	return out, nil
}

func (s *Service) createAccount(c *call) (any, error) {
	b, err := c.body("username", "password", "currentPassword", "role")
	if err != nil {
		return nil, err
	}
	username, err := textField(b, "username", 0, 65536)
	if err != nil {
		return nil, err
	}
	username = trimJS(username)
	if !usernamePattern.MatchString(username) {
		return nil, validation("username", "Invalid username")
	}
	password, err := textField(b, "password", 12, 200)
	if err != nil {
		return nil, err
	}
	currentPassword, err := textField(b, "currentPassword", 0, 500)
	if err != nil {
		return nil, err
	}
	role := "author"
	if value, exists := b["role"]; exists {
		var ok bool
		role, ok = value.(string)
		if !ok || !roleValid(role) {
			return nil, validation("role", "Invalid account role")
		}
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if _, err := s.Authorize(c.ctx, p, "team.manage", Resource{}); err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	if err := manageTarget(p, role, role); err != nil {
		return nil, err
	}
	expected, err := s.verifyCurrent(c.ctx, p, currentPassword)
	if err != nil {
		return nil, err
	}
	encoded, err := s.hashPassword(c.ctx, password)
	if err != nil {
		return nil, err
	}
	result, err := c.transaction(func(c *call) (any, error) {
		if _, err := s.Authorize(c.ctx, p, "team.manage", Resource{}); err != nil {
			return nil, err
		}
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		if err := s.recheckPassword(c.ctx, p.Username, expected); err != nil {
			return nil, err
		}
		prior, err := s.db.One(c.ctx, "SELECT 1 FROM admins WHERE username=?", username)
		if err != nil {
			return nil, err
		}
		if prior != nil {
			return nil, failure(409, "ACCOUNT_EXISTS", "用户名已存在")
		}
		id, e := database.NewID()
		if e != nil {
			return nil, e
		}
		if _, err = s.db.Exec(c.ctx, "INSERT INTO admins VALUES(?,?)", username, encoded); err != nil {
			return nil, err
		}
		if _, err = s.db.Exec(c.ctx, "INSERT INTO account_ids VALUES(?,?)", username, id); err != nil {
			return nil, err
		}
		if _, err = s.db.Exec(c.ctx, "INSERT INTO account_profiles(account_id,role,status,created_at) VALUES(?,?,'active',?)", id, role, s.now()); err != nil {
			return nil, err
		}
		if err := s.audit(c.ctx, "account.create", id); err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "username": username, "role": role}, nil
	})
	if err == nil {
		c.status = 201
	}
	return result, err
}

func (s *Service) changePassword(c *call) (any, error) {
	b, err := c.body("password", "currentPassword")
	if err != nil {
		return nil, err
	}
	password, err := textField(b, "password", 12, 200)
	if err != nil {
		return nil, err
	}
	currentPassword, err := textField(b, "currentPassword", 0, 500)
	if err != nil {
		return nil, err
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	expected, err := s.verifyCurrent(c.ctx, p, currentPassword)
	if err != nil {
		return nil, err
	}
	encoded, err := s.hashPassword(c.ctx, password)
	if err != nil {
		return nil, err
	}
	return c.transaction(func(c *call) (any, error) {
		if _, err := s.Authorize(c.ctx, p, "security.self", Resource{}); err != nil {
			return nil, err
		}
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		if err := s.recheckPassword(c.ctx, p.Username, expected); err != nil {
			return nil, err
		}
		if _, err := s.db.Exec(c.ctx, "UPDATE admins SET password_hash=? WHERE username=?", encoded, p.Username); err != nil {
			return nil, err
		}
		if err := s.revokeAccount(c.ctx, p.AccountID, p.Username, true); err != nil {
			return nil, err
		}
		if err := s.audit(c.ctx, "account.password", p.AccountID); err != nil {
			return nil, err
		}
		if _, err := s.RecordEvent(c.ctx, p.AccountID, "password_changed", "", "", ""); err != nil {
			return nil, err
		}
		return map[string]any{"reauthenticate": true}, nil
	})
}

func (s *Service) changeAccount(c *call, field string) (any, error) {
	// field 直接进入 UPDATE 的列名位置，占位符无法绑定标识符，因此只接受白名单枚举。
	if field != "role" && field != "status" {
		return nil, failure(400, "INVALID_FIELD", "不支持的状态变更字段")
	}
	b, err := c.body("operationId", "baseVersion", "value")
	if err != nil {
		return nil, err
	}
	op, err := uuidField(b, "operationId")
	if err != nil {
		return nil, err
	}
	version, err := integerField(b, "baseVersion", 1)
	if err != nil {
		return nil, err
	}
	value, err := textField(b, "value", 1, 30)
	if err != nil {
		return nil, err
	}
	if (field == "role" && !roleValid(value)) || (field == "status" && value != "active" && value != "disabled") {
		return nil, validation("value", "Invalid account state")
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	id := c.r.PathValue("id")
	input := cryptox.OrderedObject{{Name: "operationId", Value: op}, {Name: "baseVersion", Value: version}, {Name: "value", Value: value}, {Name: "id", Value: id}, {Name: "field", Value: field}}
	return s.teamOperation(c, p, op, input, func(c *call) (any, error) {
		target, err := s.targetAccount(c.ctx, id, false)
		if err != nil {
			return nil, err
		}
		newRole := ""
		if field == "role" {
			newRole = value
		}
		if err := manageTarget(p, target.String("role"), newRole); err != nil {
			return nil, err
		}
		if target.Int("permissions_version") != version {
			return nil, failure(409, "ACCOUNT_CHANGED", "账号已更新，请重新读取")
		}
		role, status := target.String("role"), target.String("status")
		if field == "role" {
			role = value
		} else {
			status = value
		}
		if err := s.preserveOwner(c.ctx, target, role, status); err != nil {
			return nil, err
		}
		if _, err = s.db.Exec(c.ctx, "UPDATE account_profiles SET "+field+"=? WHERE account_id=?", value, target.String("id")); err != nil {
			return nil, err
		}
		if err := s.revokeAccount(c.ctx, target.String("id"), target.String("username"), field == "status"); err != nil {
			return nil, err
		}
		if field == "status" && value == "disabled" {
			if err := s.cancelAccountAssetWork(c.ctx, target.String("id")); err != nil {
				return nil, err
			}
		}
		if err := s.audit(c.ctx, "account."+field, target.String("id")); err != nil {
			return nil, err
		}
		return map[string]any{"updated": true}, nil
	})
}

func (s *Service) transferContent(c *call) (any, error) {
	b, err := c.body("operationId", "baseVersion", "accountId")
	if err != nil {
		return nil, err
	}
	op, err := uuidField(b, "operationId")
	if err != nil {
		return nil, err
	}
	version, err := integerField(b, "baseVersion", 1)
	if err != nil {
		return nil, err
	}
	account, err := uuidField(b, "accountId")
	if err != nil {
		return nil, err
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	id := c.r.PathValue("id")
	input := cryptox.OrderedObject{{Name: "operationId", Value: op}, {Name: "baseVersion", Value: version}, {Name: "accountId", Value: account}, {Name: "id", Value: id}}
	return s.teamOperation(c, p, op, input, func(c *call) (any, error) {
		target, err := s.targetAccount(c.ctx, account, false)
		if err != nil {
			return nil, err
		}
		if target.String("status") != "active" {
			return nil, failure(400, "ACCOUNT_UNAVAILABLE", "接收账号不可用")
		}
		row, err := s.db.One(c.ctx, "SELECT revision FROM contents WHERE id=?", id)
		if err != nil {
			return nil, err
		}
		if row == nil || row.Int("revision") != version {
			return nil, failure(409, "REVISION_CONFLICT", "内容已改变，请重新读取")
		}
		if _, err = s.db.Exec(c.ctx, "INSERT OR REPLACE INTO content_ownership VALUES(?,?)", id, target.String("id")); err != nil {
			return nil, err
		}
		err = s.audit(c.ctx, "content.owner", id)
		return map[string]any{"transferred": true}, err
	})
}

func (s *Service) deleteAccount(c *call) (any, error) {
	b, err := c.body("currentPassword", "transferTo")
	if err != nil {
		return nil, err
	}
	password, err := textField(b, "currentPassword", 0, 500)
	if err != nil {
		return nil, err
	}
	transfer := ""
	if _, exists := b["transferTo"]; exists {
		transfer, err = uuidField(b, "transferTo")
		if err != nil {
			return nil, err
		}
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	expected, err := s.verifyCurrent(c.ctx, p, password)
	if err != nil {
		return nil, err
	}
	username := c.r.PathValue("username")
	return c.transaction(func(c *call) (any, error) {
		if _, err := s.Authorize(c.ctx, p, "team.manage", Resource{}); err != nil {
			return nil, err
		}
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		if err := s.recheckPassword(c.ctx, p.Username, expected); err != nil {
			return nil, err
		}
		target, err := s.targetAccount(c.ctx, username, true)
		if err != nil {
			return nil, err
		}
		if err := manageTarget(p, target.String("role"), ""); err != nil {
			return nil, err
		}
		id := target.String("id")
		if id == p.AccountID {
			return nil, failure(400, "ACCOUNT_SELF", "不能删除当前账号")
		}
		if err := s.preserveOwner(c.ctx, target, target.String("role"), "deleted"); err != nil {
			return nil, err
		}
		count, err := s.db.One(c.ctx, "SELECT (SELECT count(*) FROM content_ownership WHERE account_id=?)+(SELECT count(*) FROM media_ownership WHERE account_id=?)+(SELECT count(*) FROM asset_sources WHERE account_id=?) AS n", id, id, id)
		if err != nil {
			return nil, err
		}
		if count.Int("n") > 0 && transfer == "" {
			return nil, failure(409, "TRANSFER_REQUIRED", "请先选择接收内容和素材的账号")
		}
		if transfer != "" {
			receiver, err := s.targetAccount(c.ctx, transfer, false)
			if err != nil {
				return nil, err
			}
			if receiver.String("id") == id || receiver.String("status") != "active" {
				return nil, failure(400, "INVALID_TRANSFER", "请选择其他有效账号")
			}
			for _, q := range []string{"UPDATE content_ownership SET account_id=? WHERE account_id=?", "UPDATE media_ownership SET account_id=? WHERE account_id=?", "UPDATE asset_sources SET account_id=?,revision=revision+1 WHERE account_id=?"} {
				if _, err = s.db.Exec(c.ctx, q, receiver.String("id"), id); err != nil {
					return nil, err
				}
			}
		}
		if err := s.cancelAccountAssetWork(c.ctx, id); err != nil {
			return nil, err
		}
		if err := s.revokeAccount(c.ctx, id, username, true); err != nil {
			return nil, err
		}
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{"INSERT INTO account_tombstones VALUES(?,?,?)", []any{id, username, s.now()}},
			{"UPDATE account_profiles SET status='deleted' WHERE account_id=?", []any{id}},
			{"DELETE FROM writing_operations WHERE username=?", []any{username}},
			{"DELETE FROM ops_requests WHERE actor=?", []any{username}},
			{"DELETE FROM admins WHERE username=?", []any{username}},
		} {
			if _, err = s.db.Exec(c.ctx, statement.query, statement.args...); err != nil {
				return nil, err
			}
		}
		if err := s.audit(c.ctx, "account.delete", id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true}, nil
	})
}

func (s *Service) cancelAccountAssetWork(ctx context.Context, account string) error {
	if _, err := s.db.Exec(ctx, "UPDATE asset_uploads SET state='cancelled',error='上传账号已停用，请由有权人员重新选择文件',lease_owner=NULL,lease_until=NULL WHERE account_id=? AND state IN ('receiving','validating')", account); err != nil {
		return err
	}
	jobs, err := s.db.Query(ctx, "SELECT id,state,version_id FROM asset_jobs WHERE actor_id=? AND state NOT IN ('ready','cancelled','unknown')", account)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		state, message := "failed", "上传账号已停用，请由有权人员重新确认"
		if job.String("state") == "uploading" {
			state, message = "unknown", "上传账号已停用，请核对已发出的远端结果"
		}
		if _, err = s.db.Exec(ctx, "UPDATE asset_jobs SET state=?,error=?,progress=0,updated_at=?,lease_owner=NULL,lease_until=NULL WHERE id=?", state, message, s.now(), job.String("id")); err != nil {
			return err
		}
		if _, err = s.db.Exec(ctx, "UPDATE asset_versions SET state=?,error=? WHERE id=?", state, message, job.String("version_id")); err != nil {
			return err
		}
		if _, err = s.db.Exec(ctx, "UPDATE asset_uploads SET state=?,error=? WHERE job_id=?", state, message, job.String("id")); err != nil {
			return err
		}
	}
	return nil
}

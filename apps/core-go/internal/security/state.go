package security

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}
func (s *Service) assertReady(ctx context.Context) error {
	row, err := s.db.One(ctx, "SELECT restore_locked FROM security_state WHERE id=1")
	if err != nil {
		return err
	}
	if row.Bool("restore_locked") {
		return failure(503, "SECURITY_RESTORE_CHECK", "备份恢复后需站点所有者在服务器完成登录方式检查")
	}
	return nil
}
func (s *Service) hasMFA(ctx context.Context, id string) (bool, error) {
	row, err := s.db.One(ctx, "SELECT 1 FROM account_totp WHERE account_id=?", id)
	return row != nil, err
}
func (s *Service) hasStrongFactor(ctx context.Context, id string) (bool, error) {
	row, err := s.db.One(ctx, "SELECT (EXISTS(SELECT 1 FROM account_totp WHERE account_id=?)) OR (EXISTS(SELECT 1 FROM account_passkeys WHERE account_id=?)) AS n", id, id)
	return row.Bool("n"), err
}
func (s *Service) RateLimit(ctx context.Context, key string, limit int64, seconds int64) error {
	return s.db.Tx(ctx, func(ctx context.Context) error {
		current := s.nowTime().UnixMilli()
		row, err := s.db.One(ctx, "SELECT count,expires_at FROM rate_limits WHERE key=?", key)
		if err != nil {
			return err
		}
		if row == nil || row.Int("expires_at") <= current {
			_, err = s.db.Exec(ctx, "INSERT OR REPLACE INTO rate_limits VALUES(?,1,?)", key, current+seconds*1000)
			return err
		}
		if row.Int("count") >= limit {
			return failure(429, "RATE_LIMIT", "操作过于频繁，请稍后再试")
		}
		_, err = s.db.Exec(ctx, "UPDATE rate_limits SET count=count+1 WHERE key=?", key)
		return err
	})
}
func (c *call) limit(account string) error {
	if account == "" {
		account = "anonymous"
	}
	if err := c.s.RateLimit(c.ctx, "security:network:"+c.s.network(c.r), 60, 300); err != nil {
		return err
	}
	return c.s.RateLimit(c.ctx, "security:account:"+account, 20, 300)
}
func (s *Service) accountUsername(ctx context.Context, id string) (string, error) {
	row, err := s.db.One(ctx, "SELECT username FROM account_ids WHERE id=?", id)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", failure(400, "AUTH_INVALID", "验证未通过，请重新登录")
	}
	return row.String("username"), nil
}

func (c *call) finish(username, method string) (map[string]any, error) {
	actor, err := c.s.ResolveActor(c.ctx, username)
	if err != nil {
		return nil, err
	}
	token, err := cryptox.RandomToken(32)
	if err != nil {
		return nil, err
	}
	csrf, err := cryptox.RandomToken(32)
	if err != nil {
		return nil, err
	}
	tokenHash, stamp := cryptox.SHA256(token), c.s.now()
	stepUp := any(stamp)
	if method == "recovery" {
		stepUp = nil
	}
	if _, err = c.s.db.Exec(c.ctx, "INSERT INTO sessions VALUES(?,?,?,?)", tokenHash, username, csrf, c.s.stamp(c.s.nowTime().Add(24*time.Hour))); err != nil {
		return nil, err
	}
	if _, err = c.s.db.Exec(c.ctx, "INSERT INTO session_security VALUES(?,?,?,?,?,?,?,?)", tokenHash, method, stamp, stepUp, actor.SecurityVersion, actor.PermissionsVersion, browser(c.r), actor.AccountID); err != nil {
		return nil, err
	}
	seen, err := c.s.db.One(c.ctx, "SELECT 1 FROM security_events WHERE account_id=? AND event='login_success' AND coarse_network=? AND browser_family=? LIMIT 1", actor.AccountID, c.s.network(c.r), browser(c.r))
	if err != nil {
		return nil, err
	}
	if seen == nil {
		if _, err = c.s.RecordEvent(c.ctx, actor.AccountID, "new_device_login", "success", c.s.network(c.r), browser(c.r)); err != nil {
			return nil, err
		}
	}
	if _, err = c.s.RecordEvent(c.ctx, actor.AccountID, "login_success", "success", c.s.network(c.r), browser(c.r)); err != nil {
		return nil, err
	}
	c.sessionCookie(token, 86400)
	return map[string]any{"username": username, "csrfToken": csrf, "accountId": actor.AccountID, "role": actor.Role, "recoveryRequired": method == "recovery"}, nil
}
func (c *call) failed(id string) error {
	return c.s.db.Tx(c.ctx, func(ctx context.Context) error {
		if _, err := c.s.RecordEvent(ctx, id, "login_failed", "failed", c.s.network(c.r), browser(c.r)); err != nil {
			return err
		}
		row, err := c.s.db.One(ctx, "SELECT count(*) AS n FROM security_events WHERE account_id=? AND event='login_failed' AND occurred_at>?", id, c.s.stamp(c.s.nowTime().Add(-5*time.Minute)))
		if err != nil {
			return err
		}
		if row.Int("n") == 5 {
			_, err = c.s.RecordEvent(ctx, id, "failed_login_surge", "warning", c.s.network(c.r), browser(c.r))
		}
		return err
	})
}

type challenge struct {
	ChallengeID string `json:"challengeId"`
	ExpiresAt   string `json:"expiresAt"`
}

func (s *Service) newChallenge(ctx context.Context, purpose, account string, expected any, binding, sessionHash string) (challenge, error) {
	id, e := database.NewID()
	if e != nil {
		return challenge{}, e
	}
	expires := s.stamp(s.nowTime().Add(5 * time.Minute))
	var version any
	if account != "" {
		row, err := s.db.One(ctx, "SELECT security_version FROM account_profiles WHERE account_id=?", account)
		if err != nil {
			return challenge{}, err
		}
		if row != nil {
			version = row.Int("security_version")
		}
	}
	encoded, err := json.Marshal(expected)
	if err != nil {
		return challenge{}, err
	}
	_, err = s.db.Exec(ctx, "INSERT INTO auth_challenges(id,purpose,account_id,expected,binding_hash,expires_at,security_version,session_hash) VALUES(?,?,?,?,?,?,?,?)", id, purpose, nilIfEmpty(account), string(encoded), cryptox.SHA256(binding), expires, version, nilIfEmpty(sessionHash))
	return challenge{ChallengeID: id, ExpiresAt: expires}, err
}

// challengeAttempt owns a committed transaction. Call before the verification
// transaction so a failed OTP/signature cannot roll back durable attempt counts.
func (s *Service) challengeAttempt(ctx context.Context, id, purpose, binding, sessionHash string) (database.Row, error) {
	var row database.Row
	err := s.db.Tx(ctx, func(ctx context.Context) error {
		var err error
		row, err = s.db.One(ctx, "SELECT * FROM auth_challenges WHERE id=?", id)
		if err != nil {
			return err
		}
		if row == nil || row.String("purpose") != purpose || row.String("binding_hash") != cryptox.SHA256(binding) || row.String("session_hash") != sessionHash || row.String("expires_at") <= s.now() || row.String("consumed_at") != "" || row.Int("attempts") >= 5 {
			return failure(400, "CHALLENGE_INVALID", "验证已过期或不可用，请重新开始")
		}
		_, err = s.db.Exec(ctx, "UPDATE auth_challenges SET attempts=attempts+1 WHERE id=?", id)
		return err
	})
	return row, err
}
func (s *Service) consumeChallenge(ctx context.Context, row database.Row) error {
	current, err := s.db.One(ctx, "SELECT * FROM auth_challenges WHERE id=?", row.String("id"))
	if err != nil {
		return err
	}
	if current == nil || current.String("consumed_at") != "" || current.String("expires_at") <= s.now() {
		return failure(400, "CHALLENGE_INVALID", "验证已过期或已使用")
	}
	if id := row.String("account_id"); id != "" {
		account, err := s.db.One(ctx, "SELECT a.username,p.status,p.security_version FROM account_profiles p JOIN account_ids a ON a.id=p.account_id JOIN admins u ON u.username=a.username WHERE p.account_id=?", id)
		if err != nil {
			return err
		}
		if account == nil || account.String("status") != "active" || account.Int("security_version") != row.Int("security_version") {
			return failure(400, "CHALLENGE_INVALID", "账号状态已改变，请重新登录")
		}
		if _, err = s.ResolveActor(ctx, account.String("username")); err != nil {
			return err
		}
	}
	result, err := s.db.Exec(ctx, "UPDATE auth_challenges SET consumed_at=? WHERE id=? AND consumed_at IS NULL", s.now(), row.String("id"))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return failure(400, "CHALLENGE_INVALID", "验证已使用")
	}
	return nil
}
func expected(row database.Row) (map[string]any, error) {
	var value map[string]any
	err := json.Unmarshal([]byte(row.String("expected")), &value)
	return value, err
}
func mapString(m map[string]any, key string) string { v, _ := m[key].(string); return v }

func (s *Service) consumeTOTP(ctx context.Context, id, code string) error {
	if !sixDigits.MatchString(code) {
		return failure(400, "AUTH_INVALID", "验证未通过，请检查后重试")
	}
	row, err := s.db.One(ctx, "SELECT * FROM account_totp WHERE account_id=?", id)
	if err != nil {
		return err
	}
	if row == nil {
		return failure(400, "AUTH_INVALID", "验证未通过，请检查后重试")
	}
	secret, err := s.openSecret(ctx, id, "totp", row.String("encrypted_secret"), row.String("key_id"))
	if err != nil {
		return err
	}
	result, err := cryptox.VerifyTOTP(secret, code, s.nowTime(), row.Int("last_accepted_step"))
	if err != nil || !result.Valid {
		return failure(400, "AUTH_INVALID", "验证未通过，请检查后重试")
	}
	updated, err := s.db.Exec(ctx, "UPDATE account_totp SET last_accepted_step=? WHERE account_id=? AND last_accepted_step<?", result.TimeStep, id, result.TimeStep)
	if err != nil {
		return err
	}
	n, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return failure(400, "AUTH_INVALID", "验证未通过，请检查后重试")
	}
	return nil
}
func (s *Service) consumeRecovery(ctx context.Context, id, code string) error {
	result, err := s.db.Exec(ctx, "UPDATE account_recovery_codes SET used_at=? WHERE account_id=? AND code_hash=? AND used_at IS NULL", s.now(), id, cryptox.RecoveryCodeHash(code))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return failure(400, "AUTH_INVALID", "验证未通过，请检查后重试")
	}
	return nil
}
func (s *Service) rotateRecovery(ctx context.Context, id string) ([]string, error) {
	if _, err := s.db.Exec(ctx, "DELETE FROM account_recovery_codes WHERE account_id=?", id); err != nil {
		return nil, err
	}
	codes := make([]string, 0, 10)
	for range 10 {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		plain := hex.EncodeToString(raw[:])
		code := strings.Join([]string{plain[:8], plain[8:16], plain[16:24], plain[24:]}, "-")
		if _, err := s.db.Exec(ctx, "INSERT INTO account_recovery_codes VALUES(?,?,NULL)", id, cryptox.RecoveryCodeHash(code)); err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	return codes, nil
}
func (s *Service) revokeSecurity(ctx context.Context, id string) error {
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"UPDATE account_profiles SET security_version=security_version+1 WHERE account_id=?", []any{id}},
		{"DELETE FROM sessions WHERE username IN (SELECT username FROM account_ids WHERE id=?)", []any{id}},
		{"UPDATE security_mail_jobs SET state='cancelled',body='',updated_at=? WHERE state='queued' AND event_id IN (SELECT id FROM auth_challenges WHERE account_id=?)", []any{s.now(), id}},
		{"DELETE FROM auth_challenges WHERE account_id=?", []any{id}},
	} {
		if _, err := s.db.Exec(ctx, statement.sql, statement.args...); err != nil {
			return err
		}
	}
	return nil
}

var eventTitles = map[string]string{"new_device_login": "从新的浏览器或网络登录", "failed_login_surge": "短时间内多次登录失败", "totp_enabled": "启用或更换动态口令", "totp_removed": "移除动态口令", "passkey_added": "添加通行密钥", "passkey_removed": "移除通行密钥", "recovery_codes_changed": "重新生成恢复码", "password_changed": "修改密码", "offline_account_recovery": "在服务器恢复登录方式", "restore_security_confirmed": "完成备份恢复后的安全检查"}

func (s *Service) RecordEvent(ctx context.Context, account, event, result, network, browser string) (string, error) {
	if result == "" {
		result = "success"
	}
	if network == "" {
		network = "direct"
	}
	if browser == "" {
		browser = "unknown"
	}
	id, err := database.NewID()
	if err != nil {
		return "", err
	}
	if _, err = s.db.Exec(ctx, "INSERT INTO security_events VALUES(?,?,?,?,?,?,?,NULL)", id, account, event, s.now(), network, browser, result); err != nil {
		return "", err
	}
	row, err := s.db.One(ctx, "SELECT verified_email FROM account_profiles WHERE account_id=?", account)
	if err != nil {
		return "", err
	}
	if email := row.String("verified_email"); email != "" && event != "email_verified" && event != "login_failed" && event != "login_success" {
		title := eventTitles[event]
		if title == "" {
			title = "账号安全设置已改变"
		}
		if _, err := s.enqueueMail(ctx, id, account, email, "SEdgeBlog 账号安全提醒", "您的账号发生安全活动："+title+"\n时间："+s.now()+"\n请登录工作台查看；如果不是您本人操作，请尽快更改登录方式。"); err != nil {
			return "", err
		}
	}
	return id, nil
}
func (s *Service) enqueueMail(ctx context.Context, eventID, account, to, subject, body string) (string, error) {
	state := "unavailable"
	if s.options.SMTPConfigured {
		state = "queued"
	}
	jobID, err := database.NewID()
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(ctx, "INSERT OR IGNORE INTO security_mail_jobs VALUES(?,?,?,?,?,?,?,?,?,NULL)", jobID, eventID, account, to, subject, body, state, s.now(), s.now())
	return state, err
}

// ResetAfterRestore preserves stored factors but invalidates sessions/recovery
// material and blocks public login until the offline owner recovery completes.
func (s *Service) ResetAfterRestore(ctx context.Context) error {
	return s.db.Tx(ctx, func(ctx context.Context) error {
		for _, q := range []string{"UPDATE security_state SET restore_locked=1 WHERE id=1", "UPDATE agent_grants SET revoked_at=COALESCE(revoked_at,CURRENT_TIMESTAMP)", "DELETE FROM agent_oauth_sessions", "DELETE FROM agent_oauth_consents", "UPDATE agent_plans SET state='revoked' WHERE state!='executed'", "DELETE FROM sessions", "DELETE FROM session_security", "DELETE FROM auth_challenges", "DELETE FROM account_recovery_codes", "UPDATE account_profiles SET security_version=security_version+1"} {
			if _, err := s.db.Exec(ctx, q); err != nil {
				return err
			}
		}
		_, err := s.db.Exec(ctx, "UPDATE security_mail_jobs SET state='cancelled',body='',updated_at=? WHERE state IN ('queued','sending')", s.now())
		return err
	})
}

// RotateEncryption reencrypts stored TOTP factors under the injected active key.
// Keyring replacement and retirement of old keys remain host responsibilities.
func (s *Service) RotateEncryption(ctx context.Context) error {
	return s.db.Tx(ctx, func(ctx context.Context) error {
		rows, err := s.db.Query(ctx, "SELECT * FROM account_totp")
		if err != nil {
			return err
		}
		for _, row := range rows {
			secret, err := s.openSecret(ctx, row.String("account_id"), "totp", row.String("encrypted_secret"), row.String("key_id"))
			if err != nil {
				return err
			}
			encrypted, err := s.seal(ctx, row.String("account_id"), "totp", secret)
			if err != nil {
				return err
			}
			if _, err = s.db.Exec(ctx, "UPDATE account_totp SET encrypted_secret=?,key_id=? WHERE account_id=?", encrypted["encrypted"], encrypted["keyId"], row.String("account_id")); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecoverAccount is an offline operation. The embedding CLI must require local
// owner access and stop the HTTP/worker instance before calling it; it is never
// registered as an HTTP route. A named active owner authorizes the exact target
// and factors, retaining Node's recovery semantics and audit trail.
func (s *Service) RecoverAccount(ctx context.Context, ownerUsername, targetUsername string, factors []string, confirmRestore bool) (map[string]any, error) {
	for _, factor := range factors {
		if factor != "totp" && factor != "passkeys" && factor != "recovery-codes" {
			return nil, failure(400, "RECOVERY_FACTOR_INVALID", "恢复因素只能为 totp、passkeys 或 recovery-codes")
		}
	}
	if len(factors) == 0 && !confirmRestore {
		return nil, failure(400, "RECOVERY_ACTION_REQUIRED", "请明确指定需要移除的因素，或确认备份恢复检查")
	}
	if targetUsername == "" {
		targetUsername = ownerUsername
	}
	var result map[string]any
	err := s.db.Tx(ctx, func(ctx context.Context) error {
		owner, err := s.db.One(ctx, "SELECT a.id,p.role,p.status FROM account_ids a JOIN account_profiles p ON p.account_id=a.id WHERE a.username=?", ownerUsername)
		if err != nil {
			return err
		}
		if owner == nil || owner.String("role") != "owner" || owner.String("status") != "active" {
			return failure(403, "OWNER_REQUIRED", "必须明确指定有效站点所有者账号")
		}
		account, err := s.db.One(ctx, "SELECT a.id FROM account_ids a JOIN admins u ON u.username=a.username WHERE a.username=?", targetUsername)
		if err != nil {
			return err
		}
		if account == nil {
			return failure(404, "NOT_FOUND", "要恢复的账号不存在")
		}
		id := account.String("id")
		remove := map[string]bool{}
		for _, factor := range factors {
			remove[factor] = true
		}
		for _, pair := range []struct{ factor, table string }{{"totp", "account_totp"}, {"passkeys", "account_passkeys"}} {
			if remove[pair.factor] {
				if _, err = s.db.Exec(ctx, "DELETE FROM "+pair.table+" WHERE account_id=?", id); err != nil {
					return err
				}
			}
		}
		if remove["recovery-codes"] || remove["totp"] {
			if _, err = s.db.Exec(ctx, "DELETE FROM account_recovery_codes WHERE account_id=?", id); err != nil {
				return err
			}
		}
		if err := s.revokeSecurity(ctx, id); err != nil {
			return err
		}
		if _, err = s.RecordEvent(ctx, id, "offline_account_recovery", "success", "local", "local"); err != nil {
			return err
		}
		if confirmRestore {
			if _, err = s.db.Exec(ctx, "UPDATE security_state SET restore_locked=0 WHERE id=1"); err != nil {
				return err
			}
			if _, err = s.RecordEvent(ctx, id, "restore_security_confirmed", "success", "local", "local"); err != nil {
				return err
			}
		}
		if factors == nil {
			factors = []string{}
		}
		result = map[string]any{"username": targetUsername, "owner": ownerUsername, "removed": factors, "restoreConfirmed": confirmRestore}
		return nil
	})
	return result, err
}

func (s *Service) RotateEncryptionForOwner(ctx context.Context, ownerUsername string) (int64, error) {
	var count int64
	err := s.db.Tx(ctx, func(ctx context.Context) error {
		owner, err := s.db.One(ctx, "SELECT a.id FROM account_ids a JOIN account_profiles p ON p.account_id=a.id WHERE a.username=? AND p.role='owner' AND p.status='active'", ownerUsername)
		if err != nil {
			return err
		}
		if owner == nil {
			return failure(403, "OWNER_REQUIRED", "必须明确指定有效站点所有者账号")
		}
		row, err := s.db.One(ctx, "SELECT count(*) n FROM account_totp")
		if err != nil {
			return err
		}
		count = row.Int("n")
		if err := s.RotateEncryption(ctx); err != nil {
			return err
		}
		_, err = s.RecordEvent(ctx, owner.String("id"), "encryption_key_rotated", "success", "local", "local")
		return err
	})
	return count, err
}

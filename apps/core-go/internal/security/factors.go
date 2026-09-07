package security

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

func (s *Service) registerFactors(mux *http.ServeMux) {
	s.route(mux, "GET /api/admin/security", true, s.overview)
	s.route(mux, "POST /api/admin/security/step-up", true, s.stepUp)
	s.route(mux, "POST /api/admin/security/totp/setup", true, s.setupTOTP)
	s.route(mux, "POST /api/admin/security/totp/confirm", true, s.confirmTOTP)
	s.route(mux, "DELETE /api/admin/security/totp", true, func(c *call) (any, error) {
		if err := c.origin(); err != nil {
			return nil, err
		}
		p, err := c.current()
		if err != nil {
			return nil, err
		}
		return c.transaction(func(c *call) (any, error) {
			if err := s.RequireStepUp(c.ctx, p); err != nil {
				return nil, err
			}
			if _, err := s.db.Exec(c.ctx, "DELETE FROM account_totp WHERE account_id=?", p.AccountID); err != nil {
				return nil, err
			}
			if _, err := s.db.Exec(c.ctx, "DELETE FROM account_recovery_codes WHERE account_id=?", p.AccountID); err != nil {
				return nil, err
			}
			if err := s.revokeSecurity(c.ctx, p.AccountID); err != nil {
				return nil, err
			}
			if _, err := s.RecordEvent(c.ctx, p.AccountID, "totp_removed", "", "", ""); err != nil {
				return nil, err
			}
			session, err := c.finish(p.Username, "password")
			return map[string]any{"session": session}, err
		})
	})
	s.route(mux, "POST /api/admin/security/recovery-codes/rotate", true, func(c *call) (any, error) {
		if err := c.origin(); err != nil {
			return nil, err
		}
		p, err := c.current()
		if err != nil {
			return nil, err
		}
		return c.transaction(func(c *call) (any, error) {
			if err := s.RequireStepUp(c.ctx, p); err != nil {
				return nil, err
			}
			mfa, err := s.hasMFA(c.ctx, p.AccountID)
			if err != nil {
				return nil, err
			}
			if !mfa {
				return nil, failure(400, "TOTP_REQUIRED", "请先启用动态口令")
			}
			codes, err := s.rotateRecovery(c.ctx, p.AccountID)
			if err != nil {
				return nil, err
			}
			if err := s.revokeSecurity(c.ctx, p.AccountID); err != nil {
				return nil, err
			}
			if _, err := s.RecordEvent(c.ctx, p.AccountID, "recovery_codes_changed", "", "", ""); err != nil {
				return nil, err
			}
			session, err := c.finish(p.Username, p.AuthMethod)
			return map[string]any{"recoveryCodes": codes, "session": session}, err
		})
	})
	s.route(mux, "GET /api/admin/security/events", true, func(c *call) (any, error) {
		p, err := c.current()
		if err != nil {
			return nil, err
		}
		return s.db.Query(c.ctx, "SELECT e.id,e.event,e.occurred_at AS occurredAt,e.coarse_network AS network,e.browser_family AS browser,e.result,m.state AS mailState FROM security_events e LEFT JOIN security_mail_jobs m ON m.event_id=e.id WHERE e.account_id=? ORDER BY e.occurred_at DESC LIMIT 100", p.AccountID)
	})
	s.route(mux, "POST /api/admin/security/email/request", true, s.requestEmail)
	s.route(mux, "POST /api/admin/security/email/confirm", true, s.confirmEmail)
}

func (s *Service) overview(c *call) (any, error) {
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	keys, err := s.db.Query(c.ctx, "SELECT credential_id AS id,name,device_type AS deviceType,backed_up AS backedUp,created_at AS createdAt,last_used_at AS lastUsedAt FROM account_passkeys WHERE account_id=? ORDER BY created_at", p.AccountID)
	if err != nil {
		return nil, err
	}
	remaining, err := s.db.One(c.ctx, "SELECT count(*) AS n FROM account_recovery_codes WHERE account_id=? AND used_at IS NULL", p.AccountID)
	if err != nil {
		return nil, err
	}
	profile, err := s.db.One(c.ctx, "SELECT verified_email FROM account_profiles WHERE account_id=?", p.AccountID)
	if err != nil {
		return nil, err
	}
	verification, err := s.db.One(c.ctx, "SELECT c.id AS challengeId,c.expires_at AS expiresAt,m.state FROM auth_challenges c JOIN security_mail_jobs m ON m.event_id=c.id WHERE c.account_id=? AND c.session_hash=? AND c.purpose='verify-email' AND c.consumed_at IS NULL ORDER BY c.expires_at DESC LIMIT 1", p.AccountID, p.TokenHash)
	if err != nil {
		return nil, err
	}
	mfa, err := s.hasMFA(c.ctx, p.AccountID)
	if err != nil {
		return nil, err
	}
	strong, err := s.hasStrongFactor(c.ctx, p.AccountID)
	if err != nil {
		return nil, err
	}
	_, keyErr := s.keyring(c.ctx)
	return map[string]any{"totpEnabled": mfa, "keyAvailable": keyErr == nil, "passkeys": keys, "recoveryRemaining": remaining.Int("n"), "verifiedEmail": nilIfEmpty(profile.String("verified_email")), "smtpConfigured": s.options.SMTPConfigured, "emailVerification": verification, "recoveryRequired": p.AuthMethod == "recovery", "strongFactor": strong}, nil
}

func (s *Service) stepUp(c *call) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	b, err := c.body()
	if err != nil {
		return nil, err
	}
	if err := c.limit(p.AccountID); err != nil {
		return nil, err
	}
	method := mapString(b, "method")
	if method == "passkey-options" {
		return s.passkeyOptions(c, "stepup-passkey", p)
	}
	if method == "passkey" {
		return s.assertion(c, "stepup-passkey", b, p)
	}
	strong, err := s.hasStrongFactor(c.ctx, p.AccountID)
	if err != nil {
		return nil, err
	}
	if strong {
		code, err := textField(b, "code", 1, 2048)
		if err != nil {
			return nil, err
		}
		return c.transaction(func(c *call) (any, error) {
			if _, err := s.Recheck(c.ctx, p); err != nil {
				return nil, err
			}
			if err := s.consumeTOTP(c.ctx, p.AccountID, code); err != nil {
				return nil, err
			}
			_, err := s.db.Exec(c.ctx, "UPDATE session_security SET auth_method='totp',step_up_time=? WHERE token_hash=?", s.now(), p.TokenHash)
			return map[string]any{"verified": true}, err
		})
	}
	password, err := textField(b, "password", 1, 2048)
	if err != nil {
		return nil, err
	}
	row, err := s.db.One(c.ctx, "SELECT password_hash FROM admins WHERE username=?", p.Username)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, failure(401, "ACCOUNT_CHANGED", "账号已更新，请重新登录")
	}
	valid, err := s.verifyPassword(c.ctx, password, row.String("password_hash"))
	if err != nil {
		return nil, err
	}
	if !valid {
		return nil, failure(400, "AUTH_INVALID", "验证未通过")
	}
	return c.transaction(func(c *call) (any, error) {
		if _, err := s.Recheck(c.ctx, p); err != nil {
			return nil, err
		}
		fresh, err := s.db.One(c.ctx, "SELECT password_hash FROM admins WHERE username=?", p.Username)
		if err != nil {
			return nil, err
		}
		if fresh.String("password_hash") != row.String("password_hash") {
			return nil, failure(400, "AUTH_INVALID", "账号已更新")
		}
		if strong, err := s.hasStrongFactor(c.ctx, p.AccountID); err != nil {
			return nil, err
		} else if strong {
			return nil, failure(403, "STEP_UP_REQUIRED", "请先验证当前登录方式，再进行此操作")
		}
		_, err = s.db.Exec(c.ctx, "UPDATE session_security SET auth_method='password',step_up_time=? WHERE token_hash=?", s.now(), p.TokenHash)
		return map[string]any{"verified": true}, err
	})
}

func (s *Service) setupTOTP(c *call) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	if err := c.limit(p.AccountID); err != nil {
		return nil, err
	}
	var raw [20]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:])
	encrypted, err := s.seal(c.ctx, p.AccountID, "totp-pending", secret)
	if err != nil {
		return nil, err
	}
	return c.transaction(func(c *call) (any, error) {
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		binding, err := c.binding(true)
		if err != nil {
			return nil, err
		}
		ch, err := s.newChallenge(c.ctx, "totp-setup", p.AccountID, encrypted, binding, p.TokenHash)
		if err != nil {
			return nil, err
		}
		label := strings.ReplaceAll(url.QueryEscape(p.Username), "+", "%20")
		return map[string]any{"challengeId": ch.ChallengeID, "expiresAt": ch.ExpiresAt, "secret": secret, "uri": "otpauth://totp/SEdgeBlog:" + label + "?secret=" + secret + "&issuer=SEdgeBlog"}, nil
	})
}

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)

func (s *Service) confirmTOTP(c *call) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	b, err := c.body()
	if err != nil {
		return nil, err
	}
	id, err := textField(b, "challengeId", 1, 2048)
	if err != nil {
		return nil, err
	}
	code, err := textField(b, "code", 6, 6)
	if err != nil {
		return nil, err
	}
	if !sixDigits.MatchString(code) {
		return nil, validation("code", "Invalid string: must match pattern /^[0-9]{6}$/")
	}
	binding, err := c.binding(false)
	if err != nil {
		return nil, err
	}
	row, err := s.challengeAttempt(c.ctx, id, "totp-setup", binding, p.TokenHash)
	if err != nil {
		return nil, err
	}
	if err := c.limit(p.AccountID); err != nil {
		return nil, err
	}
	pending, err := expected(row)
	if err != nil {
		return nil, err
	}
	secret, err := s.openSecret(c.ctx, p.AccountID, "totp-pending", mapString(pending, "encrypted"), mapString(pending, "keyId"))
	if err != nil {
		return nil, err
	}
	verified, err := cryptox.VerifyTOTP(secret, code, s.nowTime(), -1)
	if err != nil || !verified.Valid {
		return nil, failure(400, "AUTH_INVALID", "动态口令不正确，请检查设备时间")
	}
	return c.transaction(func(c *call) (any, error) {
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		if err := s.consumeChallenge(c.ctx, row); err != nil {
			return nil, err
		}
		encrypted, err := s.seal(c.ctx, p.AccountID, "totp", secret)
		if err != nil {
			return nil, err
		}
		if _, err = s.db.Exec(c.ctx, "INSERT OR REPLACE INTO account_totp VALUES(?,?,?,?,?)", p.AccountID, encrypted["encrypted"], encrypted["keyId"], verified.TimeStep, s.now()); err != nil {
			return nil, err
		}
		codes, err := s.rotateRecovery(c.ctx, p.AccountID)
		if err != nil {
			return nil, err
		}
		if err := s.revokeSecurity(c.ctx, p.AccountID); err != nil {
			return nil, err
		}
		if _, err := s.RecordEvent(c.ctx, p.AccountID, "totp_enabled", "", "", ""); err != nil {
			return nil, err
		}
		session, err := c.finish(p.Username, "totp")
		return map[string]any{"recoveryCodes": codes, "session": session}, err
	})
}

// Same practical email grammar as Zod; the two lookaheads are checked explicitly.
var emailPattern = regexp.MustCompile(`^[A-Za-z0-9_'+.\-]*[A-Za-z0-9_+\-]@([A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)

func (s *Service) requestEmail(c *call) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	if err := c.limit(p.AccountID + ":email"); err != nil {
		return nil, err
	}
	b, err := c.body()
	if err != nil {
		return nil, err
	}
	email, err := textField(b, "email", 1, 254)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(email, ".") || strings.Contains(email, "..") || !emailPattern.MatchString(email) {
		return nil, validation("email", "Invalid email address")
	}
	if !s.options.SMTPConfigured {
		return nil, failure(503, "SMTP_UNAVAILABLE", "邮件服务尚未配置，请联系站点所有者；安全记录仍可在此查看")
	}
	return c.transaction(func(c *call) (any, error) {
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		code := hex.EncodeToString(raw[:])
		binding, err := c.binding(true)
		if err != nil {
			return nil, err
		}
		ch, err := s.newChallenge(c.ctx, "verify-email", p.AccountID, map[string]any{"email": email, "codeHash": cryptox.SHA256(code)}, binding, p.TokenHash)
		if err != nil {
			return nil, err
		}
		state, err := s.enqueueMail(c.ctx, ch.ChallengeID, p.AccountID, email, "验证 SEdgeBlog 安全邮箱", "请在工作台输入此一次性验证码："+code+"\n验证码将在 5 分钟后过期。")
		return map[string]any{"challengeId": ch.ChallengeID, "expiresAt": ch.ExpiresAt, "state": state}, err
	})
}
func (s *Service) confirmEmail(c *call) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	p, err := c.current()
	if err != nil {
		return nil, err
	}
	b, err := c.body()
	if err != nil {
		return nil, err
	}
	if err := s.RequireStepUp(c.ctx, p); err != nil {
		return nil, err
	}
	id, err := textField(b, "challengeId", 1, 2048)
	if err != nil {
		return nil, err
	}
	code, err := textField(b, "code", 1, 2048)
	if err != nil {
		return nil, err
	}
	binding, err := c.binding(false)
	if err != nil {
		return nil, err
	}
	row, err := s.challengeAttempt(c.ctx, id, "verify-email", binding, p.TokenHash)
	if err != nil {
		return nil, err
	}
	if err := c.limit(p.AccountID); err != nil {
		return nil, err
	}
	return c.transaction(func(c *call) (any, error) {
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		if err := s.consumeChallenge(c.ctx, row); err != nil {
			return nil, err
		}
		exp, err := expected(row)
		if err != nil {
			return nil, err
		}
		if !constantEqual(cryptox.SHA256(code), mapString(exp, "codeHash")) {
			return nil, failure(400, "AUTH_INVALID", "邮箱验证码不正确")
		}
		if _, err = s.db.Exec(c.ctx, "UPDATE account_profiles SET verified_email=? WHERE account_id=?", mapString(exp, "email"), p.AccountID); err != nil {
			return nil, err
		}
		_, err = s.RecordEvent(c.ctx, p.AccountID, "email_verified", "", "", "")
		return map[string]any{"verified": true}, err
	})
}

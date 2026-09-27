package security

import (
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

// dummyPasswordHash is a scrypt hash of a fixed probe string with the same
// parameters as stored credentials. No account can ever hold it, so verifying
// against it can only ever cost time, never authenticate.
const (
	dummyPassword     = "sedge-login-absent-account-probe-2f7c1d9b4e6a8035"
	dummyPasswordHash = "scrypt:9f3c1a77b20e4d5c8a9163f0d47be258:aaa3e9c72ad93654b07469a0b34402ed0ba5083a9fec97c0740b5c77acf4e1b860bf7b5b885b1a343574c041de413a46b913d40147eeb8d9726ebc9127c53944"
)

func (c *call) sessionCookie(token string, maxAge int) {
	c.cookies = append(c.cookies, &http.Cookie{Name: "sedge_session", Value: token, Path: "/", HttpOnly: true, Secure: c.s.options.SecureCookies, SameSite: http.SameSiteStrictMode, MaxAge: maxAge})
}
func (s *Service) registerAuthentication(mux *http.ServeMux) {
	s.route(mux, "POST /api/auth/login", false, s.login)
	s.route(mux, "POST /api/auth/mfa/verify", false, s.verifyMFA)
	s.route(mux, "POST /api/auth/logout", false, func(c *call) (any, error) {
		p, err := s.session(c.ctx, c.r)
		if err != nil {
			return nil, err
		}
		if p == nil || !constantEqual(c.r.Header.Get("X-CSRF-Token"), p.CSRFToken) {
			return nil, failure(403, "CSRF", "会话已过期，请重新登录")
		}
		if _, err := s.db.Exec(c.ctx, "DELETE FROM sessions WHERE token_hash=?", p.TokenHash); err != nil {
			return nil, err
		}
		c.sessionCookie("", -1)
		return map[string]any{"ok": true}, nil
	})
	s.route(mux, "GET /api/admin/session", true, func(c *call) (any, error) {
		p, err := c.current()
		if err != nil {
			return nil, err
		}
		return map[string]any{"username": p.Username, "csrfToken": p.CSRFToken, "accountId": p.AccountID, "role": p.Role}, nil
	})
}

func (s *Service) login(c *call) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	if err := s.assertReady(c.ctx); err != nil {
		return nil, err
	}
	b, err := c.body()
	if err != nil {
		return nil, err
	}
	username, err := textField(b, "username", 1, 100)
	if err != nil {
		return nil, err
	}
	password, err := textField(b, "password", 1, 2048)
	if err != nil {
		return nil, err
	}
	if err := c.limit(cryptox.SHA256(username)); err != nil {
		return nil, err
	}
	user, err := s.db.One(c.ctx, "SELECT password_hash FROM admins WHERE username=?", username)
	if err != nil {
		return nil, err
	}
	// One scrypt verification is always spent: an unknown username must not be
	// measurably cheaper than a wrong password, so the dummy hash below keeps
	// both paths on the same work. It is a fixed, never-assigned credential.
	encoded := dummyPasswordHash
	if user != nil {
		encoded = user.String("password_hash")
	}
	valid, err := s.verifyPassword(c.ctx, password, encoded)
	if err != nil {
		return nil, err
	}
	var initial *Principal
	var initialError error
	if valid && user != nil {
		initial, initialError = s.ResolveActor(c.ctx, username)
	}
	if !valid {
		if user != nil {
			id, e := s.db.One(c.ctx, "SELECT id FROM account_ids WHERE username=?", username)
			if e != nil {
				return nil, e
			}
			if id != nil {
				if err := c.failed(id.String("id")); err != nil {
					return nil, err
				}
			}
		}
		return nil, failure(401, "AUTH_INVALID", "用户名、密码或验证信息不正确")
	}
	if initial == nil {
		if e, ok := initialError.(*APIError); ok && e.Status == 503 {
			return nil, e
		}
		return nil, failure(401, "AUTH_INVALID", "用户名、密码或验证信息不正确")
	}
	return c.transaction(func(c *call) (any, error) {
		if err := s.assertReady(c.ctx); err != nil {
			return nil, err
		}
		fresh, err := s.db.One(c.ctx, "SELECT password_hash FROM admins WHERE username=?", username)
		if err != nil {
			return nil, err
		}
		if fresh == nil || fresh.String("password_hash") != user.String("password_hash") {
			return nil, failure(401, "AUTH_INVALID", "用户名、密码或验证信息不正确")
		}
		actor, err := s.ResolveActor(c.ctx, username)
		if err != nil {
			return nil, err
		}
		if actor.AccountID != initial.AccountID || actor.SecurityVersion != initial.SecurityVersion || actor.PermissionsVersion != initial.PermissionsVersion {
			return nil, failure(401, "AUTH_INVALID", "账号已更新，请重新登录")
		}
		mfa, err := s.hasMFA(c.ctx, actor.AccountID)
		if err != nil {
			return nil, err
		}
		if mfa {
			binding, err := c.binding(true)
			if err != nil {
				return nil, err
			}
			ch, err := s.newChallenge(c.ctx, "login-mfa", actor.AccountID, map[string]any{"passwordHash": cryptox.SHA256(user.String("password_hash"))}, binding, "")
			if err != nil {
				return nil, err
			}
			return map[string]any{"next": "totp", "challengeId": ch.ChallengeID, "expiresAt": ch.ExpiresAt}, nil
		}
		return c.finish(username, "password")
	})
}

func (s *Service) verifyMFA(c *call) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	if err := s.assertReady(c.ctx); err != nil {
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
	code, err := textField(b, "code", 1, 2048)
	if err != nil {
		return nil, err
	}
	recovery, err := boolField(b, "recovery", false)
	if err != nil {
		return nil, err
	}
	binding, err := c.binding(false)
	if err != nil {
		return nil, err
	}
	row, err := s.challengeAttempt(c.ctx, id, "login-mfa", binding, "")
	if err != nil {
		return nil, err
	}
	if err := c.limit(row.String("account_id")); err != nil {
		return nil, err
	}
	result, err := c.transaction(func(c *call) (any, error) {
		if err := s.assertReady(c.ctx); err != nil {
			return nil, err
		}
		if err := s.consumeChallenge(c.ctx, row); err != nil {
			return nil, err
		}
		username, err := s.accountUsername(c.ctx, row.String("account_id"))
		if err != nil {
			return nil, err
		}
		user, err := s.db.One(c.ctx, "SELECT password_hash FROM admins WHERE username=?", username)
		if err != nil {
			return nil, err
		}
		exp, err := expected(row)
		if err != nil {
			return nil, err
		}
		if user == nil || cryptox.SHA256(user.String("password_hash")) != mapString(exp, "passwordHash") {
			return nil, failure(400, "AUTH_INVALID", "请重新登录")
		}
		method := "totp"
		if recovery {
			method = "recovery"
			err = s.consumeRecovery(c.ctx, row.String("account_id"), code)
		} else {
			err = s.consumeTOTP(c.ctx, row.String("account_id"), code)
		}
		if err != nil {
			return nil, err
		}
		return c.finish(username, method)
	})
	if err != nil {
		if eventErr := c.failed(row.String("account_id")); eventErr != nil {
			return nil, eventErr
		}
	}
	return result, err
}

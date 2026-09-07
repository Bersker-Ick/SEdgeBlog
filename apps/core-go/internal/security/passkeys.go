package security

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

type webUser struct {
	id, name    string
	credentials []webauthn.Credential
}

func (u webUser) WebAuthnID() []byte                         { return []byte(u.id) }
func (u webUser) WebAuthnName() string                       { return u.name }
func (u webUser) WebAuthnDisplayName() string                { return "" }
func (u webUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }
func (s *Service) webauthn() (*webauthn.WebAuthn, error) {
	if err := s.authConfig(); err != nil {
		return nil, err
	}
	w, err := webauthn.New(&webauthn.Config{RPDisplayName: "SEdgeBlog", RPID: s.options.RPID, RPOrigins: s.options.Origins})
	if err != nil {
		return nil, failure(503, "AUTH_CONFIG_REQUIRED", "请站点所有者配置工作台登录域名")
	}
	return w, nil
}

// Includes the ML-DSA-44 algorithm currently advertised by the fixed Node
// WebCrypto/SimpleWebAuthn baseline. The Go 1.27 verifier supports it natively.
var credentialParameters = []protocol.CredentialParameter{
	{Type: protocol.PublicKeyCredentialType, Algorithm: -48},
	{Type: protocol.PublicKeyCredentialType, Algorithm: -8},
	{Type: protocol.PublicKeyCredentialType, Algorithm: -7},
	{Type: protocol.PublicKeyCredentialType, Algorithm: -257},
}

func keyFromRow(row database.Row) (webauthn.Credential, error) {
	id, err := base64.RawURLEncoding.DecodeString(row.String("credential_id"))
	if err != nil {
		return webauthn.Credential{}, err
	}
	var transports []protocol.AuthenticatorTransport
	if err := json.Unmarshal([]byte(row.String("transports")), &transports); err != nil {
		return webauthn.Credential{}, err
	}
	flags := protocol.AuthenticatorFlags(0x05)
	if row.String("device_type") == "multiDevice" {
		flags |= 0x08
	}
	if row.Bool("backed_up") {
		flags |= 0x10
	}
	return webauthn.Credential{ID: id, PublicKey: []byte(row.String("public_key")), Transport: transports, AttestationType: "none", AttestationFormat: "none", Flags: webauthn.NewCredentialFlags(flags), Authenticator: webauthn.Authenticator{SignCount: uint32(row.Int("counter"))}}, nil
}

func (s *Service) registerPasskeys(mux *http.ServeMux) {
	s.route(mux, "POST /api/auth/passkeys/options", false, func(c *call) (any, error) {
		if err := c.origin(); err != nil {
			return nil, err
		}
		if err := s.assertReady(c.ctx); err != nil {
			return nil, err
		}
		if err := c.limit(""); err != nil {
			return nil, err
		}
		return s.passkeyOptions(c, "login-passkey", nil)
	})
	s.route(mux, "POST /api/auth/passkeys/verify", false, func(c *call) (any, error) {
		b, err := c.body()
		if err != nil {
			return nil, err
		}
		return s.assertion(c, "login-passkey", b, nil)
	})
	s.route(mux, "POST /api/admin/security/passkeys/options", true, s.registrationOptions)
	s.route(mux, "POST /api/admin/security/passkeys/verify", true, s.registrationVerify)
	s.route(mux, "PATCH /api/admin/security/passkeys/{id}", true, func(c *call) (any, error) {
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
		raw, err := textField(b, "name", 0, 65536)
		if err != nil {
			return nil, err
		}
		b["name"] = trimJS(raw)
		name, err := textField(b, "name", 1, 80)
		if err != nil {
			return nil, err
		}
		return c.transaction(func(c *call) (any, error) {
			if _, err := s.Recheck(c.ctx, p); err != nil {
				return nil, err
			}
			result, err := s.db.Exec(c.ctx, "UPDATE account_passkeys SET name=? WHERE credential_id=? AND account_id=?", name, c.r.PathValue("id"), p.AccountID)
			if err != nil {
				return nil, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, failure(404, "NOT_FOUND", "通行密钥不存在")
			}
			return map[string]any{"updated": true}, nil
		})
	})
	s.route(mux, "DELETE /api/admin/security/passkeys/{id}", true, func(c *call) (any, error) {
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
			result, err := s.db.Exec(c.ctx, "DELETE FROM account_passkeys WHERE credential_id=? AND account_id=?", c.r.PathValue("id"), p.AccountID)
			if err != nil {
				return nil, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, failure(404, "NOT_FOUND", "通行密钥不存在")
			}
			if err := s.revokeSecurity(c.ctx, p.AccountID); err != nil {
				return nil, err
			}
			if _, err := s.RecordEvent(c.ctx, p.AccountID, "passkey_removed", "", "", ""); err != nil {
				return nil, err
			}
			session, err := c.finish(p.Username, p.AuthMethod)
			return map[string]any{"session": session}, err
		})
	})
}

func (s *Service) passkeyOptions(c *call, purpose string, p *Principal) (any, error) {
	if _, err := s.webauthn(); err != nil {
		return nil, err
	}
	challengeValue, err := cryptox.RandomToken(32)
	if err != nil {
		return nil, err
	}
	options := map[string]any{"rpId": s.options.RPID, "challenge": challengeValue, "timeout": 60000, "userVerification": "required"}
	account, sessionHash := "", ""
	if p != nil {
		if _, err := s.Recheck(c.ctx, p); err != nil {
			return nil, err
		}
		account, sessionHash = p.AccountID, p.TokenHash
		keys, err := s.db.Query(c.ctx, "SELECT credential_id,transports FROM account_passkeys WHERE account_id=?", p.AccountID)
		if err != nil {
			return nil, err
		}
		allowed := make([]any, 0, len(keys))
		for _, key := range keys {
			var transports []string
			if err := json.Unmarshal([]byte(key.String("transports")), &transports); err != nil {
				return nil, err
			}
			allowed = append(allowed, map[string]any{"id": key.String("credential_id"), "type": "public-key", "transports": transports})
		}
		options["allowCredentials"] = allowed
	}
	return c.transaction(func(c *call) (any, error) {
		if p != nil {
			if _, err := s.Recheck(c.ctx, p); err != nil {
				return nil, err
			}
		}
		binding, err := c.binding(true)
		if err != nil {
			return nil, err
		}
		ch, err := s.newChallenge(c.ctx, purpose, account, map[string]any{"challenge": challengeValue}, binding, sessionHash)
		return map[string]any{"options": options, "challengeId": ch.ChallengeID, "expiresAt": ch.ExpiresAt}, err
	})
}

func (s *Service) assertion(c *call, purpose string, b map[string]any, p *Principal) (any, error) {
	if err := c.origin(); err != nil {
		return nil, err
	}
	if err := s.assertReady(c.ctx); err != nil {
		return nil, err
	}
	if p != nil {
		if _, err := s.Recheck(c.ctx, p); err != nil {
			return nil, err
		}
	}
	id, err := textField(b, "challengeId", 1, 2048)
	if err != nil {
		return nil, err
	}
	binding, err := c.binding(false)
	if err != nil {
		return nil, err
	}
	sessionHash := ""
	if p != nil {
		sessionHash = p.TokenHash
	}
	row, err := s.challengeAttempt(c.ctx, id, purpose, binding, sessionHash)
	if err != nil {
		return nil, err
	}
	exp, err := expected(row)
	if err != nil {
		return nil, err
	}
	response, ok := b["response"].(map[string]any)
	if !ok {
		return nil, validation("response", "Invalid input: expected object")
	}
	credentialID, err := textField(response, "id", 1, 2048)
	if err != nil {
		return nil, err
	}
	key, err := s.db.One(c.ctx, "SELECT * FROM account_passkeys WHERE credential_id=?", credentialID)
	if err != nil {
		return nil, err
	}
	if key == nil || (row.String("account_id") != "" && key.String("account_id") != row.String("account_id")) {
		return nil, failure(400, "AUTH_INVALID", "验证未通过，请重新开始")
	}
	if err := c.limit(key.String("account_id")); err != nil {
		return nil, err
	}
	username, err := s.accountUsername(c.ctx, key.String("account_id"))
	if err != nil {
		return nil, err
	}
	actor, err := s.ResolveActor(c.ctx, username)
	if err != nil {
		return nil, err
	}
	stored, err := keyFromRow(key)
	if err != nil {
		return nil, failure(400, "AUTH_INVALID", "验证未通过，请重新开始")
	}
	engine, err := s.webauthn()
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}
	parsed, verifyErr := protocol.ParseCredentialRequestResponseBytes(encoded)
	var verified *webauthn.Credential
	if verifyErr == nil {
		// Identity comes from the stored credential. ValidateLogin accepts the
		// optional userHandle used by older Node flows but verifies it if present.
		session := webauthn.SessionData{Challenge: mapString(exp, "challenge"), RelyingPartyID: s.options.RPID, UserID: []byte(actor.AccountID), UserVerification: protocol.VerificationRequired}
		verified, verifyErr = engine.ValidateLogin(webUser{id: actor.AccountID, name: actor.Username, credentials: []webauthn.Credential{stored}}, session, parsed)
	}
	if verifyErr != nil || verified == nil || verified.Authenticator.CloneWarning {
		if err := c.failed(actor.AccountID); err != nil {
			return nil, err
		}
		return nil, failure(400, "AUTH_INVALID", "验证未通过，请重新开始")
	}
	return c.transaction(func(c *call) (any, error) {
		if err := s.assertReady(c.ctx); err != nil {
			return nil, err
		}
		if p != nil {
			if _, err := s.Recheck(c.ctx, p); err != nil {
				return nil, err
			}
		}
		fresh, err := s.ResolveActor(c.ctx, actor.Username)
		if err != nil {
			return nil, err
		}
		latest, err := s.db.One(c.ctx, "SELECT * FROM account_passkeys WHERE credential_id=?", credentialID)
		if err != nil {
			return nil, err
		}
		if latest == nil || latest.String("account_id") != key.String("account_id") || latest.Int("counter") != key.Int("counter") || !bytes.Equal([]byte(latest.String("public_key")), stored.PublicKey) || fresh.AccountID != actor.AccountID || fresh.SecurityVersion != actor.SecurityVersion {
			return nil, failure(400, "AUTH_INVALID", "登录方式已改变，请重新开始")
		}
		if err := s.consumeChallenge(c.ctx, row); err != nil {
			return nil, err
		}
		backedUp := 0
		if verified.Flags.BackupState {
			backedUp = 1
		}
		if _, err = s.db.Exec(c.ctx, "UPDATE account_passkeys SET counter=?,backed_up=?,last_used_at=? WHERE credential_id=?", verified.Authenticator.SignCount, backedUp, s.now(), credentialID); err != nil {
			return nil, err
		}
		if p != nil {
			_, err = s.db.Exec(c.ctx, "UPDATE session_security SET auth_method='passkey',step_up_time=? WHERE token_hash=?", s.now(), p.TokenHash)
			return map[string]any{"verified": true}, err
		}
		return c.finish(actor.Username, "passkey")
	})
}

func (s *Service) registrationOptions(c *call) (any, error) {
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
	if _, err := s.webauthn(); err != nil {
		return nil, err
	}
	keys, err := s.db.Query(c.ctx, "SELECT credential_id FROM account_passkeys WHERE account_id=?", p.AccountID)
	if err != nil {
		return nil, err
	}
	if len(keys) >= 20 {
		return nil, failure(400, "PASSKEY_LIMIT", "最多保留 20 个通行密钥")
	}
	challengeValue, err := cryptox.RandomToken(32)
	if err != nil {
		return nil, err
	}
	excluded := make([]any, 0, len(keys))
	for _, key := range keys {
		excluded = append(excluded, map[string]any{"id": key.String("credential_id"), "type": "public-key"})
	}
	options := map[string]any{"challenge": challengeValue, "rp": map[string]any{"name": "SEdgeBlog", "id": s.options.RPID}, "user": map[string]any{"id": base64.RawURLEncoding.EncodeToString([]byte(p.AccountID)), "name": p.Username, "displayName": ""}, "pubKeyCredParams": credentialParameters, "timeout": 60000, "attestation": "none", "excludeCredentials": excluded, "authenticatorSelection": map[string]any{"residentKey": "required", "userVerification": "required", "requireResidentKey": true}, "extensions": map[string]any{"credProps": true}, "hints": []any{}}
	return c.transaction(func(c *call) (any, error) {
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		binding, err := c.binding(true)
		if err != nil {
			return nil, err
		}
		ch, err := s.newChallenge(c.ctx, "register-passkey", p.AccountID, map[string]any{"challenge": challengeValue}, binding, p.TokenHash)
		return map[string]any{"options": options, "challengeId": ch.ChallengeID, "expiresAt": ch.ExpiresAt}, err
	})
}

func (s *Service) registrationVerify(c *call) (any, error) {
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
	name, err := textField(b, "name", 0, 65536)
	if err != nil {
		return nil, err
	}
	b["name"] = trimJS(name)
	name, err = textField(b, "name", 1, 80)
	if err != nil {
		return nil, err
	}
	id, err := textField(b, "challengeId", 1, 2048)
	if err != nil {
		return nil, err
	}
	binding, err := c.binding(false)
	if err != nil {
		return nil, err
	}
	row, err := s.challengeAttempt(c.ctx, id, "register-passkey", binding, p.TokenHash)
	if err != nil {
		return nil, err
	}
	if err := c.limit(p.AccountID); err != nil {
		return nil, err
	}
	exp, err := expected(row)
	if err != nil {
		return nil, err
	}
	engine, err := s.webauthn()
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(b["response"])
	if err != nil {
		return nil, err
	}
	parsed, verifyErr := protocol.ParseCredentialCreationResponseBytes(raw)
	var verified *webauthn.Credential
	if verifyErr == nil {
		session := webauthn.SessionData{Challenge: mapString(exp, "challenge"), RelyingPartyID: s.options.RPID, UserID: []byte(p.AccountID), UserVerification: protocol.VerificationRequired, CredParams: credentialParameters, Extensions: protocol.SessionExtensions{Requested: []string{protocol.ExtensionCredProps}}}
		verified, verifyErr = engine.CreateCredential(webUser{id: p.AccountID, name: p.Username}, session, parsed)
	}
	if verifyErr != nil || verified == nil {
		return nil, failure(400, "AUTH_INVALID", "通行密钥登记未通过，请重新开始")
	}
	return c.transaction(func(c *call) (any, error) {
		if err := s.RequireStepUp(c.ctx, p); err != nil {
			return nil, err
		}
		if err := s.consumeChallenge(c.ctx, row); err != nil {
			return nil, err
		}
		credentialID := base64.RawURLEncoding.EncodeToString(verified.ID)
		prior, err := s.db.One(c.ctx, "SELECT 1 FROM account_passkeys WHERE credential_id=?", credentialID)
		if err != nil {
			return nil, err
		}
		if prior != nil {
			return nil, failure(409, "PASSKEY_EXISTS", "此通行密钥已经登记")
		}
		count, err := s.db.One(c.ctx, "SELECT count(*) AS n FROM account_passkeys WHERE account_id=?", p.AccountID)
		if err != nil {
			return nil, err
		}
		if count.Int("n") >= 20 {
			return nil, failure(400, "PASSKEY_LIMIT", "最多保留 20 个通行密钥")
		}
		transports := verified.Transport
		if transports == nil {
			transports = []protocol.AuthenticatorTransport{}
		}
		encoded, err := json.Marshal(transports)
		if err != nil {
			return nil, err
		}
		device := "singleDevice"
		if verified.Flags.BackupEligible {
			device = "multiDevice"
		}
		backedUp := 0
		if verified.Flags.BackupState {
			backedUp = 1
		}
		if _, err = s.db.Exec(c.ctx, "INSERT INTO account_passkeys VALUES(?,?,?,?,?,?,?,?,?,NULL)", credentialID, p.AccountID, verified.PublicKey, verified.Authenticator.SignCount, string(encoded), device, backedUp, name, s.now()); err != nil {
			return nil, err
		}
		if err := s.revokeSecurity(c.ctx, p.AccountID); err != nil {
			return nil, err
		}
		if _, err := s.RecordEvent(c.ctx, p.AccountID, "passkey_added", "", "", ""); err != nil {
			return nil, err
		}
		session, err := c.finish(p.Username, "passkey")
		return map[string]any{"session": session}, err
	})
}

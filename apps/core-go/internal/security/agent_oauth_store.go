package security

import (
	"context"
	"encoding/json"
	"github.com/ory/fosite"
	"time"
)

// oauthStore persists Fosite requests. No access or refresh token plaintext is stored.
// Host token/consent handlers wrap Fosite's whole exchange in a SQLite transaction.
type oauthStore struct {
	s       *Service
	clients map[string]*fosite.DefaultClient
}

func (o *oauthStore) GetClient(ctx context.Context, id string) (fosite.Client, error) {
	c, ok := o.clients[id]
	if !ok {
		return nil, fosite.ErrNotFound
	}
	copy := *c
	copy.Scopes = []string{}
	for name := range o.s.agentOperations {
		copy.Scopes = append(copy.Scopes, name)
	}
	return &copy, nil
}
func (o *oauthStore) ClientAssertionJWTValid(context.Context, string) error {
	return fosite.ErrRequestUnauthorized
}
func (o *oauthStore) SetClientAssertionJWT(context.Context, string, time.Time) error {
	return fosite.ErrRequestUnauthorized
}
func (o *oauthStore) put(ctx context.Context, kind, sig string, r fosite.Requester) error {
	// Sanitize request form before durable storage: token/verifier/client secrets never persist.
	clean := fosite.NewRequest()
	clean.ID = r.GetID()
	clean.RequestedAt = r.GetRequestedAt()
	clean.Client = r.GetClient()
	clean.RequestedScope = r.GetRequestedScopes()
	clean.GrantedScope = r.GetGrantedScopes()
	clean.Session = r.GetSession()
	clean.RequestedAudience = r.GetRequestedAudience()
	clean.GrantedAudience = r.GetGrantedAudience()
	for _, key := range []string{"client_id", "redirect_uri", "response_type", "scope", "resource", "code_challenge", "code_challenge_method"} {
		if values := r.GetRequestForm()[key]; values != nil {
			clean.Form[key] = append([]string(nil), values...)
		}
	}
	payload, e := json.Marshal(clean)
	if e != nil {
		return e
	}
	_, e = o.s.db.Exec(ctx, "INSERT INTO agent_oauth_sessions(signature,kind,request_id,payload,active) VALUES(?,?,?,?,1)", kind+":"+sig, kind, r.GetID(), string(payload))
	return e
}
func (o *oauthStore) get(ctx context.Context, kind, sig string) (fosite.Requester, error) {
	row, e := o.s.db.One(ctx, "SELECT payload,active FROM agent_oauth_sessions WHERE signature=? AND kind=?", kind+":"+sig, kind)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, fosite.ErrNotFound
	}
	r := fosite.NewRequest()
	r.Session = &fosite.DefaultSession{}
	if e = json.Unmarshal([]byte(row.String("payload")), r); e != nil {
		return nil, e
	}
	client, e := o.GetClient(ctx, r.Client.GetID())
	if e != nil {
		return nil, e
	}
	r.Client = client
	if !row.Bool("active") {
		if kind == "code" {
			return r, fosite.ErrInvalidatedAuthorizeCode
		}
		return r, fosite.ErrInactiveToken
	}
	return r, nil
}
func (o *oauthStore) del(ctx context.Context, kind, sig string) error {
	_, e := o.s.db.Exec(ctx, "DELETE FROM agent_oauth_sessions WHERE signature=? AND kind=?", kind+":"+sig, kind)
	return e
}
func (o *oauthStore) invalidate(ctx context.Context, kind, sig string) error {
	result, e := o.s.db.Exec(ctx, "UPDATE agent_oauth_sessions SET active=0 WHERE signature=? AND kind=? AND active=1", kind+":"+sig, kind)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e == nil && n == 0 {
		return fosite.ErrNotFound
	}
	return e
}
func (o *oauthStore) CreateAuthorizeCodeSession(c context.Context, s string, r fosite.Requester) error {
	return o.put(c, "code", s, r)
}
func (o *oauthStore) GetAuthorizeCodeSession(c context.Context, s string, _ fosite.Session) (fosite.Requester, error) {
	return o.get(c, "code", s)
}
func (o *oauthStore) InvalidateAuthorizeCodeSession(c context.Context, s string) error {
	return o.invalidate(c, "code", s)
}
func (o *oauthStore) CreatePKCERequestSession(c context.Context, s string, r fosite.Requester) error {
	return o.put(c, "pkce", s, r)
}
func (o *oauthStore) GetPKCERequestSession(c context.Context, s string, _ fosite.Session) (fosite.Requester, error) {
	return o.get(c, "pkce", s)
}
func (o *oauthStore) DeletePKCERequestSession(c context.Context, s string) error {
	return o.del(c, "pkce", s)
}
func (o *oauthStore) CreateAccessTokenSession(c context.Context, s string, r fosite.Requester) error {
	return o.put(c, "access", s, r)
}
func (o *oauthStore) GetAccessTokenSession(c context.Context, s string, _ fosite.Session) (fosite.Requester, error) {
	return o.get(c, "access", s)
}
func (o *oauthStore) DeleteAccessTokenSession(c context.Context, s string) error {
	return o.del(c, "access", s)
}
func (o *oauthStore) CreateRefreshTokenSession(c context.Context, s, _ string, r fosite.Requester) error {
	return o.put(c, "refresh", s, r)
}
func (o *oauthStore) GetRefreshTokenSession(c context.Context, s string, _ fosite.Session) (fosite.Requester, error) {
	return o.get(c, "refresh", s)
}
func (o *oauthStore) DeleteRefreshTokenSession(c context.Context, s string) error {
	return o.del(c, "refresh", s)
}
func (o *oauthStore) RevokeRefreshToken(c context.Context, id string) error {
	_, e := o.s.db.Exec(c, "UPDATE agent_oauth_sessions SET active=0 WHERE kind='refresh' AND request_id=?", id)
	return e
}
func (o *oauthStore) RevokeAccessToken(c context.Context, id string) error {
	_, e := o.s.db.Exec(c, "UPDATE agent_oauth_sessions SET active=0 WHERE kind='access' AND request_id=?", id)
	return e
}
func (o *oauthStore) RotateRefreshToken(c context.Context, id, sig string) error {
	if e := o.invalidate(c, "refresh", sig); e != nil {
		return e
	}
	return o.RevokeAccessToken(c, id)
}

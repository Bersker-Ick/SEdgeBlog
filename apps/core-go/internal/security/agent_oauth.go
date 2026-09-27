package security

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/ory/fosite"
	"github.com/ory/fosite/compose"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type AgentOAuthClient struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	RedirectURIs []string `json:"redirectUris"`
}

func oauthURL(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && u.Host != "" && u.User == nil && u.Fragment == "" && u.RawQuery == "" && (u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")))
}
func (s *Service) registerAgentOAuth(mux *http.ServeMux) error {
	if len(s.options.AgentOAuthClients) == 0 {
		return nil
	}
	if !oauthURL(s.options.AgentIssuer) || !oauthURL(s.options.AgentResource) || strings.TrimSuffix(s.options.AgentIssuer, "/") != s.options.AgentIssuer || s.options.Keyring == nil {
		return errors.New("OAuth requires trusted issuer/resource and keyring")
	}
	issuerURL, _ := url.Parse(s.options.AgentIssuer)
	if issuerURL.Path != "" {
		return errors.New("OAuth issuer must be an origin")
	}
	ring, e := s.options.Keyring(context.Background())
	if e != nil {
		return errors.New("OAuth keyring unavailable")
	}
	key := ring.Keys[ring.Active]
	if len(key) < 32 {
		return errors.New("OAuth keyring requires 32 byte key")
	}
	instance, e := s.agentInstance(context.Background())
	if e != nil {
		return e
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("sedge-agent-oauth-v1:" + instance + ":" + s.options.AgentIssuer))
	secret := mac.Sum(nil)
	store := &oauthStore{s: s, clients: map[string]*fosite.DefaultClient{}}
	for _, client := range s.options.AgentOAuthClients {
		if client.ID == "" || client.Name == "" || len(client.RedirectURIs) == 0 || store.clients[client.ID] != nil {
			return errors.New("invalid OAuth client")
		}
		for _, redirect := range client.RedirectURIs {
			if !oauthURL(redirect) {
				return errors.New("invalid OAuth redirect URI")
			}
		}
		store.clients[client.ID] = &fosite.DefaultClient{ID: client.ID, Public: true, RedirectURIs: append([]string(nil), client.RedirectURIs...), GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}, Audience: []string{s.options.AgentResource}}
	}
	config := &fosite.Config{GlobalSecret: secret, AccessTokenLifespan: 10 * time.Minute, RefreshTokenLifespan: 30 * 24 * time.Hour, AuthorizeCodeLifespan: 2 * time.Minute, EnforcePKCE: true, EnforcePKCEForPublicClients: true, RefreshTokenScopes: []string{}, ScopeStrategy: fosite.ExactScopeStrategy}
	s.oauth = compose.Compose(config, store, compose.NewOAuth2HMACStrategy(config), compose.OAuth2AuthorizeExplicitFactory, compose.OAuth2RefreshTokenGrantFactory, compose.OAuth2PKCEFactory, compose.OAuth2TokenIntrospectionFactory)
	metadata := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		issuer := s.options.AgentIssuer
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/oauth/authorize", "token_endpoint": issuer + "/oauth/token", "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"}, "token_endpoint_auth_methods_supported": []string{"none"}, "code_challenge_methods_supported": []string{"S256"}, "authorization_response_iss_parameter_supported": true})
	}
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", metadata)
	resourceMetadata := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"resource": s.options.AgentResource, "authorization_servers": []string{s.options.AgentIssuer}, "bearer_methods_supported": []string{"header"}})
	}
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", resourceMetadata)
	resourceURL, _ := url.Parse(s.options.AgentResource)
	if resourceURL.Path != "" && resourceURL.Path != "/" {
		mux.HandleFunc("GET /.well-known/oauth-protected-resource"+resourceURL.Path, resourceMetadata)
	}
	mux.HandleFunc("GET /oauth/authorize", s.oauthAuthorize)
	mux.HandleFunc("POST /oauth/token", s.oauthToken)
	s.route(mux, "GET /api/admin/agent-consents/{id}", true, s.getAgentConsent)
	s.route(mux, "POST /api/admin/agent-consents/{id}", true, s.approveAgentConsent)
	return nil
}
func (s *Service) oauthCheckRequest(r *http.Request) error {
	if len(r.URL.RawQuery) > 16384 {
		return fosite.ErrInvalidRequest
	}
	q := r.URL.Query()
	if (q.Get("response_mode") != "" && q.Get("response_mode") != "query") || len(q["response_mode"]) > 1 || len(q["resource"]) != 1 || q.Get("resource") != s.options.AgentResource || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("response_type") != "code" || q.Get("scope") == "" {
		return fosite.ErrInvalidRequest
	}
	for _, key := range []string{"client_id", "redirect_uri", "response_type", "scope", "state", "code_challenge", "code_challenge_method"} {
		if len(q[key]) != 1 {
			return fosite.ErrInvalidRequest
		}
	}
	// Fosite allows loopback redirect port relaxation; this deployment intentionally requires exact preregistration.
	for _, client := range s.options.AgentOAuthClients {
		if client.ID == q.Get("client_id") {
			if !containsAgent(client.RedirectURIs, q.Get("redirect_uri")) {
				return fosite.ErrInvalidRequest
			}
			return nil
		}
	}
	return fosite.ErrInvalidClient
}
func (s *Service) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	if e := s.oauthCheckRequest(r); e != nil {
		WriteError(w, failure(400, "OAUTH_REQUEST_INVALID", "授权请求无效，请从客户端重新连接"))
		return
	}
	ar, e := s.oauth.NewAuthorizeRequest(r.Context(), r)
	if e != nil {
		s.oauth.WriteAuthorizeError(r.Context(), w, ar, e)
		return
	}
	p, e := s.Session(r)
	if e != nil {
		WriteError(w, e)
		return
	}
	if p == nil {
		http.Redirect(w, r, "/admin/ai?oauthAuthorize="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	if e = s.RateLimit(r.Context(), "agent:oauth-consent:"+p.AccountID, 20, 300); e != nil {
		WriteError(w, e)
		return
	}
	id, e := database.NewID()
	if e != nil {
		WriteError(w, e)
		return
	}
	e = s.db.Tx(r.Context(), func(ctx context.Context) error {
		if _, e := s.Recheck(ctx, p); e != nil {
			return e
		}
		_, e := s.db.Exec(ctx, "INSERT INTO agent_oauth_consents(id,account_id,session_hash,authorize_query,expires_at) VALUES(?,?,?,?,?)", id, p.AccountID, p.TokenHash, r.URL.RawQuery, s.stamp(s.nowTime().Add(10*time.Minute)))
		return e
	})
	if e != nil {
		WriteError(w, e)
		return
	}
	http.Redirect(w, r, "/admin/ai?consent="+url.QueryEscape(id), http.StatusSeeOther)
}
func (s *Service) consent(c *call) (database.Row, *Principal, error) {
	p, e := c.current()
	if e != nil {
		return nil, nil, e
	}
	row, e := s.db.One(c.ctx, "SELECT * FROM agent_oauth_consents WHERE id=?", c.r.PathValue("id"))
	if e != nil {
		return nil, nil, e
	}
	if row == nil || row.String("account_id") != p.AccountID || row.String("session_hash") != p.TokenHash || row.String("expires_at") <= s.now() || row.String("consumed_at") != "" {
		return nil, nil, failure(400, "AGENT_CONSENT_INVALID", "授权请求已过期，请从客户端重新连接")
	}
	return row, p, nil
}
func (s *Service) getAgentConsent(c *call) (any, error) {
	row, _, e := s.consent(c)
	if e != nil {
		return nil, e
	}
	q, e := url.ParseQuery(row.String("authorize_query"))
	if e != nil {
		return nil, e
	}
	name := ""
	for _, client := range s.options.AgentOAuthClients {
		if client.ID == q.Get("client_id") {
			name = client.Name
		}
	}
	return map[string]any{"id": row.String("id"), "client": map[string]any{"id": q.Get("client_id"), "name": name}, "requestedOperations": strings.Fields(q.Get("scope")), "redirectUri": q.Get("redirect_uri"), "resource": q.Get("resource"), "expiresAt": row.String("expires_at")}, nil
}
func (s *Service) approveAgentConsent(c *call) (any, error) {
	b, e := c.body("grantId")
	if e != nil {
		return nil, e
	}
	id, e := uuidField(b, "grantId")
	if e != nil {
		return nil, e
	}
	return c.transaction(func(c *call) (any, error) {
		row, p, e := s.consent(c)
		if e != nil {
			return nil, e
		}
		if e = s.RequireStepUp(c.ctx, p); e != nil {
			return nil, e
		}
		request, e := http.NewRequestWithContext(c.ctx, "GET", s.options.AgentIssuer+"/oauth/authorize?"+row.String("authorize_query"), nil)
		if e != nil {
			return nil, e
		}
		if e = s.oauthCheckRequest(request); e != nil {
			return nil, failure(400, "AGENT_CONSENT_INVALID", "授权请求已改变，请重新连接")
		}
		ar, e := s.oauth.NewAuthorizeRequest(c.ctx, request)
		if e != nil {
			return nil, failure(400, "AGENT_CONSENT_INVALID", "授权请求无效，请重新连接")
		}
		machine := *p
		machine.TokenHash = ""
		machine.AgentGrantID = id
		g, e := s.agentGrant(c.ctx, &machine)
		if e != nil {
			return nil, e
		}
		for _, scope := range ar.GetRequestedScopes() {
			if !containsAgent(g.Operations, scope) {
				return nil, failure(403, "AGENT_CONSENT_SCOPE", "所选授权未涵盖客户端请求的操作")
			}
			if e = s.AuthorizeAgentOperation(c.ctx, &machine, scope); e != nil {
				return nil, e
			}
			ar.GrantScope(scope)
		}
		ar.GrantAudience(s.options.AgentResource)
		session := &fosite.DefaultSession{Username: p.Username, Subject: id, Extra: map[string]any{"resource": s.options.AgentResource, "issuer": s.options.AgentIssuer, "accountId": p.AccountID}}
		response, e := s.oauth.NewAuthorizeResponse(c.ctx, ar, session)
		if e != nil {
			return nil, failure(400, "AGENT_CONSENT_INVALID", "无法完成授权，请重新连接")
		}
		target := *ar.GetRedirectURI()
		q := target.Query()
		for k, vs := range response.GetParameters() {
			q[k] = vs
		}
		q.Set("iss", s.options.AgentIssuer)
		target.RawQuery = q.Encode()
		_, e = s.db.Exec(c.ctx, "UPDATE agent_oauth_consents SET consumed_at=? WHERE id=? AND consumed_at IS NULL", s.now(), row.String("id"))
		if e != nil {
			return nil, e
		}
		if e = s.audit(c.ctx, "agent.oauth.consent", id); e != nil {
			return nil, e
		}
		return map[string]any{"redirectUrl": target.String()}, nil
	})
}
func (s *Service) oauthToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 65536)
	if e := r.ParseForm(); e != nil || len(r.PostForm["resource"]) != 1 || r.PostForm.Get("resource") != s.options.AgentResource {
		s.oauth.WriteAccessError(r.Context(), w, nil, fosite.ErrInvalidRequest)
		return
	}
	if e := s.RateLimit(r.Context(), "agent:oauth:"+s.network(r), 60, 300); e != nil {
		WriteError(w, e)
		return
	}
	var ar fosite.AccessRequester
	var response fosite.AccessResponder
	var exchangeError error
	e := s.db.Tx(r.Context(), func(ctx context.Context) error {
		var err error
		ar, err = s.oauth.NewAccessRequest(ctx, r, &fosite.DefaultSession{})
		if err != nil {
			exchangeError = err
			return nil
		}
		if _, err = s.oauthPrincipal(ctx, ar); err != nil {
			exchangeError = fosite.ErrInvalidGrant
			return nil
		}
		response, err = s.oauth.NewAccessResponse(ctx, ar)
		if err != nil {
			exchangeError = err
			return err
		}
		return nil
	})
	if e != nil && exchangeError == nil {
		WriteError(w, e)
		return
	}
	if exchangeError != nil {
		s.oauth.WriteAccessError(r.Context(), w, ar, exchangeError)
		return
	}
	s.oauth.WriteAccessResponse(r.Context(), w, ar, response)
}
func (s *Service) oauthPrincipal(ctx context.Context, r fosite.Requester) (*Principal, error) {
	session, ok := r.GetSession().(*fosite.DefaultSession)
	if !ok || session.Extra["resource"] != s.options.AgentResource || session.Extra["issuer"] != s.options.AgentIssuer {
		return nil, fosite.ErrInvalidGrant
	}
	p, e := s.ResolveActor(ctx, session.Username)
	if e != nil {
		return nil, e
	}
	if session.Extra["accountId"] != p.AccountID {
		return nil, fosite.ErrInvalidGrant
	}
	p.AgentGrantID = session.Subject
	p.AgentOAuthScopes = append([]string{}, r.GetGrantedScopes()...)
	p.AuthMethod = "agent_oauth"
	return s.Recheck(ctx, p)
}
func (s *Service) authenticateAgentOAuth(ctx context.Context, token string) (*Principal, error) {
	if s.oauth == nil {
		return nil, failure(401, "AGENT_AUTH_INVALID", "AI 访问凭据无效")
	}
	kind, r, e := s.oauth.IntrospectToken(ctx, token, fosite.AccessToken, &fosite.DefaultSession{})
	if e != nil || kind != fosite.AccessToken {
		return nil, failure(401, "AGENT_AUTH_INVALID", "AI 访问凭据无效或已过期")
	}
	return s.oauthPrincipal(ctx, r)
}

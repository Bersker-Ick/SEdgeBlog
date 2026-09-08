package security

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func agentFixture(t *testing.T, oauth bool) *securityFixture {
	return newFixture(t, func(o *Options) {
		if oauth {
			o.Now = time.Now
			o.AgentIssuer = "https://blog.example"
			o.AgentResource = "https://blog.example/api/agent/v1"
			o.AgentOAuthClients = []AgentOAuthClient{{ID: "synthetic-client", Name: "Synthetic desktop", RedirectURIs: []string{"http://127.0.0.1:8765/callback"}}}
		}
	}, func(_ *http.ServeMux, s *Service) {
		s.SetAgentOperations([]AgentOperationPermission{{Name: "content.read", Capability: "content.read", ReadOnly: true}, {Name: "content.save", Capability: "content.write"}, {Name: "settings.read", Capability: "settings.manage", ReadOnly: true}})
	})
}
func createTestGrant(t *testing.T, f *securityFixture, c *http.Client) (string, string, string) {
	t.Helper()
	login := f.login(c, "owner", testPassword)
	requireStatus(t, login, 200)
	csrf := login.data["csrfToken"].(string)
	body := map[string]any{"name": "Synthetic assistant", "operations": []string{"content.read", "content.save"}, "contentScope": "own", "contentIds": []string{}, "targetIds": []string{}, "storagePolicyIds": []string{}, "maxUploadBytes": 1024, "maxBatchItems": 5, "expiresAt": f.s.stamp(f.s.nowTime().Add(time.Hour))}
	requireCode(t, f.request(c, "POST", "/api/admin/agent-grants", body, ""), 403, "CSRF")
	result := f.request(c, "POST", "/api/admin/agent-grants", body, csrf)
	requireStatus(t, result, 201)
	return result.data["grant"].(map[string]any)["id"].(string), result.data["token"].(string), csrf
}
func authenticateTestToken(f *securityFixture, token string) (*Principal, error) {
	r := httptest.NewRequest("GET", "/api/agent/v1/context", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return f.s.AuthenticateAgent(r)
}
func TestAgentGrantInvalidUpdateScopeReturnsValidationWithoutCreatingGrant(t *testing.T) {
	f := agentFixture(t, false)
	client := f.client()
	login := f.login(client, "owner", testPassword)
	requireStatus(t, login, 200)
	body := map[string]any{"name": "Invalid update grant", "operations": []string{"content.read"}, "contentScope": "own", "expiresAt": f.s.stamp(f.s.nowTime().Add(time.Hour)), "updateScope": map[string]any{"sourceIds": []string{"source-a"}, "releaseKinds": []string{"system"}, "channels": []string{"stable"}, "maxDownloadBytes": 1024, "maxProbeBytes": 1024, "allowedRepairActions": []string{"restart-core"}}}
	result := f.request(client, "POST", "/api/admin/agent-grants", body, login.data["csrfToken"].(string))
	requireStatus(t, result, 400)
	row, err := f.db.One(t.Context(), "SELECT count(*) AS n FROM agent_grants")
	if err != nil || row.Int("n") != 0 {
		t.Fatalf("invalid grant persisted: %v", err)
	}
}
func TestAgentPATScopeRevocationAndSessionIsolation(t *testing.T) {
	f := agentFixture(t, false)
	client := f.client()
	id, token, csrf := createTestGrant(t, f, client)
	p, e := authenticateTestToken(f, token)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if p.TokenHash != "" || p.CSRFToken != "" {
		t.Fatal("machine simulated session")
	}
	if e = f.s.AuthorizeAgentOperation(ctx, p, "settings.read"); e == nil {
		t.Fatal("scope escaped")
	}
	if _, e = f.s.Authorize(ctx, p, "content.read", Resource{}); e == nil {
		t.Fatal("operation required")
	}
	p.AgentOperation = "content.read"
	if _, e = f.s.Authorize(ctx, p, "content.read", Resource{}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.Authorize(ctx, p, "content.read", Resource{ContentID: "unowned"}); e == nil {
		t.Fatal("ownership escaped")
	}
	p.StepUpTime = f.s.now()
	p.AuthMethod = "passkey"
	if e = f.s.RequireStepUp(ctx, p); e == nil {
		t.Fatal("forged stepup accepted")
	}
	p.AgentApprovalID = "unverified"
	if e = f.s.RequireStepUp(ctx, p); e == nil {
		t.Fatal("forged approval accepted")
	}
	req := httptest.NewRequest("GET", "/api/admin/session", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.s.Require(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("PAT accepted by browser route") })).ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	listed := f.request(client, "GET", "/api/admin/agent-grants", nil, "")
	encoded, _ := json.Marshal(listed.raw)
	if strings.Contains(string(encoded), token) || strings.Contains(string(encoded), "token_hash") {
		t.Fatal("secret listed")
	}
	requireStatus(t, f.request(client, "DELETE", "/api/admin/agent-grants/"+id, nil, csrf), 200)
	if _, e = authenticateTestToken(f, token); e == nil {
		t.Fatal("revoked token accepted")
	}
	if _, e = f.s.Recheck(ctx, p); e == nil {
		t.Fatal("captured principal survived revocation")
	}
}
func TestAgentPATAccountInstanceExpiryAndLimits(t *testing.T) {
	for _, change := range []string{"account", "instance", "expiry", "role"} {
		t.Run(change, func(t *testing.T) {
			f := agentFixture(t, false)
			_, token, _ := createTestGrant(t, f, f.client())
			p, e := authenticateTestToken(f, token)
			if e != nil {
				t.Fatal(e)
			}
			p.AgentOperation = "content.save"
			if ok, e := f.s.Can(context.Background(), p, "content.write", Resource{UploadBytes: 1025}); e != nil || ok {
				t.Fatal("upload limit ignored", e)
			}
			switch change {
			case "account":
				p.AccountID = "another"
			case "instance":
				f.exec("UPDATE ops_settings SET instance_id='another-instance'")
			case "expiry":
				f.clock.Add(3601)
			case "role":
				f.exec("UPDATE account_profiles SET role='author',permissions_version=permissions_version+1 WHERE account_id=?", p.AccountID)
			}
			if _, e = f.s.Recheck(context.Background(), p); e == nil {
				t.Fatal("changed boundary accepted")
			}
		})
	}
}
func oauthCode(t *testing.T, f *securityFixture, c *http.Client, id, csrf, verifier string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {"synthetic-client"}, "redirect_uri": {"http://127.0.0.1:8765/callback"}, "response_type": {"code"}, "scope": {"content.read"}, "state": {"synthetic-random-state-12345678"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {f.s.options.AgentResource}}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, e := c.Get(f.server.URL + "/oauth/authorize?" + q.Encode())
	if e != nil {
		t.Fatal(e)
	}
	response.Body.Close()
	if response.StatusCode != 303 {
		t.Fatal("authorize", response.StatusCode)
	}
	loc, e := url.Parse(response.Header.Get("Location"))
	if e != nil {
		t.Fatal(e)
	}
	consentID := loc.Query().Get("consent")
	if consentID == "" {
		t.Fatal("missing consent")
	}
	requireStatus(t, f.request(c, "GET", "/api/admin/agent-consents/"+consentID, nil, ""), 200)
	grant := f.request(c, "POST", "/api/admin/agent-consents/"+consentID, map[string]any{"grantId": id}, csrf)
	requireStatus(t, grant, 200)
	requireCode(t, f.request(c, "POST", "/api/admin/agent-consents/"+consentID, map[string]any{"grantId": id}, csrf), 400, "AGENT_CONSENT_INVALID")
	redirect, e := url.Parse(grant.data["redirectUrl"].(string))
	if e != nil {
		t.Fatal(e)
	}
	if redirect.Query().Get("iss") != f.s.options.AgentIssuer {
		t.Fatal("issuer missing")
	}
	return redirect.Query().Get("code")
}
func oauthExchange(t *testing.T, f *securityFixture, form url.Values) (int, map[string]any) {
	t.Helper()
	response, e := http.PostForm(f.server.URL+"/oauth/token", form)
	if e != nil {
		t.Fatal(e)
	}
	defer response.Body.Close()
	var body map[string]any
	if e = json.NewDecoder(response.Body).Decode(&body); e != nil {
		t.Fatal(e)
	}
	return response.StatusCode, body
}
func TestAgentOAuthPKCEPersistenceScopeRotationAndReplay(t *testing.T) {
	f := agentFixture(t, true)
	c := f.client()
	id, _, csrf := createTestGrant(t, f, c)
	verifier := strings.Repeat("a", 64)
	code := oauthCode(t, f, c, id, csrf, verifier)
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {"synthetic-client"}, "redirect_uri": {"http://127.0.0.1:8765/callback"}, "code": {code}, "code_verifier": {strings.Repeat("b", 64)}, "resource": {f.s.options.AgentResource}}
	status, _ := oauthExchange(t, f, form)
	if status == 200 {
		t.Fatal("wrong PKCE accepted")
	}
	code = oauthCode(t, f, c, id, csrf, verifier)
	form.Set("code", code)
	form.Set("code_verifier", verifier)
	status, body := oauthExchange(t, f, form)
	if status != 200 {
		t.Fatalf("exchange %d %#v", status, body)
	}
	access := body["access_token"].(string)
	refresh := body["refresh_token"].(string)
	p, e := authenticateTestToken(f, access)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.s.AuthorizeAgentOperation(context.Background(), p, "content.save"); e == nil {
		t.Fatal("OAuth scope expanded to PAT grant")
	}
	if e = f.s.AuthorizeAgentOperation(context.Background(), p, "content.read"); e != nil {
		t.Fatal(e)
	}
	// Reconstruct provider against persisted SQLite sessions and the same injected key.
	mux := http.NewServeMux()
	if e = f.s.registerAgentOAuth(mux); e != nil {
		t.Fatal(e)
	}
	if _, e = authenticateTestToken(f, access); e != nil {
		t.Fatal("restart lost token", e)
	}
	refreshForm := url.Values{"grant_type": {"refresh_token"}, "client_id": {"synthetic-client"}, "refresh_token": {refresh}, "resource": {f.s.options.AgentResource}}
	status, rotated := oauthExchange(t, f, refreshForm)
	if status != 200 {
		t.Fatalf("refresh %d %#v", status, rotated)
	}
	if rotated["refresh_token"] == refresh {
		t.Fatal("refresh not rotated")
	}
	if _, e = authenticateTestToken(f, access); e == nil {
		t.Fatal("old access survived rotation")
	}
	next := rotated["access_token"].(string)
	if _, e = authenticateTestToken(f, next); e != nil {
		t.Fatal(e)
	}
	status, _ = oauthExchange(t, f, refreshForm)
	if status == 200 {
		t.Fatal("refresh replay accepted")
	}
	if _, e = authenticateTestToken(f, next); e == nil {
		t.Fatal("refresh replay did not revoke family")
	}
	rows, e := f.db.Query(context.Background(), "SELECT payload FROM agent_oauth_sessions")
	if e != nil {
		t.Fatal(e)
	}
	for _, row := range rows {
		payload := row.String("payload")
		for _, secret := range []string{access, refresh, verifier, code} {
			if strings.Contains(payload, secret) {
				t.Fatal("OAuth secret persisted")
			}
		}
	}
}

func TestAgentOAuthRejectsResourceClientAndRevokedGrant(t *testing.T) {
	f := agentFixture(t, true)
	c := f.client()
	id, _, csrf := createTestGrant(t, f, c)
	verifier := strings.Repeat("z", 64)
	code := oauthCode(t, f, c, id, csrf, verifier)
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {"synthetic-client"}, "redirect_uri": {"http://127.0.0.1:8765/callback"}, "code": {code}, "code_verifier": {verifier}, "resource": {"https://other.example/api/agent/v1"}}
	status, _ := oauthExchange(t, f, form)
	if status == 200 {
		t.Fatal("wrong resource accepted")
	}
	form.Set("resource", f.s.options.AgentResource)
	form.Set("client_id", "another-client")
	status, _ = oauthExchange(t, f, form)
	if status == 200 {
		t.Fatal("wrong client accepted")
	}
	form.Set("client_id", "synthetic-client")
	form.Set("redirect_uri", "http://127.0.0.1:9999/callback")
	status, _ = oauthExchange(t, f, form)
	if status == 200 {
		t.Fatal("redirect port changed")
	}
	form.Set("redirect_uri", "http://127.0.0.1:8765/callback")
	status, body := oauthExchange(t, f, form)
	if status != 200 {
		t.Fatalf("valid exchange %d %#v", status, body)
	}
	access := body["access_token"].(string)
	refresh := body["refresh_token"].(string)
	requireStatus(t, f.request(c, "DELETE", "/api/admin/agent-grants/"+id, nil, csrf), 200)
	if _, e := authenticateTestToken(f, access); e == nil {
		t.Fatal("revoked OAuth accepted")
	}
	status, _ = oauthExchange(t, f, url.Values{"grant_type": {"refresh_token"}, "client_id": {"synthetic-client"}, "refresh_token": {refresh}, "resource": {f.s.options.AgentResource}})
	if status == 200 {
		t.Fatal("revoked grant refreshed")
	}
}

func TestAgentGrantBrowserStepUpAndCrossAccount(t *testing.T) {
	f := agentFixture(t, false)
	owner := f.client()
	id, _, csrf := createTestGrant(t, f, owner)
	f.clock.Add(301)
	requireCode(t, f.request(owner, "DELETE", "/api/admin/agent-grants/"+id, nil, csrf), 403, "STEP_UP_REQUIRED")
	login := f.login(owner, "owner", testPassword)
	requireStatus(t, login, 200)
	csrf = login.data["csrfToken"].(string)
	created := f.request(owner, "POST", "/api/admin/accounts", map[string]any{"username": "synthetic-author", "password": testPassword, "currentPassword": testPassword, "role": "author"}, csrf)
	requireStatus(t, created, 201)
	author := f.client()
	login = f.login(author, "synthetic-author", testPassword)
	requireStatus(t, login, 200)
	requireCode(t, f.request(author, "DELETE", "/api/admin/agent-grants/"+id, nil, login.data["csrfToken"].(string)), 404, "NOT_FOUND")
	listed := f.request(author, "GET", "/api/admin/agent-grants", nil, "")
	encoded, _ := json.Marshal(listed.raw)
	if strings.Contains(string(encoded), id) {
		t.Fatal("another account grant leaked")
	}
}

func TestAgentOAuthConsentCannotCrossBrowserSessions(t *testing.T) {
	f := agentFixture(t, true)
	owner := f.client()
	id, _, csrf := createTestGrant(t, f, owner)
	other := f.client()
	otherLogin := f.login(other, "owner", testPassword)
	requireStatus(t, otherLogin, 200)
	session := f.one("SELECT token_hash FROM sessions WHERE csrf=?", csrf)
	f.exec("INSERT INTO agent_oauth_consents(id,account_id,session_hash,authorize_query,expires_at) SELECT ?,id,?,?,? FROM account_ids WHERE username='owner'", "synthetic-consent", session.String("token_hash"), "client_id=synthetic-client", f.s.stamp(f.s.nowTime().Add(time.Hour)))
	requireCode(t, f.request(other, "GET", "/api/admin/agent-consents/synthetic-consent", nil, ""), 400, "AGENT_CONSENT_INVALID")
	requireCode(t, f.request(other, "POST", "/api/admin/agent-consents/synthetic-consent", map[string]any{"grantId": id}, otherLogin.data["csrfToken"].(string)), 400, "AGENT_CONSENT_INVALID")
}

func TestAgentJobRetainsDelegationAndRejectsRevocation(t *testing.T) {
	f := agentFixture(t, false)
	_, token, _ := createTestGrant(t, f, f.client())
	p, e := authenticateTestToken(f, token)
	if e != nil {
		t.Fatal(e)
	}
	p.AgentOperation = "content.read"
	p.AgentOAuthScopes = []string{"content.read"}
	ctx := context.Background()
	if e = f.s.BindAgentJob(ctx, p, "test", "job"); e != nil {
		t.Fatal(e)
	}
	browser, e := f.s.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	worker, e := f.s.RecheckAgentJob(ctx, browser, "test", "job")
	if e != nil {
		t.Fatal(e)
	}
	if worker.AgentGrantID != p.AgentGrantID || worker.TokenHash != "" || len(worker.AgentOAuthScopes) != 1 {
		t.Fatal("job lost machine identity")
	}
	if e = f.s.BindAgentJob(ctx, browser, "test", "job"); e != nil {
		t.Fatal(e)
	}
	f.exec("UPDATE agent_grants SET revoked_at=? WHERE id=?", f.s.now(), p.AgentGrantID)
	if _, e = f.s.RecheckAgentJob(ctx, browser, "test", "job"); e == nil {
		t.Fatal("revoked machine job converted to browser job")
	}
}

func TestAgentOAuthLoginContinuationAndExactRedirect(t *testing.T) {
	f := agentFixture(t, true)
	c := f.client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	sum := sha256.Sum256([]byte(strings.Repeat("v", 64)))
	q := url.Values{"client_id": {"synthetic-client"}, "redirect_uri": {"http://127.0.0.1:8765/callback"}, "response_type": {"code"}, "scope": {"content.read"}, "state": {"synthetic-state-123456789"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {f.s.options.AgentResource}}
	r, e := c.Get(f.server.URL + "/oauth/authorize?" + q.Encode())
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 303 {
		t.Fatal(r.StatusCode)
	}
	u, e := url.Parse(r.Header.Get("Location"))
	if e != nil || u.Path != "/admin/ai" || !strings.HasPrefix(u.Query().Get("oauthAuthorize"), "/oauth/authorize?") {
		t.Fatal("login continuation missing")
	}
	q.Set("redirect_uri", "http://127.0.0.1:9999/callback")
	r, e = c.Get(f.server.URL + "/oauth/authorize?" + q.Encode())
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 400 || r.Header.Get("Location") != "" {
		t.Fatal("unregistered redirect accepted")
	}
}

package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/aiclient"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mcpadapter/mcptest"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

const agentHTTPPassword = "synthetic-agent-integration-password"
const agentHTTPOrigin = "http://localhost"

type agentHTTPFixture struct {
	t                              *testing.T
	app                            *App
	server                         *httptest.Server
	browser                        *http.Client
	csrf, token, grantID, instance string
}
type agentHTTPResult struct {
	status int
	data   map[string]any
	body   map[string]any
	header http.Header
}

func newAgentHTTPFixture(t *testing.T) *agentHTTPFixture {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "agent-http.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	hash, e := cryptox.HashPassword(agentHTTPPassword)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(context.Background(), "INSERT INTO admins VALUES('owner',?)", hash); e != nil {
		t.Fatal(e)
	}
	key := bytes.Repeat([]byte{91}, 32)
	opts := Options{AllowedOrigins: []string{agentHTTPOrigin}, Security: security.Options{Origins: []string{agentHTTPOrigin}, RPID: "localhost", AgentIssuer: "http://localhost", AgentResource: "http://localhost/api/agent/v1", AgentOAuthClients: []security.AgentOAuthClient{{ID: "integration-client", Name: "Integration client", RedirectURIs: []string{"http://127.0.0.1:8765/callback"}}}, Keyring: func(context.Context) (security.Keyring, error) {
		return security.Keyring{Active: "synthetic", Keys: map[string][]byte{"synthetic": key}}, nil
	}}}
	app, e := New(db, opts)
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	jar, e := cookiejar.New(nil)
	if e != nil {
		t.Fatal(e)
	}
	f := &agentHTTPFixture{t: t, app: app, server: srv, browser: &http.Client{Jar: jar, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	login := f.mustRequest(f.browser, "POST", "/api/auth/login", map[string]any{"username": "owner", "password": agentHTTPPassword}, "", nil, 200)
	f.csrf = login.data["csrfToken"].(string)
	row, e := db.One(context.Background(), "SELECT instance_id FROM ops_settings WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	f.instance = row.String("instance_id")
	f.grantID, f.token = f.newGrant([]string{"context.get", "capabilities.list", "content.save", "content.search", "content.get", "reviews.submit", "reviews.list", "extensions.configure.plan", "plans.get", "plans.execute", "operations.get"}, "own", nil)
	return f
}
func (f *agentHTTPFixture) request(client *http.Client, method, path string, input any, token string, headers map[string]string) (agentHTTPResult, error) {
	var reader io.Reader
	if input != nil {
		encoded, e := json.Marshal(input)
		if e != nil {
			return agentHTTPResult{}, e
		}
		reader = bytes.NewReader(encoded)
	}
	r, e := http.NewRequest(method, f.server.URL+path, reader)
	if e != nil {
		return agentHTTPResult{}, e
	}
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-SEdge-Instance-ID", f.instance)
	}
	if client == f.browser {
		r.Header.Set("Origin", agentHTTPOrigin)
		if f.csrf != "" {
			r.Header.Set("X-CSRF-Token", f.csrf)
		}
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	res, e := client.Do(r)
	if e != nil {
		return agentHTTPResult{}, e
	}
	defer res.Body.Close()
	var raw map[string]any
	if e = json.NewDecoder(res.Body).Decode(&raw); e != nil {
		return agentHTTPResult{}, fmt.Errorf("response %d is not JSON", res.StatusCode)
	}
	data, _ := raw["data"].(map[string]any)
	return agentHTTPResult{res.StatusCode, data, raw, res.Header}, nil
}
func (f *agentHTTPFixture) mustRequest(c *http.Client, method, path string, input any, token string, h map[string]string, status int) agentHTTPResult {
	f.t.Helper()
	r, e := f.request(c, method, path, input, token, h)
	if e != nil {
		f.t.Fatal(e)
	}
	if r.status != status {
		f.t.Fatalf("%s %s status=%d want=%d error=%v", method, path, r.status, status, r.body["error"])
	}
	return r
}
func (f *agentHTTPFixture) newGrant(ops []string, scope string, ids []string) (string, string) {
	f.t.Helper()
	if ids == nil {
		ids = []string{}
	}
	r := f.mustRequest(f.browser, "POST", "/api/admin/agent-grants", map[string]any{"name": "Synthetic integration", "operations": ops, "contentScope": scope, "contentIds": ids, "targetIds": []string{}, "storagePolicyIds": []string{}, "maxUploadBytes": 1048576, "maxBatchItems": 20, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}, "", nil, 201)
	return r.data["grant"].(map[string]any)["id"].(string), r.data["token"].(string)
}
func (f *agentHTTPFixture) invoke(name string, input any, status int) agentHTTPResult {
	return f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/"+name, input, f.token, nil, status)
}
func (f *agentHTTPFixture) saveInput(op, path string) map[string]any {
	return map[string]any{"operationId": op, "content": map[string]any{"title": "Synthetic HTTP draft", "path": path, "body": "正文由集成测试创建，仅存于隔离数据库。", "format": "markdown", "kind": "post"}}
}
func (f *agentHTTPFixture) cliProfile(token, instance string) string {
	f.t.Helper()
	dir := f.t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, "credential"), []byte(token), 0600); e != nil {
		f.t.Fatal(e)
	}
	cfg := aiclient.Config{Profiles: map[string]aiclient.Profile{"default": {URL: f.server.URL, InstanceID: instance, CredentialFile: "credential"}}}
	raw, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "profile.json")
	if e := os.WriteFile(path, raw, 0600); e != nil {
		f.t.Fatal(e)
	}
	return path
}

type agentBearerTransport struct {
	base            http.RoundTripper
	token, instance string
}

func (t agentBearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.Header = r.Header.Clone()
	copy.Header.Set("Authorization", "Bearer "+t.token)
	copy.Header.Set("X-SEdge-Instance-ID", t.instance)
	return t.base.RoundTrip(copy)
}

func TestAgentHTTPMCPCLIWriteSearchGetSubmitAndConcurrentReplay(t *testing.T) {
	f := newAgentHTTPFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := &http.Client{Transport: agentBearerTransport{http.DefaultTransport, f.token, f.instance}, Timeout: 15 * time.Second}
	session, e := mcptest.ConnectHTTP(ctx, f.server.URL+"/mcp", client)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	saved, e := mcptest.Call(ctx, session, "sedge_save_draft", f.saveInput(database.MustID(), "/agent-mcp"))
	if e != nil {
		t.Fatal(e)
	}
	encoded, _ := json.Marshal(saved)
	var item map[string]any
	if e = json.Unmarshal(encoded, &item); e != nil {
		t.Fatal(e)
	}
	data, _ := item["data"].(map[string]any)
	id, _ := data["id"].(string)
	if id == "" {
		t.Fatal("MCP save omitted content id")
	}
	profile := f.cliProfile(f.token, f.instance)
	var out, stderr bytes.Buffer
	if e = aiclient.Run(ctx, []string{"ai", "--config", profile, "call", "content.search", "--input", "-"}, strings.NewReader(`{"query":"Synthetic"}`), &out, &stderr); e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(out.Bytes(), []byte(f.token)) || bytes.Contains(stderr.Bytes(), []byte(f.token)) {
		t.Fatal("CLI leaked credential")
	}
	var listed map[string]any
	if e = json.Unmarshal(out.Bytes(), &listed); e != nil {
		t.Fatal(e)
	}
	if listed["data"].(map[string]any)["total"] != float64(1) {
		t.Fatal("CLI search did not see MCP content")
	}
	got := f.invoke("content.get", map[string]any{"id": id, "includeBody": true}, 200)
	if got.data["content"].(map[string]any)["body"] != "正文由集成测试创建，仅存于隔离数据库。" {
		t.Fatal("get lost draft body")
	}
	submitted := f.invoke("reviews.submit", map[string]any{"operationId": database.MustID(), "id": id, "revision": 1}, 200)
	if submitted.data["state"] != "submitted" {
		t.Fatal("submit did not complete")
	}
	op := database.MustID()
	input := f.saveInput(op, "/agent-concurrent")
	results := make(chan agentHTTPResult, 6)
	errs := make(chan error, 6)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := f.request(f.server.Client(), "POST", "/api/agent/v1/operations/content.save", input, f.token, nil)
			if e != nil {
				errs <- e
			} else {
				results <- r
			}
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	for r := range results {
		if r.status != 200 && r.status != 409 {
			t.Fatalf("parallel save status %d error=%v", r.status, r.body["error"])
		}
	}
	replayed := f.invoke("content.save", input, 200)
	row, e := f.app.DB.One(ctx, "SELECT count(*) n FROM revisions WHERE content_id=?", replayed.data["id"])
	if e != nil || row.Int("n") != 1 {
		t.Fatal("same operation created duplicate revisions", e, row)
	}
	f.mustRequest(f.browser, "DELETE", "/api/admin/agent-grants/"+f.grantID, nil, "", nil, 200)
	if _, e = mcptest.Call(ctx, session, "sedge_get_content", map[string]any{"id": id, "includeBody": true}); e == nil {
		t.Fatal("established MCP session survived credential revocation")
	}
}

func TestAgentHTTPGrantScopeInstanceOriginCookieAndPlanBoundaries(t *testing.T) {
	f := newAgentHTTPFixture(t)
	first := f.invoke("content.save", f.saveInput(database.MustID(), "/allowed"), 200)
	second := f.invoke("content.save", f.saveInput(database.MustID(), "/hidden"), 200)
	_, limited := f.newGrant([]string{"content.search", "content.get", "operations.get", "plans.get", "plans.execute"}, "selected", []string{first.data["id"].(string)})
	f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/content.get", map[string]any{"id": second.data["id"], "includeBody": true}, limited, nil, 403)
	query := f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/content.search", map[string]any{}, limited, nil, 200)
	if query.data["total"] != float64(1) {
		t.Fatal("selected scope leaked query count")
	}
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/context", nil, f.token, map[string]string{"X-SEdge-Instance-ID": "different-instance"}, 409)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/context", nil, f.token, map[string]string{"Origin": "https://untrusted.invalid"}, 403)
	f.mustRequest(f.server.Client(), "GET", "/api/admin/session", nil, f.token, nil, 401)
	var out, stderr bytes.Buffer
	if e := aiclient.Run(context.Background(), []string{"ai", "--config", f.cliProfile(f.token, "wrong-instance"), "context"}, strings.NewReader(""), &out, &stderr); e == nil {
		t.Fatal("CLI accepted wrong instance")
	}
	if out.Len() != 0 {
		t.Fatal("failed CLI wrote success")
	}
	plugin, e := f.app.Extensions.Plugin(context.Background(), "feeds")
	if e != nil {
		t.Fatal(e)
	}
	plan := f.invoke("extensions.configure.plan", map[string]any{"operationId": database.MustID(), "id": "feeds", "update": map[string]any{"baseRevision": plugin.Revision, "enabled": true, "settings": map[string]any{}}}, 200)
	execute := func() map[string]any {
		return map[string]any{"operationId": database.MustID(), "planId": plan.data["id"], "digest": plan.data["digest"]}
	}
	f.invoke("plans.execute", execute(), 409)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/operations/"+database.MustID(), nil, limited, nil, 404)
	f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/plans.get", map[string]any{"id": plan.data["id"]}, limited, nil, 404)
	f.mustRequest(f.browser, "POST", "/api/admin/agent-plans/"+plan.data["id"].(string)+"/approve", map[string]any{"digest": plan.data["digest"]}, "", nil, 200)
	f.invoke("plans.execute", execute(), 200)
	after, e := f.app.Extensions.Plugin(context.Background(), "feeds")
	if e != nil || !after.Enabled {
		t.Fatal("approved plan did not apply", e)
	}
	f.invoke("plans.execute", execute(), 200)
	replay, e := f.app.Extensions.Plugin(context.Background(), "feeds")
	if e != nil || replay.Revision != after.Revision {
		t.Fatal("plan replay changed revision", e)
	}
	f.mustRequest(f.browser, "DELETE", "/api/admin/agent-grants/"+f.grantID, nil, "", nil, 200)
	f.invoke("plans.execute", execute(), 401)
}

func (f *agentHTTPFixture) oauthToken(scopes []string) string {
	f.t.Helper()
	verifier := strings.Repeat("p", 64)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {"integration-client"}, "redirect_uri": {"http://127.0.0.1:8765/callback"}, "response_type": {"code"}, "scope": {strings.Join(scopes, " ")}, "state": {"synthetic-http-oauth-state-123456"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {f.app.options.Security.AgentResource}}
	res, e := f.browser.Get(f.server.URL + "/oauth/authorize?" + q.Encode())
	if e != nil {
		f.t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != 303 {
		f.t.Fatal("OAuth authorize status", res.StatusCode)
	}
	u, e := url.Parse(res.Header.Get("Location"))
	if e != nil {
		f.t.Fatal(e)
	}
	id := u.Query().Get("consent")
	if id == "" {
		f.t.Fatal("missing OAuth consent")
	}
	consent := f.mustRequest(f.browser, "POST", "/api/admin/agent-consents/"+id, map[string]any{"grantId": f.grantID}, "", nil, 200)
	redirect, e := url.Parse(consent.data["redirectUrl"].(string))
	if e != nil {
		f.t.Fatal(e)
	}
	res, e = http.PostForm(f.server.URL+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {"integration-client"}, "redirect_uri": {"http://127.0.0.1:8765/callback"}, "code": {redirect.Query().Get("code")}, "code_verifier": {verifier}, "resource": {f.app.options.Security.AgentResource}})
	if e != nil {
		f.t.Fatal(e)
	}
	defer res.Body.Close()
	var token map[string]any
	if e = json.NewDecoder(res.Body).Decode(&token); e != nil {
		f.t.Fatal(e)
	}
	if res.StatusCode != 200 {
		f.t.Fatal("OAuth token exchange", res.StatusCode, token["error"])
	}
	v, _ := token["access_token"].(string)
	if v == "" {
		f.t.Fatal("OAuth access token missing")
	}
	return v
}
func TestAgentHTTPOAuthScopeCannotReadReceiptsPlansOrExecuteReplay(t *testing.T) {
	f := newAgentHTTPFixture(t)
	op := database.MustID()
	saved := f.invoke("content.save", f.saveInput(op, "/oauth-private-body"), 200)
	token := f.oauthToken([]string{"content.search", "operations.get", "plans.get", "plans.execute"})
	f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/content.search", map[string]any{}, token, nil, 200)
	f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/content.get", map[string]any{"id": saved.data["id"], "includeBody": true}, token, nil, 403)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/operations/"+op, nil, token, nil, 403)
	plugin, e := f.app.Extensions.Plugin(context.Background(), "feeds")
	if e != nil {
		t.Fatal(e)
	}
	plan := f.invoke("extensions.configure.plan", map[string]any{"operationId": database.MustID(), "id": "feeds", "update": map[string]any{"baseRevision": plugin.Revision, "enabled": true, "settings": map[string]any{}}}, 200)
	f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/plans.get", map[string]any{"id": plan.data["id"]}, token, nil, 403)
	f.mustRequest(f.browser, "POST", "/api/admin/agent-plans/"+plan.data["id"].(string)+"/approve", map[string]any{"digest": plan.data["digest"]}, "", nil, 200)
	executedID := database.MustID()
	executedInput := map[string]any{"operationId": executedID, "planId": plan.data["id"], "digest": plan.data["digest"]}
	f.invoke("plans.execute", executedInput, 200)
	f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/plans.execute", executedInput, token, nil, 403)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/operations/"+executedID, nil, token, nil, 403)
	f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/operations/plans.execute", map[string]any{"operationId": database.MustID(), "planId": plan.data["id"], "digest": plan.data["digest"]}, token, nil, 403)
}

package security

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

var capabilities = map[string]map[string]bool{
	"owner":  capSet("updates.read updates.prepare updates.manage diagnostics.read content.read content.write content.publish content.review content.override media.read media.write settings.manage storage.manage team.manage backup.manage analytics.read analytics.manage security.self template.read template.write comments.manage"),
	"admin":  capSet("diagnostics.read content.read content.write content.publish content.review content.override media.read media.write settings.manage storage.manage team.manage analytics.read analytics.manage security.self template.read template.write comments.manage"),
	"editor": capSet("content.read content.write content.publish content.review media.read media.write analytics.read security.self template.read template.write comments.manage"),
	"author": capSet("content.read content.write media.read media.write analytics.read security.self template.read template.write"),
}

func capSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, v := range strings.Fields(s) {
		m[v] = true
	}
	return m
}

// EnsureAccounts mirrors Node's first-account/legacy-account initialization.
// It never unlocks restored authentication or chooses an owner in maintenance.
func (s *Service) EnsureAccounts(ctx context.Context) error {
	return s.db.Tx(ctx, func(ctx context.Context) error {
		users, err := s.db.Query(ctx, "SELECT username FROM admins ORDER BY username")
		if err != nil {
			return err
		}
		state, err := s.db.One(ctx, "SELECT id FROM authorization_state WHERE id=1")
		if err != nil {
			return err
		}
		if state == nil && len(users) > 0 {
			maintenance := 0
			if len(users) > 1 {
				maintenance = 1
			}
			if _, err = s.db.Exec(ctx, "INSERT INTO authorization_state VALUES(1,?)", maintenance); err != nil {
				return err
			}
		}
		for _, user := range users {
			accountID, e := database.NewID()
			if e != nil {
				return e
			}
			if _, err = s.db.Exec(ctx, "INSERT OR IGNORE INTO account_ids VALUES(?,?)", user.String("username"), accountID); err != nil {
				return err
			}
			id, err := s.db.One(ctx, "SELECT id FROM account_ids WHERE username=?", user.String("username"))
			if err != nil {
				return err
			}
			role := "admin"
			if state == nil && len(users) == 1 {
				role = "owner"
			}
			if _, err = s.db.Exec(ctx, "INSERT OR IGNORE INTO account_profiles(account_id,role,created_at) VALUES(?,?,?)", id.String("id"), role, s.now()); err != nil {
				return err
			}
		}
		owner, err := s.db.One(ctx, "SELECT account_id FROM account_profiles WHERE role='owner' AND status='active' ORDER BY created_at LIMIT 1")
		if err != nil {
			return err
		}
		if owner != nil {
			if _, err = s.db.Exec(ctx, "INSERT OR IGNORE INTO content_ownership SELECT id,? FROM contents", owner.String("account_id")); err != nil {
				return err
			}
			if _, err = s.db.Exec(ctx, "INSERT OR IGNORE INTO media_ownership SELECT id,?,0 FROM media", owner.String("account_id")); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) ResolveActor(ctx context.Context, username string) (*Principal, error) {
	known, err := s.db.One(ctx, "SELECT 1 FROM account_ids a JOIN account_profiles p ON p.account_id=a.id WHERE a.username=?", username)
	if err != nil {
		return nil, err
	}
	if known == nil {
		if err := s.EnsureAccounts(ctx); err != nil {
			return nil, err
		}
	}
	state, err := s.db.One(ctx, "SELECT maintenance FROM authorization_state WHERE id=1")
	if err != nil {
		return nil, err
	}
	if state.Bool("maintenance") {
		return nil, failure(503, "OWNER_SELECTION_REQUIRED", "请先在服务器上指定站点所有者")
	}
	row, err := s.db.One(ctx, "SELECT a.id,p.* FROM admins u JOIN account_ids a ON a.username=u.username JOIN account_profiles p ON p.account_id=a.id WHERE u.username=?", username)
	if err != nil {
		return nil, err
	}
	if row == nil || row.String("status") != "active" {
		return nil, failure(401, "ACCOUNT_UNAVAILABLE", "账号已停用或已删除，请联系站点所有者")
	}
	return &Principal{AccountID: row.String("id"), Username: username, Role: row.String("role"), SecurityVersion: row.Int("security_version"), PermissionsVersion: row.Int("permissions_version")}, nil
}

func (s *Service) Session(r *http.Request) (*Principal, error) { return s.session(r.Context(), r) }
func (s *Service) session(ctx context.Context, r *http.Request) (*Principal, error) {
	token := cookie(r, "sedge_session")
	if token == "" || len(token) > 100 {
		return nil, nil
	}
	hash := cryptox.SHA256(token)
	row, err := s.db.One(ctx, "SELECT s.username,s.csrf,s.expires_at,x.* FROM sessions s JOIN session_security x ON x.token_hash=s.token_hash WHERE s.token_hash=?", hash)
	if err != nil {
		return nil, err
	}
	if row == nil || row.String("expires_at") <= s.now() {
		return nil, nil
	}
	actor, err := s.ResolveActor(ctx, row.String("username"))
	if err != nil {
		if _, ok := err.(*APIError); ok {
			return nil, nil
		}
		return nil, err
	}
	if actor.AccountID != row.String("account_id") || actor.SecurityVersion != row.Int("security_version") || actor.PermissionsVersion != row.Int("permissions_version") {
		return nil, nil
	}
	state, err := s.db.One(ctx, "SELECT restore_locked FROM security_state WHERE id=1")
	if err != nil {
		return nil, err
	}
	if state.Bool("restore_locked") {
		return nil, nil
	}
	actor.TokenHash = hash
	actor.CSRFToken = row.String("csrf")
	actor.AuthMethod = row.String("auth_method")
	actor.AuthTime = row.String("auth_time")
	actor.StepUpTime = row.String("step_up_time")
	return actor, nil
}

func (s *Service) Recheck(ctx context.Context, p *Principal) (*Principal, error) {
	if p == nil {
		return nil, failure(401, "AUTH_REQUIRED", "请先登录")
	}
	fresh, err := s.ResolveActor(ctx, p.Username)
	if err != nil {
		return nil, err
	}
	if fresh.AccountID != p.AccountID || fresh.SecurityVersion != p.SecurityVersion || fresh.PermissionsVersion != p.PermissionsVersion {
		return nil, failure(401, "ACCOUNT_CHANGED", "会话或权限已改变，请重新登录")
	}
	if p.TokenHash != "" {
		session, err := s.db.One(ctx, "SELECT 1 FROM sessions WHERE token_hash=? AND username=? AND expires_at>?", p.TokenHash, p.Username, s.now())
		if err != nil {
			return nil, err
		}
		if session == nil {
			return nil, failure(401, "ACCOUNT_CHANGED", "会话或权限已改变，请重新登录")
		}
	}
	state, err := s.db.One(ctx, "SELECT restore_locked FROM security_state WHERE id=1")
	if err != nil {
		return nil, err
	}
	if state.Bool("restore_locked") {
		return nil, failure(401, "ACCOUNT_CHANGED", "会话或权限已改变，请重新登录")
	}
	if p.AgentGrantID != "" {
		if _, err := s.agentGrant(ctx, p); err != nil {
			return nil, err
		}
		fresh.AgentGrantID = p.AgentGrantID
		fresh.AgentOperation = p.AgentOperation
		fresh.AgentApprovalID = p.AgentApprovalID
		if p.AgentOAuthScopes != nil {
			fresh.AgentOAuthScopes = append([]string{}, p.AgentOAuthScopes...)
		}
	}
	fresh.TokenHash = p.TokenHash
	fresh.CSRFToken = p.CSRFToken
	fresh.AuthMethod = p.AuthMethod
	fresh.AuthTime = p.AuthTime
	fresh.StepUpTime = p.StepUpTime
	return fresh, nil
}
func (s *Service) Can(ctx context.Context, p *Principal, action string, resource Resource) (bool, error) {
	if p == nil || !capabilities[p.Role][action] {
		return false, nil
	}
	if p.AgentGrantID != "" {
		ok, err := s.agentCan(ctx, p, action, resource)
		if err != nil || !ok {
			return ok, err
		}
	}
	if p.Role == "owner" || p.Role == "admin" {
		return true, nil
	}
	if p.Role == "author" && resource.ContentID != "" {
		owner, err := s.db.One(ctx, "SELECT 1 FROM content_ownership WHERE content_id=? AND account_id=?", resource.ContentID, p.AccountID)
		if err != nil {
			return false, err
		}
		if owner == nil {
			return false, nil
		}
	}
	if resource.MediaID != "" {
		owner, err := s.db.One(ctx, "SELECT account_id,shared FROM media_ownership WHERE media_id=?", resource.MediaID)
		if err != nil {
			return false, err
		}
		if owner == nil || (owner.String("account_id") != p.AccountID && !(action == "media.read" && owner.Bool("shared"))) {
			return false, nil
		}
	}
	return true, nil
}
func (s *Service) Authorize(ctx context.Context, p *Principal, action string, resource Resource) (*Principal, error) {
	fresh, err := s.Recheck(ctx, p)
	if err != nil {
		return nil, err
	}
	ok, err := s.Can(ctx, fresh, action, resource)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, failure(403, "FORBIDDEN", "当前账号无权执行此操作")
	}
	return fresh, nil
}
func (s *Service) OwnContent(ctx context.Context, id string, p *Principal) error {
	if _, err := s.db.Exec(ctx, "INSERT OR IGNORE INTO content_ownership VALUES(?,?)", id, p.AccountID); err != nil {
		return err
	}
	row, err := s.db.One(ctx, "SELECT revision FROM contents WHERE id=?", id)
	if err != nil {
		return err
	}
	if row != nil {
		_, err = s.db.Exec(ctx, "INSERT OR IGNORE INTO revision_audit VALUES(?,?,?,?)", id, row.Int("revision"), p.AccountID, s.now())
	}
	return err
}
func (s *Service) OwnMedia(ctx context.Context, id string, p *Principal) error {
	_, err := s.db.Exec(ctx, "INSERT OR IGNORE INTO media_ownership VALUES(?,?,0)", id, p.AccountID)
	return err
}

func (s *Service) RequireStepUp(ctx context.Context, p *Principal) error {
	actor, err := s.Recheck(ctx, p)
	if err != nil {
		return err
	}
	if p.AgentGrantID != "" {
		if err := s.AuthorizeAgentOperation(ctx, actor, actor.AgentOperation); err != nil {
			return err
		}
		if s.agentApprovalCheck == nil || p.AgentApprovalID == "" {
			return failure(403, "AGENT_APPROVAL_REQUIRED", "请由本人批准这次操作")
		}
		return s.agentApprovalCheck(ctx, actor)
	}
	fresh, err := s.db.One(ctx, "SELECT x.* FROM session_security x JOIN sessions s ON s.token_hash=x.token_hash WHERE x.token_hash=? AND s.expires_at>?", p.TokenHash, s.now())
	if err != nil {
		return err
	}
	if fresh == nil || actor.AccountID != fresh.String("account_id") || actor.SecurityVersion != fresh.Int("security_version") || actor.PermissionsVersion != fresh.Int("permissions_version") {
		return failure(401, "ACCOUNT_CHANGED", "账号已更新，请重新登录")
	}
	stamp, parseErr := time.Parse(time.RFC3339Nano, fresh.String("step_up_time"))
	strong, err := s.hasStrongFactor(ctx, actor.AccountID)
	if err != nil {
		return err
	}
	if parseErr != nil || stamp.After(s.nowTime()) || s.nowTime().Sub(stamp) > 5*time.Minute || (strong && fresh.String("auth_method") != "totp" && fresh.String("auth_method") != "passkey") {
		return failure(403, "STEP_UP_REQUIRED", "请先验证当前登录方式，再进行此操作")
	}
	return nil
}

type capabilityRoute struct {
	methods string
	pattern *regexp.Regexp
	action  string
}

func cr(methods, pattern, action string) capabilityRoute {
	return capabilityRoute{methods, regexp.MustCompile("^(?:" + pattern + ")$"), action}
}

// Keep this allow-list aligned with authorization.ts: unknown routes fail closed.
var capabilityRoutes = []capabilityRoute{
	cr("GET", `updates/(status|sources|operations/[^/]+)`, "updates.read"),
	cr("POST", `updates/(check|downloads|sources/probe)`, "updates.prepare"),
	cr("PUT", `updates/policy`, "updates.manage"),
	cr("POST", `updates/(plans|apply|recovery-plans|recover|progress-grants|sources/(plans|apply)|operations/[^/]+/cancel)`, "updates.manage"),
	cr("GET", `theme-updates(?:/operations/[^/]+)?`, "settings.manage"),
	cr("POST", `theme-updates/(plans|install)`, "settings.manage"),
	cr("GET|POST|DELETE", `agent-grants(?:/[^/]+)?`, "security.self"),
	cr("GET|POST", `agent-consents/[^/]+`, "security.self"),
	cr("GET", `agent-candidates/[^/]+`, "security.self"),
	cr("POST", `agent-candidates/[^/]+/preview-access`, "security.self"),
	cr("GET|POST", `agent-(catalog|plans|operations)(?:/[^/]+(?:/(approve|reject))?)?`, "security.self"),
	cr("GET|PATCH", `scan-policy`, "storage.manage"),
	cr("POST", `assets/[^/]+/rescan|assets/jobs/[^/]+/retry-scan-policy`, "storage.manage"),
	cr("GET", `asset-rescans/[^/]+`, "media.read"),
	cr("GET", "session", "security.self"),
	cr("GET|DELETE", `account/sessions(?:/[^/]+)?`, "security.self"),
	cr("PUT", `accounts/password`, "security.self"),
	cr("GET|POST", `accounts`, "team.manage"), cr("DELETE", `accounts/[^/]+`, "team.manage"), cr("PATCH", `accounts/[^/]+/(role|status)`, "team.manage"),
	cr("GET|POST|PUT|PATCH|DELETE", `security(?:/(?:step-up|totp/(?:setup|confirm)|totp|passkeys(?:/[^/]+)?|recovery-codes/rotate|email/(?:request|confirm)|events))?`, "security.self"),
	cr("GET", `writing/(plugins|settings)`, "content.read"), cr("GET", `contents(?:/[^/]+(?:/revisions)?)?`, "content.read"), cr("POST", `contents`, "content.write"), cr("PUT", `contents/[^/]+`, "content.write"), cr("POST", `contents/[^/]+/summarize`, "settings.manage"), cr("GET", `metrics`, "settings.manage"), cr("GET", `preview-context`, "content.write"), cr("POST", `preview`, "content.write"),
	cr("POST", `writing/(save|batch)`, "content.write"), cr("GET", `writing/operations/[^/]+`, "content.read"), cr("GET", `writing/templates`, "template.read"), cr("POST", `writing/templates`, "template.write"), cr("PATCH|DELETE", `writing/templates/[^/]+`, "template.write"),
	cr("POST", `contents/[^/]+/reviews`, "content.write"), cr("PATCH", `contents/[^/]+/owner`, "team.manage"), cr("GET", `reviews(?:/[^/]+)?`, "content.read"), cr("POST", `reviews/[^/]+/(comments|cancel)`, "content.write"), cr("POST", `reviews/[^/]+/decision`, "content.review"),
	cr("GET|PUT", `settings`, "settings.manage"), cr("GET|PUT", `search-push`, "settings.manage"), cr("POST", `publish`, "content.publish"), cr("POST", `contents/[^/]+/withdraw`, "content.override"), cr("GET", `releases`, "content.publish"), cr("GET|POST", `releases/[^/]+/capacity(?:/acknowledge)?`, "content.publish"), cr("GET|POST", `releases/[^/]+/search-push(?:/retry)?`, "content.publish"),
	cr("GET", `storage-policies`, "media.read"), cr("POST|PATCH", `storage-policies(?:/[^/]+(?:/(?:default|probe))?)?`, "storage.manage"), cr("POST", `assets/[^/]+/versions/[^/]+/transfer`, "media.write"), cr("POST", `releases/[^/]+/(rollback|retry)`, "content.override"),
	cr("GET|POST|PUT|PATCH|DELETE", `themes(?:/[^/]+(?:/(config|copy-config|screenshot))?)?`, "settings.manage"), cr("GET|POST", `theme-previews(?:/[^/]+(?:/(access|publish))?)?`, "settings.manage"),
	cr("GET|POST|PATCH", `media(?:/(query|groups|batch|uploads/[^/]+|[^/]+(?:/references)?))?`, "media.read"),
	cr("GET|POST|PUT|PATCH|DELETE", `assets(?:/(?:uploads(?:/[^/]+(?:/(?:parts/\d+|complete))?)?|jobs/[^/]+(?:/(?:retry|reconcile))?|[^/]+(?:/(?:versions|retry|reconcile|source|share))?))?`, "media.read"),
	cr("GET|POST", `comments`, "comments.manage"), cr("PATCH", `comments/[^/]+`, "comments.manage"), cr("POST", `comments/[^/]+/reply`, "comments.manage"), cr("GET|PUT", `moderation`, "comments.manage"), cr("POST|DELETE", `moderation/notifications/[^/]+(?:/retry)?`, "comments.manage"),
	cr("GET|POST", `backups(?:/[^/]+)?`, "backup.manage"), cr("GET", `export`, "backup.manage"), cr("GET|PUT|POST", `operations(?:/(?:backups(?:/[^/]+/(retry|reconcile))?|alerts/[^/]+/acknowledge))?`, "backup.manage"),
	cr("GET|POST|DELETE", `publish-schedules(?:/[^/]+(?:/reschedule)?)?`, "content.publish"), cr("GET|PUT", `plugins(?:/[^/]+)?`, "settings.manage"), cr("GET|POST|PUT|DELETE", `feeds(?:/[^/]+(?:/refresh)?)?`, "settings.manage"), cr("GET|POST", `extension-jobs(?:/[^/]+(?:/retry)?)?`, "settings.manage"), cr("GET", `subscribers`, "settings.manage"),
	cr("GET", `analytics/(overview|contents|sources|search|conversions)`, "analytics.read"), cr("GET|PUT|DELETE", `analytics/settings`, "analytics.manage"),
	cr("GET|POST|DELETE", `builder(?:/(?:pairing-codes|devices(?:/[^/]+)?|tasks))?`, "settings.manage"),
}

func (s *Service) AuthorizeRoute(ctx context.Context, p *Principal, method, path string) error {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	path = strings.TrimPrefix(path, "/api/admin/")
	for _, route := range capabilityRoutes {
		if !strings.Contains("|"+route.methods+"|", "|"+method+"|") || !route.pattern.MatchString(path) {
			continue
		}
		resource := Resource{}
		if strings.HasPrefix(path, "contents/") {
			parts := strings.Split(path, "/")
			id, err := url.PathUnescape(parts[1])
			if err != nil {
				return failure(400, "INVALID_PATH", "请求路径无效")
			}
			resource.ContentID = id
		}
		_, err := s.Authorize(ctx, p, route.action, resource)
		return err
	}
	return failure(403, "UNREGISTERED_CAPABILITY", "此操作尚未开放")
}

func isStepUpRoute(method, requestPath string) bool {
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		return false
	}
	path := strings.TrimRight(requestPath, "/")
	prefixes := []string{
		"/api/admin/settings",
		"/api/admin/search-push",
		"/api/admin/plugins",
		"/api/admin/feeds",
		"/api/admin/extension-jobs",
		"/api/admin/themes",
		"/api/admin/theme-previews",
		"/api/admin/theme-updates/install",
		"/api/admin/analytics/settings",
		"/api/admin/moderation",
		"/api/admin/builder",
	}
	for _, prefix := range prefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	return len(parts) == 5 && parts[0] == "api" && parts[1] == "admin" && parts[2] == "contents" && parts[4] == "summarize"
}

// Require gates all admin endpoints. Business handlers must still call
// Authorize inside the final write transaction, especially after external I/O,
// and FinishRecheck after streaming a request body that never reaches EOF.
func (s *Service) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.Session(r)
		if err != nil {
			WriteError(w, err)
			return
		}
		if p == nil {
			WriteError(w, failure(401, "AUTH_REQUIRED", "请先登录"))
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" && !constantEqual(r.Header.Get("X-CSRF-Token"), p.CSRFToken) {
			WriteError(w, failure(403, "CSRF", "会话校验失败，请重新登录"))
			return
		}
		if err := s.AuthorizeRoute(r.Context(), p, r.Method, r.URL.Path); err != nil {
			WriteError(w, err)
			return
		}
		if isStepUpRoute(r.Method, r.URL.Path) {
			if err := s.RequireStepUp(r.Context(), p); err != nil {
				WriteError(w, err)
				return
			}
		}
		path := r.URL.Path
		if path == "/api/admin/export" || strings.HasPrefix(path, "/api/admin/backups/") || ((r.Method != "GET" && r.Method != "HEAD") && (path == "/api/admin/backups" || strings.HasPrefix(path, "/api/admin/operations"))) {
			if err := s.RequireStepUp(r.Context(), p); err != nil {
				WriteError(w, err)
				return
			}
		}
		ctx := context.WithValue(r.Context(), principalKey{}, p)
		r = r.WithContext(ctx)
		if r.Body != nil {
			r.Body = &recheckBody{ReadCloser: r.Body, check: func() error { _, err := s.Recheck(ctx, p); return err }}
		}
		next.ServeHTTP(w, r)
	})
}

type recheckBody struct {
	io.ReadCloser
	check func() error
	done  bool
}

func (b *recheckBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF && !b.done {
		b.done = true
		if checkErr := b.check(); checkErr != nil {
			return 0, checkErr
		}
	}
	return n, err
}

// Finish runs the deferred recheck for handlers that never observe EOF, such as
// multipart or fixed-size streaming uploads. Calling it twice is a no-op.
func (b *recheckBody) Finish() error {
	if b.done {
		return nil
	}
	b.done = true
	return b.check()
}

// FinishRecheck must be called by every admin handler that streams the request
// body, after the last read and before it commits anything. It is a
// defense-in-depth layer: the in-transaction Authorize call stays the primary
// check, and this one closes the window where a session or account changed
// while a long upload was still arriving.
func FinishRecheck(r *http.Request) error {
	if body, ok := r.Body.(*recheckBody); ok {
		return body.Finish()
	}
	return nil
}

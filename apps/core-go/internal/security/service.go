// Package security implements the existing authentication, account and security
// HTTP contracts. Configuration and secret loading are injected by the host.
package security

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ory/fosite"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type Keyring struct {
	Active string
	Keys   map[string][]byte
}
type Options struct {
	SkipInitialization  bool
	Origins             []string
	RPID                string
	SecureCookies       bool
	PasswordConcurrency int
	Keyring             func(context.Context) (Keyring, error)
	// ClientIP must return an already validated proxy address, or "direct".
	// The security module never trusts X-Forwarded-For by itself.
	ClientIP          func(*http.Request) string
	SMTPConfigured    bool
	Now               func() time.Time
	AgentIssuer       string
	AgentResource     string
	AgentOAuthClients []AgentOAuthClient
}

type Principal struct {
	AccountID          string   `json:"accountId"`
	Username           string   `json:"username"`
	Role               string   `json:"role"`
	SecurityVersion    int64    `json:"-"`
	PermissionsVersion int64    `json:"-"`
	TokenHash          string   `json:"-"`
	CSRFToken          string   `json:"csrfToken"`
	AuthMethod         string   `json:"-"`
	AuthTime           string   `json:"-"`
	StepUpTime         string   `json:"-"`
	AgentGrantID       string   `json:"-"`
	AgentOperation     string   `json:"-"`
	AgentApprovalID    string   `json:"-"`
	AgentOAuthScopes   []string `json:"-"`
}
type Resource struct {
	ContentID, MediaID, TargetID, StoragePolicyID string
	UploadBytes, BatchItems                       int64
}
type Service struct {
	db                 *database.Store
	options            Options
	passwords          chan struct{}
	agentOperations    map[string]AgentOperationPermission
	agentApprovalCheck func(context.Context, *Principal) error
	oauth              fosite.OAuth2Provider
}
type principalKey struct{}

func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

// APIError is safe for public HTTP responses; it never includes raw SQL or keys.
type APIError struct {
	Status        int
	Code, Message string
	Details       any
}

func (e *APIError) Error() string     { return e.Message }
func (e *APIError) HTTPStatus() int   { return e.Status }
func (e *APIError) ErrorCode() string { return e.Code }
func (e *APIError) ErrorDetails() any { return e.Details }
func failure(status int, code, message string) error {
	return &APIError{Status: status, Code: code, Message: message}
}
func validation(path, message string) error {
	return &APIError{Status: 400, Code: "VALIDATION", Message: "请检查输入内容", Details: []any{map[string]any{"path": []string{path}, "message": message}}}
}
func WriteError(w http.ResponseWriter, err error) {
	var e *APIError
	if !errors.As(err, &e) {
		e = &APIError{Status: 500, Code: "INTERNAL", Message: "操作未完成，请稍后重试"}
	}
	body := map[string]any{"code": e.Code, "message": e.Message}
	if e.Details != nil {
		body["details"] = e.Details
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body})
}

// Register only installs security-owned routes. Other /api/admin routes must
// be wrapped in Require and authorize their final mutations in the transaction.
func Register(mux *http.ServeMux, store *database.Store, options Options) (*Service, error) {
	if mux == nil || store == nil {
		return nil, errors.New("security requires mux and store")
	}
	if options.PasswordConcurrency == 0 {
		options.PasswordConcurrency = 1
	}
	if options.PasswordConcurrency < 1 || options.PasswordConcurrency > 64 {
		return nil, errors.New("invalid password concurrency")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	options.Origins = append([]string(nil), options.Origins...)
	s := &Service{db: store, options: options, passwords: make(chan struct{}, options.PasswordConcurrency)}
	if !options.SkipInitialization {
		if err := s.EnsureAccounts(context.Background()); err != nil {
			return nil, err
		}
	}
	s.registerAuthentication(mux)
	s.registerFactors(mux)
	s.registerPasskeys(mux)
	s.registerAccounts(mux)
	s.registerAgentGrants(mux)
	if err := s.registerAgentOAuth(mux); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Service) nowTime() time.Time       { return s.options.Now().UTC() }
func (s *Service) now() string              { return s.nowTime().Format("2006-01-02T15:04:05.000Z") }
func (s *Service) stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
func cookie(r *http.Request, name string) string {
	c, e := r.Cookie(name)
	if e != nil {
		return ""
	}
	return c.Value
}
func constantEqual(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

type call struct {
	s       *Service
	r       *http.Request
	ctx     context.Context
	cookies []*http.Cookie
	status  int
	rawBody []byte
}
type route func(*call) (any, error)

func (s *Service) route(mux *http.ServeMux, pattern string, admin bool, fn route) {
	h := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &call{s: s, r: r, ctx: r.Context(), status: 200}
		// Node's auth/security body limiter runs even on routes that ignore the
		// body (e.g. options/setup). Keep the same bounded contract without
		// relying on Content-Length or leaving chunked requests unchecked.
		if strings.HasPrefix(r.URL.Path, "/api/auth/") || strings.HasPrefix(r.URL.Path, "/api/admin/security/") {
			var err error
			c.rawBody, err = io.ReadAll(io.LimitReader(r.Body, 65537))
			if err != nil {
				WriteError(w, err)
				return
			}
			if len(c.rawBody) > 65536 {
				WriteError(w, failure(413, "TOO_LARGE", "验证请求过大，请重新开始"))
				return
			}
			if c.rawBody == nil {
				c.rawBody = []byte{}
			}
		}
		data, err := fn(c)
		if err != nil {
			WriteError(w, err)
			return
		}
		for _, cookie := range c.cookies {
			http.SetCookie(w, cookie)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(c.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	if admin {
		h = s.Require(h)
	}
	mux.Handle(pattern, h)
}
func (c *call) transaction(fn func(*call) (any, error)) (any, error) {
	var result any
	err := c.s.db.Tx(c.ctx, func(ctx context.Context) error {
		copy := *c
		copy.ctx = ctx
		var err error
		result, err = fn(&copy)
		if err == nil {
			c.cookies = copy.cookies
		}
		return err
	})
	return result, err
}
func (c *call) body(strictKeys ...string) (map[string]any, error) {
	// Limit decoded bodies even without Content-Length or with chunked transport.
	limit := int64(65536)
	if strings.HasPrefix(c.r.URL.Path, "/api/admin/accounts") {
		limit = 2_100_000
	}
	data := c.rawBody
	if data == nil {
		var err error
		data, err = io.ReadAll(io.LimitReader(c.r.Body, limit+1))
		if err != nil {
			return nil, err
		}
	}
	if int64(len(data)) > limit {
		return nil, failure(413, "TOO_LARGE", "验证请求过大，请重新开始")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var raw any
	if err := decoder.Decode(&raw); err != nil {
		return nil, failure(400, "INVALID_JSON", "请求格式无效")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, failure(400, "INVALID_JSON", "请求格式无效")
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, validation("", "Invalid input: expected object")
	}
	if strictKeys != nil {
		known := map[string]bool{}
		for _, key := range strictKeys {
			known[key] = true
		}
		for key := range object {
			if !known[key] {
				return nil, validation(key, "Unrecognized key")
			}
		}
	}
	if p := FromContext(c.r.Context()); p != nil {
		if _, err := c.s.Recheck(c.ctx, p); err != nil {
			return nil, err
		}
	}
	return object, nil
}
func textField(b map[string]any, name string, min, max int) (string, error) {
	v, ok := b[name].(string)
	if !ok {
		return "", validation(name, "Invalid input: expected string")
	}
	n := utf8.RuneCountInString(v)
	if n < min || n > max {
		return "", validation(name, "String length is outside the allowed range")
	}
	return v, nil
}
func trimJS(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == ' ' || r == 0xa0 || r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000 || r == 0xfeff
	})
}
func boolField(b map[string]any, name string, defaultValue bool) (bool, error) {
	v, exists := b[name]
	if !exists {
		return defaultValue, nil
	}
	out, ok := v.(bool)
	if !ok {
		return false, validation(name, "Invalid input: expected boolean")
	}
	return out, nil
}
func integerField(b map[string]any, name string, min int64) (int64, error) {
	n, ok := b[name].(json.Number)
	if !ok {
		return 0, validation(name, "Invalid input: expected integer")
	}
	f, err := n.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f || f > 9007199254740991 || f < float64(min) {
		return 0, validation(name, "Invalid integer")
	}
	return int64(f), nil
}
func (c *call) current() (*Principal, error) {
	p, err := c.s.session(c.ctx, c.r)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, failure(401, "AUTH_REQUIRED", "请重新登录")
	}
	return p, nil
}

func (s *Service) authConfig() error {
	if len(s.options.Origins) == 0 || s.options.RPID == "" {
		return failure(503, "AUTH_CONFIG_REQUIRED", "请站点所有者配置工作台登录域名")
	}
	for _, origin := range s.options.Origins {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Scheme+"://"+u.Host != origin {
			return failure(503, "AUTH_CONFIG_REQUIRED", "请站点所有者配置工作台登录域名")
		}
	}
	return nil
}
func (c *call) origin() error {
	if err := c.s.authConfig(); err != nil {
		return err
	}
	for _, origin := range c.s.options.Origins {
		if c.r.Header.Get("Origin") == origin {
			return nil
		}
	}
	return failure(403, "ORIGIN", "登录请求来源不受允许")
}
func (s *Service) network(r *http.Request) string {
	if s.options.ClientIP == nil {
		return "direct"
	}
	ip := s.options.ClientIP(r)
	if ip == "" || ip == "direct" {
		return "direct"
	}
	return cryptox.SHA256(ip)[:16]
}
func browser(r *http.Request) string {
	ua := r.UserAgent()
	for _, item := range []struct{ pattern, name string }{{"Firefox/", "Firefox"}, {"Edg/", "Edge"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"}} {
		if strings.Contains(ua, item.pattern) {
			return item.name
		}
	}
	return "unknown"
}
func (c *call) binding(create bool) (string, error) {
	value := cookie(c.r, "sedge_auth_binding")
	if create {
		if value == "" {
			var err error
			value, err = cryptox.RandomToken(32)
			if err != nil {
				return "", err
			}
		}
		c.cookies = append(c.cookies, &http.Cookie{Name: "sedge_auth_binding", Value: value, Path: "/api", HttpOnly: true, Secure: c.s.options.SecureCookies, SameSite: http.SameSiteStrictMode, MaxAge: 600})
	}
	if value == "" {
		return "", failure(400, "CHALLENGE_INVALID", "请重新开始验证")
	}
	return value, nil
}

func (s *Service) keyring(ctx context.Context) (Keyring, error) {
	bad := func() (Keyring, error) {
		return Keyring{}, failure(503, "SECURITY_KEY_UNAVAILABLE", "动态口令密钥暂不可用，请使用通行密钥或联系站点所有者恢复")
	}
	if s.options.Keyring == nil {
		return bad()
	}
	ring, err := s.options.Keyring(ctx)
	if err != nil || ring.Active == "" || len(ring.Keys[ring.Active]) != 32 {
		return bad()
	}
	for id, key := range ring.Keys {
		if id == "" || len(key) != 32 {
			return bad()
		}
	}
	return ring, nil
}

// ParseKeyring decodes the existing keyring JSON without loading any path/env.
func ParseKeyring(data []byte) (Keyring, error) {
	var raw struct {
		Active string            `json:"active"`
		Keys   map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Keyring{}, errors.New("invalid security keyring")
	}
	ring := Keyring{Active: raw.Active, Keys: map[string][]byte{}}
	for id, value := range raw.Keys {
		key, err := base64.StdEncoding.DecodeString(value)
		if err != nil || id == "" || len(key) != 32 {
			return Keyring{}, errors.New("invalid security keyring")
		}
		ring.Keys[id] = key
	}
	if ring.Active == "" || len(ring.Keys[ring.Active]) != 32 {
		return Keyring{}, errors.New("invalid security keyring")
	}
	return ring, nil
}
func (s *Service) seal(ctx context.Context, account, purpose, value string) (map[string]any, error) {
	ring, err := s.keyring(ctx)
	if err != nil {
		return nil, err
	}
	encoded, err := cryptox.SealSecret(ring.Keys[ring.Active], account, purpose, ring.Active, value)
	if err != nil {
		return nil, err
	}
	return map[string]any{"encrypted": encoded, "keyId": ring.Active}, nil
}
func (s *Service) openSecret(ctx context.Context, account, purpose, encoded, keyID string) (string, error) {
	ring, err := s.keyring(ctx)
	if err != nil {
		return "", err
	}
	plain, err := cryptox.OpenSecret(ring.Keys[keyID], account, purpose, keyID, encoded)
	if err != nil {
		return "", failure(503, "SECURITY_KEY_UNAVAILABLE", "动态口令密钥暂不可用，请使用通行密钥或联系站点所有者恢复")
	}
	return plain, nil
}

func (s *Service) verifyPassword(ctx context.Context, password, encoded string) (bool, error) {
	select {
	case s.passwords <- struct{}{}:
		defer func() { <-s.passwords }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	valid, err := cryptox.VerifyPassword(password, encoded)
	if errors.Is(err, cryptox.ErrPasswordEncoding) {
		return false, nil
	}
	return valid, err
}
func (s *Service) hashPassword(ctx context.Context, password string) (string, error) {
	select {
	case s.passwords <- struct{}{}:
		defer func() { <-s.passwords }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return cryptox.HashPassword(password)
}

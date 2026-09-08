package installation

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
)

//go:embed web/*
var embeddedPages embed.FS

type ConsoleOptions struct {
	StateDir, Origin, Upstream, DBPath, DataDir string
	Program, Environment                        []string
}

type Console struct {
	store        *Store
	process      *Process
	options      ConsoleOptions
	client       *http.Client
	proxy        *httputil.ReverseProxy
	ops          chan struct{}
	ctx          context.Context
	setupAllowed bool
	profile      string

	mu          sync.RWMutex
	manualStop  bool
	lastMessage string
	lastState   *State
	unlockAfter time.Time

	sessionsMu sync.Mutex
	sessions   map[string]consoleSession
}

type inspection struct {
	Exists       bool            `json:"exists"`
	InstanceID   string          `json:"instanceId"`
	AdminCount   int             `json:"adminCount"`
	Username     string          `json:"username"`
	Prepared     bool            `json:"prepared"`
	SiteSettings json.RawMessage `json:"siteSettings,omitempty"`
}

func NewConsole(ctx context.Context, options ConsoleOptions) (*Console, error) {
	if _, err := validateURL(options.Origin, true, false); err != nil {
		return nil, errors.New("控制台来源必须是 HTTPS 地址，或用于 SSH 隧道的回环 HTTP 地址")
	}
	host, port, err := net.SplitHostPort(options.Upstream)
	if err != nil || port == "0" || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("业务服务的内部地址必须是固定回环端口")
	}
	if len(options.Program) == 0 {
		return nil, errors.New("缺少同版本核心程序")
	}
	store, err := OpenStore(options.StateDir)
	if err != nil {
		return nil, err
	}
	options.DBPath, err = filepath.Abs(options.DBPath)
	if err != nil {
		return nil, err
	}
	options.DataDir, err = filepath.Abs(options.DataDir)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 8}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	c := &Console{store: store, options: options, ops: make(chan struct{}, 1), sessions: map[string]consoleSession{}, ctx: ctx, client: client}
	c.process = &Process{Program: options.Program, Upstream: options.Upstream, DBPath: options.DBPath, DataDir: options.DataDir, BaseEnv: options.Environment}
	for _, item := range options.Environment {
		if value, ok := strings.CutPrefix(item, "SEDGE_INSTALL_PROFILE="); ok {
			c.profile = value
		}
	}
	upstream, _ := url.Parse("http://" + options.Upstream)
	c.proxy = httputil.NewSingleHostReverseProxy(upstream)
	c.proxy.Transport = &http.Transport{Proxy: nil, ResponseHeaderTimeout: 125 * time.Second, MaxIdleConnsPerHost: 16}
	director := c.proxy.Director
	c.proxy.Director = func(r *http.Request) {
		director(r)
		// Only this proxy may supply the client address trusted by its child.
		r.Header.Del("Forwarded")
		r.Header.Del("X-Forwarded-For")
		r.Header.Del("X-Forwarded-Host")
		r.Header.Del("X-Sedge-Control")
	}
	c.proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		consoleError(w, 503, "CORE_UNAVAILABLE", "业务服务暂不可用，请打开维护页面检查。")
	}
	state, stateErr := store.Load()
	if errors.Is(stateErr, os.ErrNotExist) {
		checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		info, err := c.inspect(checkCtx)
		cancel()
		c.setupAllowed = err == nil && (!info.Exists || (info.Prepared && info.AdminCount == 0))
		if !c.setupAllowed {
			c.lastMessage = "数据目录已有实例或无法读取，请保留原文件并使用原部署配置恢复。"
		}
	} else if stateErr == nil {
		c.setupAllowed = !state.Initialized
	} else {
		c.lastMessage = "安装配置无法读取，请从服务器检查受管配置和密钥文件。"
	}
	if c.setupAllowed {
		if _, err := os.Lstat(filepath.Join(store.Root, "setup-token.json")); errors.Is(err, os.ErrNotExist) {
			if _, err = IssueToken(store.Root, "setup", 24*time.Hour); err != nil {
				return nil, err
			}
		}
	}
	var control struct {
		Stopped bool `json:"stopped"`
	}
	if raw, err := store.read("service-control.json"); err == nil {
		if decode(raw, &control) != nil {
			c.manualStop = true
			c.lastMessage = "服务启停记录无法读取，已保持停止，请核对后手动启动。"
		} else {
			c.manualStop = control.Stopped
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		c.manualStop = true
	}
	return c, nil
}

func (c *Console) inspect(ctx context.Context) (inspection, error) {
	var value inspection
	raw, err := c.process.Command(ctx, nil, "", "instance", "inspect", "--db="+c.options.DBPath)
	if err != nil {
		return value, err
	}
	err = json.Unmarshal(raw, &value)
	return value, err
}

func hostForOrigin(origin string) string {
	u, _ := url.Parse(origin)
	if u == nil {
		return ""
	}
	return u.Host
}

func (c *Console) origins() []string {
	out := []string{c.options.Origin}
	if state, err := c.store.Load(); err == nil && state.Settings.AdminOrigin != c.options.Origin {
		out = append(out, state.Settings.AdminOrigin)
	}
	c.mu.RLock()
	if c.lastState != nil && c.lastState.Settings.AdminOrigin != c.options.Origin {
		out = append(out, c.lastState.Settings.AdminOrigin)
	}
	c.mu.RUnlock()
	return out
}

func (c *Console) requestOrigin(r *http.Request) string {
	for _, origin := range c.origins() {
		if strings.EqualFold(hostForOrigin(origin), r.Host) {
			return origin
		}
	}
	return ""
}

func (c *Console) previewHost(host string) bool {
	state, err := c.store.Load()
	if err != nil {
		return false
	}
	if journal, err := c.readChange(); err == nil && journal.Phase == "pending-host" {
		state = journal.Base
	}
	if state.Settings.PreviewOrigin == "" {
		return false
	}
	pattern, err := url.Parse(strings.Replace(state.Settings.PreviewOrigin, "{id}", "preview-id", 1))
	if err != nil || !strings.HasPrefix(pattern.Host, "preview-id.") {
		return false
	}
	suffix := strings.TrimPrefix(pattern.Host, "preview-id")
	if !strings.HasSuffix(host, suffix) {
		return false
	}
	id := strings.TrimSuffix(host, suffix)
	if len(id) < 1 || len(id) > 100 {
		return false
	}
	for _, char := range id {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
			return false
		}
	}
	return true
}

func (c *Console) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
	origin := c.requestOrigin(r)
	consolePath := strings.HasPrefix(r.URL.Path, "/api/installation/") || strings.HasPrefix(r.URL.Path, "/installation-assets/") || r.URL.Path == "/setup" || r.URL.Path == "/setup/" || r.URL.Path == "/maintenance" || r.URL.Path == "/maintenance/"
	preview := origin == "" && c.previewHost(r.Host)
	if (origin == "" && !preview) || (consolePath && (origin == "" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != origin))) {
		consoleError(w, 403, "ORIGIN", "访问地址与管理来源不一致，请使用配置的管理地址。")
		return
	}
	if preview {
		// A preview host can only reach the original preview router. It never
		// becomes an administrator or a console credential origin.
		if strings.HasPrefix(r.URL.Path, "/.sedge-console-") || strings.HasPrefix(r.URL.Path, "/api/internal/") {
			http.NotFound(w, r)
			return
		}
		if !c.process.Running() {
			consoleError(w, 503, "CORE_UNAVAILABLE", "预览服务暂不可用，请从管理地址打开维护页面。")
			return
		}
		c.proxy.ServeHTTP(w, r)
		return
	}
	if c.updateControlRequest(r) {
		if !c.process.Running() {
			consoleError(w, 503, "CORE_UNAVAILABLE", "更新控制服务暂不可用")
			return
		}
		// The core verifies the registered envelope's HMAC, nonce, epoch,
		// action and fresh authority before any update control effect.
		c.proxy.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/.sedge-console-") || strings.HasPrefix(r.URL.Path, "/api/internal/") {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == "/health" {
		state, err := c.store.Load()
		if err == nil && state.Initialized && c.ready(state) && len(c.ops) == 0 {
			consoleJSON(w, 200, map[string]string{"status": "ok"})
		} else if c.setupEnabled() && (errors.Is(err, os.ErrNotExist) || (err == nil && !state.Initialized)) {
			consoleJSON(w, 200, map[string]string{"status": "setup"})
		} else {
			consoleJSON(w, 503, map[string]string{"status": "maintenance"})
		}
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/installation/") {
		c.api(w, r)
		return
	}
	if r.URL.Path == "/" || r.URL.Path == "/setup" || r.URL.Path == "/maintenance" {
		target := "/maintenance/"
		if c.mode() == "setup" {
			target = "/setup/"
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if r.URL.Path == "/setup/" || r.URL.Path == "/maintenance/" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		raw, _ := embeddedPages.ReadFile("web/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Method != http.MethodHead {
			_, _ = w.Write(raw)
		}
		return
	}
	if strings.HasPrefix(r.URL.Path, "/installation-assets/") {
		files, _ := fs.Sub(embeddedPages, "web")
		http.StripPrefix("/installation-assets/", http.FileServer(http.FS(files))).ServeHTTP(w, r)
		return
	}
	if (r.URL.Path == "/admin" || strings.HasPrefix(r.URL.Path, "/admin/")) && (!c.process.AdminAvailable() || c.process.Mode() != "ready") {
		http.Redirect(w, r, "/maintenance/", http.StatusFound)
		return
	}
	if !c.process.Running() {
		consoleError(w, 503, "CORE_UNAVAILABLE", "业务服务暂不可用，请从维护页面启动或修复。")
		return
	}
	if len(c.ops) > 0 && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		consoleError(w, 503, "CONFIGURATION_APPLYING", "运行配置正在应用，请稍后再提交操作。")
		return
	}
	c.proxy.ServeHTTP(w, r)
}

func (c *Console) ready(state State) bool {
	return state.Initialized && c.process.Mode() == "ready" && (c.profile == "" || state.Settings.Profile == c.profile)
}

func (c *Console) mode() string {
	state, err := c.store.Load()
	if c.setupEnabled() && (errors.Is(err, os.ErrNotExist) || (err == nil && !state.Initialized)) {
		return "setup"
	}
	if err == nil && c.ready(state) && len(c.ops) == 0 {
		return "ready"
	}
	return "maintenance"
}

func (c *Console) begin() bool {
	select {
	case c.ops <- struct{}{}:
		return true
	default:
		return false
	}
}
func (c *Console) end() { <-c.ops }

func consoleJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func consoleError(w http.ResponseWriter, status int, code, message string) {
	consoleJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func readContract(w http.ResponseWriter, r *http.Request, schema string, target any) bool {
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer controller.SetReadDeadline(time.Time{})
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		consoleError(w, 415, "CONTENT_TYPE", "请使用 JSON 提交配置。")
		return false
	}
	var value map[string]any
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	if d.Decode(&value) != nil || d.Decode(new(any)) != io.EOF {
		consoleError(w, 400, "VALIDATION", "输入内容无法读取或超过限制。")
		return false
	}
	parsed, err := contracts.ParseObject(schema, value)
	if err != nil {
		consoleError(w, 400, "VALIDATION", "请检查必填项、地址和输入长度。")
		return false
	}
	raw, err := json.Marshal(contracts.Plain(parsed))
	if err != nil || json.Unmarshal(raw, target) != nil {
		consoleError(w, 400, "VALIDATION", "输入格式不正确。")
		return false
	}
	return true
}

func (c *Console) environment(state State) map[string]string {
	env := c.store.Environment(state)
	// A separately mounted deployment target file belongs to the installation,
	// not to a settings revision. Preserve its identity across ordinary edits.
	for _, item := range c.options.Environment {
		if value, ok := strings.CutPrefix(item, "SEDGE_TARGETS_FILE="); ok && value != "" {
			env["SEDGE_TARGETS_FILE"] = value
		}
	}
	return env
}

func (c *Console) api(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Header.Get("Origin") != c.requestOrigin(r) {
		consoleError(w, 403, "ORIGIN", "请从管理页面提交操作。")
		return
	}
	switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/installation/") {
	case "GET status":
		c.status(w, r)
	case "POST unlock":
		c.unlock(w, r)
	case "POST setup":
		c.setup(w, r)
	case "PUT settings":
		c.configure(w, r)
	case "POST action":
		c.action(w, r)
	case "POST logout":
		s, ok := c.authority(r, false)
		if !ok || !constantEqual(r.Header.Get("X-CSRF-Token"), s.CSRF) {
			consoleError(w, 403, "CSRF", "请重新登录后退出。")
			return
		}
		c.clearSession(w, r)
		if !c.process.Running() {
			http.SetCookie(w, &http.Cookie{Name: "sedge_session", Path: "/", HttpOnly: true, Secure: strings.HasPrefix(c.requestOrigin(r), "https://"), SameSite: http.SameSiteStrictMode, MaxAge: -1})
		}
		consoleJSON(w, 200, map[string]bool{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func (c *Console) backendJSON(ctx context.Context, r *http.Request, method, path string, body any) (map[string]any, int, error) {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.options.Upstream+path, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	req.Host = r.Host
	req.Header.Set("Cookie", r.Header.Get("Cookie"))
	req.Header.Set("Origin", c.requestOrigin(r))
	req.Header.Set("X-CSRF-Token", r.Header.Get("X-CSRF-Token"))
	req.Header.Set("Content-Type", "application/json")
	if path == "/.sedge-console-authority" {
		c.process.mu.RLock()
		req.Header.Set("X-Sedge-Control", c.process.probeKey)
		c.process.mu.RUnlock()
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	var result map[string]any
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return nil, resp.StatusCode, err
	}
	return result, resp.StatusCode, nil
}

func (c *Console) authority(r *http.Request, strong bool) (consoleSession, bool) {
	if session, ok := c.session(r); ok && session.Purpose != "owner" {
		return session, true
	}
	if c.process.Running() {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		value, status, err := c.backendJSON(ctx, r, http.MethodGet, "/.sedge-console-authority", nil)
		data, _ := value["data"].(map[string]any)
		if err == nil && status == 200 && data["role"] == "owner" && (!strong || data["installationAuthorized"] == true) {
			csrf, _ := data["csrfToken"].(string)
			return consoleSession{CSRF: csrf, Purpose: "owner"}, csrf != ""
		}
		return consoleSession{}, false
	}
	session, ok := c.session(r)
	return session, ok && session.Purpose == "owner"
}

func (c *Console) requireControl(w http.ResponseWriter, r *http.Request) (consoleSession, bool) {
	session, ok := c.authority(r, true)
	if !ok {
		if _, weak := c.authority(r, false); weak {
			consoleError(w, 403, "STEP_UP_REQUIRED", "请先验证当前登录方式，再修改运行配置。")
		} else {
			consoleError(w, 401, "AUTH_REQUIRED", "请以所有者登录，或在服务器签发短期恢复凭证。")
		}
		return consoleSession{}, false
	}
	if session.Purpose == "setup" || !constantEqual(r.Header.Get("X-CSRF-Token"), session.CSRF) {
		consoleError(w, 403, "CSRF", "操作会话无效，请重新登录。")
		return consoleSession{}, false
	}
	return session, true
}

func (c *Console) unlock(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token string `json:"token"`
	}
	if !readContract(w, r, "InstallationUnlockSchema", &input) {
		return
	}
	c.mu.Lock()
	if c.unlockAfter.After(time.Now()) {
		c.mu.Unlock()
		w.Header().Set("Retry-After", "1")
		consoleError(w, 429, "RATE_LIMIT", "尝试过于频繁，请稍后重试。")
		return
	}
	c.unlockAfter = time.Now().Add(time.Second)
	c.mu.Unlock()
	purpose := "recovery"
	if c.mode() == "setup" {
		purpose = "setup"
	}
	token, err := c.readToken(purpose)
	if err != nil || !constantEqual(token.Token, input.Token) {
		consoleError(w, 401, "TOKEN_INVALID", "凭证不正确或已过期，请从服务器重新取得。")
		return
	}
	ttl := min(15*time.Minute, time.Until(token.ExpiresAt))
	session := c.newSession(w, r, purpose, tokenHash(token.Token), "", ttl)
	consoleJSON(w, 200, map[string]string{"csrfToken": session.CSRF, "purpose": purpose})
}

func (c *Console) updateControlRequest(r *http.Request) bool {
	if r.Method != http.MethodPost || len(r.Header.Get("X-Sedge-Update-Signature")) != 64 {
		return false
	}
	switch r.URL.Path {
	case "/api/internal/updates/identity", "/api/internal/updates/preflight", "/api/internal/updates/revalidate", "/api/internal/updates/drain", "/api/internal/updates/probe", "/api/internal/updates/commit", "/api/internal/updates/resume":
	default:
		return false
	}
	registered, credential := false, false
	for _, entry := range c.options.Environment {
		if value, ok := strings.CutPrefix(entry, "SEDGE_UPDATE_INSTANCE_ID="); ok && value != "" {
			registered = true
		}
		if value, ok := strings.CutPrefix(entry, "SEDGE_UPDATE_SECRET_FILE="); ok && value != "" {
			credential = true
		}
	}
	return registered && credential
}

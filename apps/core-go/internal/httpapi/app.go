package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/analytics"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/builder"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/capacity"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/interactions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/notifications"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/operations"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/releaseworker"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/rendering"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/searchsubmit"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/themes"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploads"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/writing"
)

type Options struct {
	SkipInitialization                                       bool
	Updates                                                  UpdateOptions
	MaxRequests                                              int
	RequestTimeout                                           time.Duration
	ReadHeaderTimeout                                        time.Duration
	SnapshotIntervalSeconds                                  *int64
	AdminDir                                                 string
	ProviderTargets                                          []providers.Target
	LoadTargets                                              func(context.Context) ([]providers.Target, error)
	Executors                                                *executor.Manager
	Security                                                 security.Options
	AllowedOrigins                                           []string
	PreviewOrigin                                            string
	ClientIP                                                 func(*http.Request) string
	Targets                                                  []string
	Mail                                                     notifications.Options
	Extensions                                               extensions.Options
	DataDir, ThemeRoot, BuiltinThemeRoot, ThemeRuntimeDigest string
	Storage                                                  storage.Options
	Assets                                                   assets.Options
	Operations                                               operations.Options
	UploadPolicies                                           map[string][]string
}
type App struct {
	themeUpdateMu      sync.Mutex
	updateNonceMu      sync.Mutex
	updateNonceCount   int
	updateNonceCleaned time.Time
	originMu           sync.Mutex
	allowedCached      map[string]bool
	allowedCachedUntil time.Time
	requestIDs         atomic.Uint64
	Agents             *agentapi.Service
	Candidates         *publishing.CandidateService
	requestSlots       chan struct{}
	metrics            requestMetrics
	Capacity           *capacity.Service
	ReleaseWorker      *releaseworker.Service
	SearchPush         *searchsubmit.Service
	Writing            *writing.Service
	DB                 *database.Store
	Security           *security.Service
	Content            *content.Service
	Interactions       *interactions.Service
	Analytics          *analytics.Service
	Notifications      *notifications.Service
	Extensions         *extensions.Service
	Storage            *storage.Service
	Assets             *assets.Service
	Themes             *themes.Service
	Build              *build.Service
	Builder            *builder.Service
	Publishing         *publishing.Service
	Rendering          *rendering.Service
	Operations         *operations.Service
	Uploads            *uploads.Service
	mux                *http.ServeMux
	router             *chi.Mux
	options            Options
}
type response struct {
	Data   any
	Status int
}
type handler func(*http.Request) (response, error)

func New(db *database.Store, options Options) (*App, error) {
	if options.MaxRequests == 0 {
		options.MaxRequests = 64
	}
	if options.RequestTimeout == 0 {
		options.RequestTimeout = 120 * time.Second
	}
	if options.ReadHeaderTimeout == 0 {
		options.ReadHeaderTimeout = 10 * time.Second
	}
	if options.MaxRequests < 1 || options.RequestTimeout < time.Millisecond || options.ReadHeaderTimeout < time.Millisecond {
		return nil, errors.New("invalid HTTP resource bounds")
	}
	options.Security.SkipInitialization = options.SkipInitialization
	mux := http.NewServeMux()
	sec, e := security.Register(mux, db, options.Security)
	if e != nil {
		return nil, e
	}
	a := &App{requestSlots: make(chan struct{}, options.MaxRequests), DB: db, Security: sec, Content: &content.Service{DB: db, Parse: contracts.ParseObject}, mux: mux, router: chi.NewRouter(), options: options}
	mux.Handle("/", a.router)
	a.Interactions = &interactions.Service{DB: db, Content: a.Content}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	a.registerContent()
	a.registerPreview()
	a.registerMetrics()
	a.registerPublic()
	a.registerWriting()
	a.registerExtensions()
	if e = a.registerServices(); e != nil {
		return nil, e
	}
	a.registerUpdates()
	a.registerAgents()
	a.registerUpdateControl()
	a.registerBuilder()
	return a, nil
}

// registerBuilder mounts the device channel outside the admin session
// middleware and registers only the management routes through the shared
// capability/step-up gate.
func (a *App) registerBuilder() {
	a.Builder = &builder.Service{DB: a.DB, DataDir: a.options.DataDir, ServerCommit: version.Commit, ServerNodeVersion: builder.RuntimeNodeVersion, RuntimeDigest: a.options.ThemeRuntimeDigest, ValidateArtifact: build.ValidateDeviceArtifact}
	a.mux.Handle("/api/builder/", a.Builder.Handler())
	a.Builder.RegisterAdmin(func(pattern string, admin bool, h func(*http.Request) (any, int, error)) {
		a.route(pattern, admin, func(r *http.Request) (response, error) {
			data, status, e := h(r)
			return response{Data: data, Status: status}, e
		})
	})
	if a.Build != nil {
		a.Build.Builder = a.Builder
		a.Build.Placement = a.buildPlacement
	}
	if a.Publishing != nil {
		a.Publishing.RequireBuildDevice = a.requireBuildDevice
	}
}

// requireBuildDevice fails closed before freezing when the site builds on a
// device and none is online. allowLocalFallback is an explicit admin choice,
// never an implicit degradation.
func (a *App) requireBuildDevice(ctx context.Context) error {
	placement, e := a.buildPlacement(ctx)
	if e != nil || placement != "builder" {
		return e
	}
	available, e := a.Builder.Available(ctx)
	if e != nil {
		return e
	}
	if available {
		return nil
	}
	fallback, e := a.localFallback(ctx)
	if e != nil {
		return e
	}
	if fallback {
		return nil
	}
	return apierr.New(409, "BUILDER_UNAVAILABLE", "没有在线且 commit/digest 一致的构建设备")
}

func (a *App) localFallback(ctx context.Context) (bool, error) {
	settings, e := a.settings(ctx)
	if e != nil {
		return false, e
	}
	options, _ := contracts.Get(settings, "build").(cryptox.OrderedObject)
	if options == nil {
		return false, nil
	}
	fallback, _ := contracts.Get(options, "allowLocalFallback").(bool)
	return fallback, nil
}

// buildPlacement reads the frozen site setting. A missing field keeps the
// historical local executor path, so older settings rows stay valid.
func (a *App) buildPlacement(ctx context.Context) (string, error) {
	settings, e := a.settings(ctx)
	if e != nil {
		return "", e
	}
	options, _ := contracts.Get(settings, "build").(cryptox.OrderedObject)
	if options == nil {
		return "local", nil
	}
	placement, _ := contracts.Get(options, "placement").(string)
	if placement == "builder" {
		return "builder", nil
	}
	return "local", nil
}

func (a *App) registerExtensions() {
	a.Analytics = &analytics.Service{DB: a.DB, Security: a.Security, Content: a.Content}
	a.Notifications = &notifications.Service{DB: a.DB, Security: a.Security, Content: a.Content, Options: a.options.Mail}
	a.Extensions = &extensions.Service{DB: a.DB, Security: a.Security, Content: a.Content, Analytics: a.Analytics, Mailer: a.Notifications, Options: a.options.Extensions}
	register := func(pattern string, admin bool, h func(*http.Request) (any, int, error)) {
		a.route(pattern, admin, func(r *http.Request) (response, error) {
			data, status, err := h(r)
			return response{Data: data, Status: status}, err
		})
	}
	a.Analytics.RegisterRoutes(register)
	a.Notifications.RegisterRoutes(register)
	a.Extensions.RegisterRoutes(register)
	a.Extensions.RegisterDocuments(a.mux)
}
func (a *App) route(pattern string, admin bool, h handler) {
	wrapped := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, e := h(r)
		if e != nil {
			writeError(w, e)
			return
		}
		status := result.Status
		if status == 0 {
			status = 200
		}
		writeJSON(w, status, map[string]any{"data": result.Data})
	}))
	if admin {
		wrapped = a.Security.Require(wrapped)
	}
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		panic("HTTP route requires method")
	}
	// Modules share ServeMux-style named tail patterns with their isolated
	// stream tests. Chi spells a multi-segment tail "*", not "{name...}".
	tailName := ""
	if start := strings.LastIndex(path, "/{"); start >= 0 && strings.HasSuffix(path, "...}") {
		tailName = path[start+2 : len(path)-4]
		path = path[:start] + "/*"
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		params := chi.RouteContext(r.Context()).URLParams
		for i, key := range params.Keys {
			if key == "*" && tailName != "" {
				key = tailName
			}
			r.SetPathValue(key, params.Values[i])
		}
		wrapped.ServeHTTP(w, r)
	})
	a.router.Method(method, path, handler)
	if method == "GET" {
		a.router.Method("HEAD", path, handler)
	}
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// A truncated body is a client-visible failure; the payload is never logged.
	if e := json.NewEncoder(w).Encode(value); e != nil {
		slog.Error("http response encoding failed", "status", status, "error", e.Error())
	}
}

type publicError interface {
	error
	HTTPStatus() int
	ErrorCode() string
	ErrorDetails() any
}

func writeError(w http.ResponseWriter, err error) {
	status, code, message := 500, "INTERNAL", "服务暂时不可用，请稍后重试"
	var details any
	var public publicError
	var validation *contracts.ValidationError
	if errors.Is(err, context.DeadlineExceeded) {
		status, code, message = 504, "REQUEST_TIMEOUT", "本次请求等待超时，请先核对操作状态后重试"
	} else if errors.As(err, &public) {
		status, code, message, details = public.HTTPStatus(), public.ErrorCode(), public.Error(), public.ErrorDetails()
	} else if errors.As(err, &validation) {
		status, code, message = 400, "VALIDATION", "请检查输入内容"
		issues := make([]any, 0, len(validation.Issues))
		for _, i := range validation.Issues {
			path := i.Path
			if path == nil {
				path = []any{}
			}
			issues = append(issues, map[string]any{"path": path, "message": i.Message})
		}
		details = issues
	}
	body := map[string]any{"code": code, "message": message}
	if details != nil {
		body["details"] = details
	}
	writeJSON(w, status, map[string]any{"error": body})
}
func body(r *http.Request) (any, error) {
	bytes, e := io.ReadAll(io.LimitReader(r.Body, (16<<20)+1))
	if e != nil {
		return nil, e
	}
	if len(bytes) > 16<<20 {
		return nil, apierr.New(413, "TOO_LARGE", "请求内容过大")
	}
	raw, e := contracts.DecodeJSON(bytes)
	if e != nil {
		return nil, apierr.New(400, "INVALID_JSON", "请求格式无效")
	}
	return raw, nil
}
func encoded(value any) (json.RawMessage, error) {
	b, e := cryptox.EncodeLegacyJSON(value)
	return json.RawMessage(b), e
}
func (a *App) settings(ctx context.Context) (content.Object, error) {
	row, e := a.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	raw, e := contracts.DecodeJSON([]byte(row.String("value")))
	if e != nil {
		return nil, e
	}
	return contracts.ParseObject("SiteSettingsSchema", raw)
}

// allowedOriginsTTL bounds how long a settings-derived CORS origin stays cached.
// Settings writes drop the cache immediately, so this only covers offline
// changes made while the core holds the database.
const allowedOriginsTTL = 10 * time.Second

// allowedOrigins never fails open: if the settings row cannot be read or
// validated, only the configured origins are allowed.
func (a *App) allowedOrigins(ctx context.Context) map[string]bool {
	a.originMu.Lock()
	cached, until := a.allowedCached, a.allowedCachedUntil
	a.originMu.Unlock()
	if cached != nil && time.Now().Before(until) {
		return cached
	}
	allowed := map[string]bool{}
	for _, o := range a.options.AllowedOrigins {
		if o != "" && o != "null" {
			allowed[o] = true
		}
	}
	if settings, e := a.settings(ctx); e == nil {
		if u, e := url.Parse(content.Text(settings, "siteUrl")); e == nil {
			allowed[u.Scheme+"://"+u.Host] = true
		}
	}
	a.originMu.Lock()
	a.allowedCached, a.allowedCachedUntil = allowed, time.Now().Add(allowedOriginsTTL)
	a.originMu.Unlock()
	return allowed
}

func (a *App) invalidateAllowedOrigins() {
	a.originMu.Lock()
	a.allowedCached, a.allowedCachedUntil = nil, time.Time{}
	a.originMu.Unlock()
}

func (a *App) Handler() http.Handler {
	return a.recoverPanics(a.requestBounds(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/internal/updates/") && !strings.HasPrefix(r.URL.Path, "/api/builder/") {
			if !a.DB.Maintenance.Enter() {
				w.Header().Set("Retry-After", "60")
				writeError(w, apierr.New(503, "UPDATE_MAINTENANCE", "站点正在维护，请稍后重试"))
				return
			}
			defer a.DB.Maintenance.Leave()
		}
		if a.serveThemePreview(w, r) {
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			allowed := a.allowedOrigins(r.Context())
			origin := r.Header.Get("Origin")
			if allowed[origin] {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Vary", "Origin")
			}
			if r.Method == "OPTIONS" {
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type,X-CSRF-Token,X-Visitor-Token,X-Part-SHA256")
				w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
				w.Header().Set("Access-Control-Max-Age", "600")
				w.WriteHeader(204)
				return
			}
			if r.Method != "GET" && r.Method != "HEAD" && strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
				writeError(w, apierr.New(403, "ORIGIN_DENIED", "当前来源不允许此操作"))
				return
			}
			sameOriginSubscription := strings.HasPrefix(r.URL.Path, "/api/public/subscriptions/") && origin == requestOrigin(r)
			if r.Method != "GET" && origin != "" && (a.Themes.IsPreviewOrigin(origin) || (!allowed[origin] && !sameOriginSubscription)) {
				writeError(w, apierr.New(403, "ORIGIN_DENIED", "当前来源不允许此操作"))
				return
			}
			limit := int64(16 << 20)
			if r.Method == "POST" && r.URL.Path == "/api/admin/themes/install" {
				limit = (24 << 20) + (64 << 10)
			}
			if r.ContentLength > limit {
				writeError(w, apierr.New(413, "TOO_LARGE", "请求内容过大"))
				return
			}
		}
		a.mux.ServeHTTP(w, r)
	})))
}

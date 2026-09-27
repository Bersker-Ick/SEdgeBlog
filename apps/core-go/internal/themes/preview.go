package themes

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

var previewID = regexp.MustCompile(`^[a-z0-9-]{1,100}$`)

func (s *Service) PreviewOrigin(id, adminOrigin string) string {
	if id == "" {
		id = "example"
	}
	pattern := s.PreviewPattern
	if !strings.Contains(pattern, "{id}") || !previewID.MatchString(id) {
		return ""
	}
	u, e := url.Parse(strings.Replace(pattern, "{id}", id, 1))
	if e != nil {
		return ""
	}
	sample, e := url.Parse(strings.Replace(pattern, "{id}", "example", 1))
	if e != nil {
		return ""
	}
	if adminOrigin == "" {
		adminOrigin = s.AdminOrigin
	}
	if adminOrigin == "" {
		adminOrigin = "http://localhost:3000"
	}
	admin, e := url.Parse(adminOrigin)
	if e != nil {
		return ""
	}
	if !in(u.Scheme, "http", "https") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" || !strings.HasPrefix(sample.Hostname(), "example.") || strings.EqualFold(u.Hostname(), admin.Hostname()) {
		return ""
	}
	if u.Scheme == "http" && !strings.HasSuffix(u.Hostname(), ".localhost") {
		return ""
	}
	if strings.ContainsAny(u.Host, "\"' <>\\\r\n") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
func (s *Service) IsPreviewOrigin(origin string) bool {
	u, e := url.Parse(origin)
	if e != nil {
		return false
	}
	id := strings.Split(u.Hostname(), ".")[0]
	return s.PreviewOrigin(id, "") == origin
}
func (s *Service) ensureExtensions(ctx context.Context) error {
	if s.EnsureExtensions != nil {
		return s.EnsureExtensions(ctx)
	}
	return nil
}
func (s *Service) PreviewFingerprint(ctx context.Context) (string, error) {
	if e := s.ensureExtensions(ctx); e != nil {
		return "", e
	}
	extension := ""
	if s.ExtensionsFingerprint != nil {
		var e error
		extension, e = s.ExtensionsFingerprint(ctx)
		if e != nil {
			return "", e
		}
	}
	settings, e := s.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return "", e
	}
	rows, e := s.DB.Query(ctx, "SELECT id,selected_revision FROM contents WHERE selected_revision IS NOT NULL AND withdrawn=0 ORDER BY id")
	if e != nil {
		return "", e
	}
	contents := make([]any, len(rows))
	for i, r := range rows {
		contents[i] = Object{structField("id", r.String("id")), structField("selected_revision", r.Int("selected_revision"))}
	}
	rows, e = s.DB.Query(ctx, "SELECT path,destination FROM redirects ORDER BY path")
	if e != nil {
		return "", e
	}
	redirects := make([]any, len(rows))
	for i, r := range rows {
		redirects[i] = Object{structField("path", r.String("path")), structField("destination", r.String("destination"))}
	}
	return hash(raw(Object{structField("extensions", extension), structField("settings", settings.String("value")), structField("contents", contents), structField("redirects", redirects)})), nil
}
func (s *Service) containsWithdrawn(ctx context.Context, bundle Object) (bool, error) {
	contents, _ := value(bundle, "contents").([]any)
	for _, v := range contents {
		content, _ := object(v)
		row, e := s.DB.One(ctx, "SELECT withdrawn FROM contents WHERE id=?", text(content, "id"))
		if e != nil {
			return false, e
		}
		if row == nil || row.Bool("withdrawn") {
			return true, nil
		}
		snapshot, _ := object(value(content, "snapshot"))
		comments, _ := value(snapshot, "comments").([]any)
		for _, v := range comments {
			comment, _ := object(v)
			row, e = s.DB.One(ctx, "SELECT status FROM comments WHERE id=?", text(comment, "id"))
			if e != nil {
				return false, e
			}
			if row == nil || row.String("status") != "approved" {
				return true, nil
			}
		}
	}
	return false, nil
}
func (s *Service) previewRow(ctx context.Context, id string) (database.Row, error) {
	if e := s.ensureExtensions(ctx); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM theme_previews WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, apierr.New(404, "THEME_PREVIEW_NOT_FOUND", "预览不存在，请重新生成")
	}
	if e = s.checkCandidatePreview(ctx, row); e != nil {
		return nil, e
	}
	return row, nil
}
func (s *Service) previewStale(ctx context.Context, row database.Row, bundle Object) (bool, error) {
	if isCandidatePreview(row.String("id")) {
		e := s.checkCandidatePreview(ctx, row)
		return e != nil, e
	}
	state, e := s.DB.One(ctx, "SELECT selected_digest,selection_revision FROM theme_state WHERE id=1")
	if e != nil {
		return false, e
	}
	theme, config, e := s.themeRow(ctx, row.String("package_digest"))
	if e != nil {
		return false, e
	}
	fingerprint, e := s.PreviewFingerprint(ctx)
	if e != nil {
		return false, e
	}
	snapshot, _ := object(value(bundle, "theme"))
	if !theme.Bool("enabled") || state.String("selected_digest") != row.String("package_digest") || state.Int("selection_revision") != row.Int("selection_revision") || config.Int("revision") != row.Int("config_revision") || fingerprint != row.String("base_fingerprint") || text(snapshot, "runtimeDigest") != s.RuntimeDigest {
		return true, nil
	}
	return s.containsWithdrawn(ctx, bundle)
}
func (s *Service) Preview(ctx context.Context, id string) (map[string]any, error) {
	if isCandidatePreview(id) {
		return nil, apierr.New(403, "CANDIDATE_PREVIEW_READ_ONLY", "请从候选页面查看和批准发布")
	}
	row, e := s.previewRow(ctx, id)
	if e != nil {
		return nil, e
	}
	bundle, e := decode([]byte(row.String("bundle")))
	if e != nil {
		return nil, e
	}
	stale, e := s.previewStale(ctx, row, bundle)
	if e != nil {
		return nil, e
	}
	state := row.String("state")
	if row.String("expires_at") <= database.Now() {
		state = "expired"
	}
	contents, _ := value(bundle, "contents").([]any)
	result := map[string]any{"id": id, "state": state, "createdAt": row.String("created_at"), "expiresAt": row.String("expires_at"), "theme": raw(value(bundle, "theme")), "stale": stale, "contentCount": len(contents)}
	if row.String("error") != "" {
		result["error"] = row.String("error")
	}
	if row.String("published_release_id") != "" {
		result["publishedReleaseId"] = row.String("published_release_id")
	}
	return result, nil
}

type PreviewInput struct {
	PackageDigest     string   `json:"packageDigest"`
	ConfigRevision    int64    `json:"configRevision"`
	SelectionRevision int64    `json:"selectionRevision"`
	Selections        []Object `json:"selections,omitempty"`
}

func (s *Service) CreatePreview(ctx context.Context, input PreviewInput, adminOrigin string) (map[string]any, error) {
	return s.CreatePreviewAuthorized(ctx, input, adminOrigin, nil)
}
func (s *Service) CreatePreviewAuthorized(ctx context.Context, input PreviewInput, adminOrigin string, authorize func(context.Context) error) (map[string]any, error) {
	if authorize != nil {
		if e := authorize(ctx); e != nil {
			return nil, e
		}
	}
	if s.PreviewOrigin("example", adminOrigin) == "" {
		return nil, apierr.New(503, "PREVIEW_UNCONFIGURED", "网站预览尚未配置，请为预览设置独立域名后重试")
	}
	if e := s.Ensure(ctx); e != nil {
		return nil, e
	}
	if s.MakeBundle == nil {
		return nil, apierr.New(503, "PREVIEW_UNAVAILABLE", "网站预览服务尚未配置")
	}
	state, e := s.DB.One(ctx, "SELECT selected_digest,selection_revision FROM theme_state WHERE id=1")
	if e != nil {
		return nil, e
	}
	if state.String("selected_digest") != input.PackageDigest || state.Int("selection_revision") != input.SelectionRevision {
		return nil, apierr.New(409, "THEME_SELECTION_CONFLICT", "主题选择已改变，请重新读取后预览")
	}
	theme, e := s.Freeze(ctx, input.PackageDigest, &input.ConfigRevision)
	if e != nil {
		return nil, e
	}
	before, e := s.PreviewFingerprint(ctx)
	if e != nil {
		return nil, e
	}
	id, e := database.NewID()
	if e != nil {
		return nil, e
	}
	stamp := database.Now()
	identity := Object{structField("releaseId", "preview-"+id), structField("generation", 0), structField("generatedAt", stamp)}
	// Content/media preparation may use an executor; leave SQLite's writer free.
	bundle, e := s.MakeBundle(ctx, input.Selections, theme, identity, nil)
	if e != nil {
		return nil, e
	}
	bundle = set(bundle, "preview", true)
	expires := time.Now().UTC().Add(2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if authorize != nil {
			if e := authorize(ctx); e != nil {
				return e
			}
		}
		state, e := s.DB.One(ctx, "SELECT selected_digest,selection_revision FROM theme_state WHERE id=1")
		if e != nil {
			return e
		}
		current, e := s.PreviewFingerprint(ctx)
		if e != nil {
			return e
		}
		_, config, e := s.themeRow(ctx, input.PackageDigest)
		if e != nil {
			return e
		}
		if state.String("selected_digest") != input.PackageDigest || state.Int("selection_revision") != input.SelectionRevision || config.Int("revision") != input.ConfigRevision || current != before {
			return apierr.New(409, "THEME_PREVIEW_STALE", "内容或外观已改变，请重新预览后发布")
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO theme_previews(id,bundle,base_fingerprint,selection_revision,package_digest,config_revision,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?)", id, string(raw(bundle)), before, input.SelectionRevision, input.PackageDigest, input.ConfigRevision, stamp, expires); e != nil {
			return e
		}
		if p := security.FromContext(ctx); p != nil && p.AgentGrantID != "" {
			if s.Security == nil {
				return apierr.New(503, "AGENT_AUTH_UNAVAILABLE", "预览授权服务尚未配置")
			}
			if e = s.Security.BindAgentJob(ctx, p, "theme-preview", id); e != nil {
				return e
			}
		}
		return s.audit(ctx, "theme.preview", id)
	})
	if e != nil {
		return nil, e
	}
	return s.Preview(ctx, id)
}
func (s *Service) RunPreviewJob(ctx context.Context, owns func() bool) (bool, error) {
	if s.Build == nil {
		return false, nil
	}
	if e := s.ensureExtensions(ctx); e != nil {
		return false, e
	}
	if _, e := s.DB.Exec(ctx, "UPDATE theme_previews SET state='expired' WHERE expires_at<=? AND state IN ('queued','building','ready')", database.Now()); e != nil {
		return false, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM theme_previews WHERE state IN ('queued','building') ORDER BY created_at LIMIT 1")
	if e != nil || row == nil {
		return false, e
	}
	if _, e = s.DB.Exec(ctx, "UPDATE theme_previews SET state='building',error=NULL WHERE id=? AND state IN ('queued','building')", row.String("id")); e != nil {
		return false, e
	}
	if s.Security != nil {
		machine, err := s.Security.RecheckAgentJob(ctx, nil, "theme-preview", row.String("id"))
		if err != nil {
			_, saveErr := s.DB.Exec(ctx, "UPDATE theme_previews SET state='failed',error='AI 授权已失效，请重新生成预览' WHERE id=?", row.String("id"))
			return true, saveErr
		}
		if machine != nil {
			ctx = security.WithPrincipal(ctx, machine)
		}
	} else {
		link, err := s.DB.One(ctx, "SELECT 1 FROM agent_job_grants WHERE kind='theme-preview' AND job_id=?", row.String("id"))
		if err != nil {
			return true, err
		}
		if link != nil {
			return true, apierr.New(503, "AGENT_AUTH_UNAVAILABLE", "预览授权服务尚未配置")
		}
	}
	bundle, e := decode([]byte(row.String("bundle")))
	if e != nil {
		return true, e
	}
	root := s.DataDir
	if root == "" {
		root = filepath.Dir(s.Root)
	}
	artifact, e := s.Build(ctx, bundle, filepath.Join(root, "previews", row.String("id")))
	if owns != nil && !owns() {
		return true, nil
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if e != nil {
		if typed, ok := e.(*apierr.Error); ok && in(typed.Code, "EXECUTOR_UNKNOWN", "EXECUTOR_UNAVAILABLE") {
			return true, e
		}
		_, saveErr := s.DB.Exec(ctx, "UPDATE theme_previews SET state='failed',error=? WHERE id=? AND state='building'", "预览构建未完成，请检查主题后重新生成", row.String("id"))
		return true, saveErr
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if s.Security != nil {
			if _, e := s.Security.RecheckAgentJob(ctx, nil, "theme-preview", row.String("id")); e != nil {
				_, saveErr := s.DB.Exec(ctx, "UPDATE theme_previews SET state='failed',error='AI 授权已失效，请重新生成预览' WHERE id=?", row.String("id"))
				return saveErr
			}
		}
		current, e := s.previewRow(ctx, row.String("id"))
		if e != nil {
			return e
		}
		withdrawn, e := s.containsWithdrawn(ctx, bundle)
		if e != nil {
			return e
		}
		if current.String("state") == "expired" || withdrawn {
			_, e = s.DB.Exec(ctx, "UPDATE theme_previews SET state='expired',error='预览内容已撤回，请重新生成' WHERE id=?", row.String("id"))
			return e
		}
		if row.String("expires_at") <= database.Now() {
			_, e = s.DB.Exec(ctx, "UPDATE theme_previews SET state='expired' WHERE id=?", row.String("id"))
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE theme_previews SET state='ready',artifact_dir=? WHERE id=? AND state='building'", artifact.Directory, row.String("id"))
		return e
	})
	return true, e
}
func (s *Service) PublishPreview(ctx context.Context, id string, targets []string) (Object, error) {
	if isCandidatePreview(id) {
		return nil, apierr.New(403, "CANDIDATE_PREVIEW_READ_ONLY", "请从候选页面查看和批准发布")
	}
	if s.PersistRelease == nil || s.ReleaseIdentity == nil {
		return nil, apierr.New(503, "PUBLISHING_UNAVAILABLE", "发布服务尚未配置")
	}
	var result Object
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.previewRow(ctx, id)
		if e != nil {
			return e
		}
		if row.String("published_release_id") != "" {
			release, e := s.DB.One(ctx, "SELECT id,generation,targets FROM releases WHERE id=?", row.String("published_release_id"))
			if e != nil {
				return e
			}
			var previous []string
			if e = json.Unmarshal([]byte(release.String("targets")), &previous); e != nil {
				return e
			}
			a, b := append([]string{}, targets...), append([]string{}, previous...)
			sort.Strings(a)
			sort.Strings(b)
			if strings.Join(a, "\x00") != strings.Join(b, "\x00") {
				return apierr.New(409, "THEME_PREVIEW_ALREADY_PUBLISHED", "此预览已用于发布，若需修改发布目标请重新预览")
			}
			result = Object{structField("releaseId", release.String("id")), structField("generation", release.Int("generation"))}
			return nil
		}
		if row.String("expires_at") <= database.Now() {
			return apierr.New(409, "THEME_PREVIEW_EXPIRED", "预览已过期，请重新生成")
		}
		if row.String("state") != "ready" || row.String("artifact_dir") == "" {
			return apierr.New(409, "THEME_PREVIEW_NOT_READY", "请等待预览成功后再发布")
		}
		frozen, e := decode([]byte(row.String("bundle")))
		if e != nil {
			return e
		}
		stale, e := s.previewStale(ctx, row, frozen)
		if e != nil {
			return e
		}
		if stale {
			return apierr.New(409, "THEME_PREVIEW_STALE", "内容或外观已改变，请重新预览后发布")
		}
		revision := row.Int("config_revision")
		theme, e := s.Freeze(ctx, row.String("package_digest"), &revision)
		if e != nil {
			return e
		}
		if !same(theme, value(frozen, "theme")) {
			return apierr.New(409, "THEME_PREVIEW_STALE", "主题构建环境已改变，请重新预览")
		}
		identity, e := s.ReleaseIdentity(ctx)
		if e != nil {
			return e
		}
		bundle := omit(frozen, "preview")
		for _, f := range identity {
			bundle = set(bundle, f.Name, f.Value)
		}
		result, e = s.PersistRelease(ctx, bundle, targets)
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE theme_state SET published_snapshot=? WHERE id=1", string(raw(theme))); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE theme_previews SET published_release_id=? WHERE id=?", text(result, "releaseId"), id); e != nil {
			return e
		}
		return s.audit(ctx, "theme.publish", text(result, "releaseId"))
	})
	return result, e
}
func token() string {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func (s *Service) PreviewAccess(ctx context.Context, id, adminOrigin string) (map[string]any, error) {
	if isCandidatePreview(id) {
		return nil, apierr.New(403, "CANDIDATE_PREVIEW_READ_ONLY", "请从候选页面查看和批准发布")
	}
	row, e := s.previewRow(ctx, id)
	if e != nil {
		return nil, e
	}
	origin := s.PreviewOrigin(id, adminOrigin)
	if origin == "" {
		return nil, apierr.New(503, "PREVIEW_UNCONFIGURED", "请先配置独立的网站预览域名")
	}
	if row.String("state") != "ready" || row.String("artifact_dir") == "" || row.String("expires_at") <= database.Now() {
		return nil, apierr.New(409, "THEME_PREVIEW_NOT_READY", "预览尚未可用或已过期，请重新生成")
	}
	bundle, e := decode([]byte(row.String("bundle")))
	if e != nil {
		return nil, e
	}
	withdrawn, e := s.containsWithdrawn(ctx, bundle)
	if e != nil {
		return nil, e
	}
	if withdrawn {
		return nil, apierr.New(409, "THEME_PREVIEW_STALE", "预览包含已撤回内容，请重新生成")
	}
	ticket := token()
	expires := time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05.000Z")
	if _, e = s.DB.Exec(ctx, "INSERT INTO theme_preview_tickets VALUES(?,?,?)", hash([]byte(ticket)), id, expires); e != nil {
		return nil, e
	}
	return map[string]any{"url": origin + "/__preview/enter?ticket=" + url.QueryEscape(ticket), "expiresAt": expires}, nil
}
func (s *Service) ExchangePreviewTicket(ctx context.Context, ticket, origin string) (string, string, error) {
	var session, expires string
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT preview_id,expires_at FROM theme_preview_tickets WHERE token_hash=?", hash([]byte(ticket)))
		if e != nil {
			return e
		}
		if row == nil || row.String("expires_at") <= database.Now() || s.PreviewOrigin(row.String("preview_id"), "") != origin {
			return apierr.New(401, "PREVIEW_ACCESS_EXPIRED", "预览入口已过期，请从工作台重新打开")
		}
		preview, e := s.previewRow(ctx, row.String("preview_id"))
		if e != nil {
			return e
		}
		if preview.String("state") != "ready" || preview.String("expires_at") <= database.Now() {
			return apierr.New(401, "PREVIEW_ACCESS_EXPIRED", "预览已结束，请重新生成")
		}
		if _, e = s.DB.Exec(ctx, "DELETE FROM theme_preview_tickets WHERE token_hash=?", hash([]byte(ticket))); e != nil {
			return e
		}
		session = token()
		expires = time.Now().UTC().Add(15 * time.Minute).Format("2006-01-02T15:04:05.000Z")
		if preview.String("expires_at") < expires {
			expires = preview.String("expires_at")
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO theme_preview_sessions VALUES(?,?,?)", hash([]byte(session)), preview.String("id"), expires)
		return e
	})
	return session, expires, e
}
func (s *Service) AuthenticatedPreview(ctx context.Context, token, origin string) (string, string, error) {
	if token == "" || len(token) > 100 {
		return "", "", nil
	}
	session, e := s.DB.One(ctx, "SELECT preview_id,expires_at FROM theme_preview_sessions WHERE token_hash=?", hash([]byte(token)))
	if e != nil {
		return "", "", e
	}
	if session == nil || session.String("expires_at") <= database.Now() || s.PreviewOrigin(session.String("preview_id"), "") != origin {
		return "", "", nil
	}
	row, e := s.previewRow(ctx, session.String("preview_id"))
	if e != nil {
		return "", "", e
	}
	if row.String("state") != "ready" || row.String("expires_at") <= database.Now() || row.String("artifact_dir") == "" {
		return "", "", nil
	}
	bundle, e := decode([]byte(row.String("bundle")))
	if e != nil {
		return "", "", e
	}
	withdrawn, e := s.containsWithdrawn(ctx, bundle)
	if e != nil {
		return "", "", e
	}
	if withdrawn {
		return "", "", nil
	}
	return row.String("id"), row.String("artifact_dir"), nil
}
func (s *Service) Screenshot(ctx context.Context, digest string) ([]byte, string, error) {
	if _, _, e := s.themeRow(ctx, digest); e != nil {
		return nil, "", e
	}
	pkg, e := s.ReadPackage(ctx, digest)
	if e != nil {
		return nil, "", e
	}
	name := strings.TrimPrefix(text(pkg.Manifest, "screenshot"), "./")
	if name == "" {
		return nil, "", apierr.New(404, "NOT_FOUND", "主题未提供截图")
	}
	b, e := os.ReadFile(filepath.Join(pkg.Directory, name))
	if e != nil {
		return nil, "", e
	}
	if len(b) > 4<<20 {
		return nil, "", errorCode("THEME_SCREENSHOT_INVALID", "主题截图超过大小限制")
	}
	mime := ""
	if len(b) >= 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n" {
		mime = "image/png"
	}
	if len(b) >= 3 && b[0] == 255 && b[1] == 216 && b[2] == 255 {
		mime = "image/jpeg"
	}
	if len(b) >= 30 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		mime = "image/webp"
	}
	if mime == "" {
		return nil, "", errorCode("THEME_SCREENSHOT_INVALID", "主题截图必须是 PNG、JPEG 或 WebP 图片")
	}
	return b, mime, nil
}

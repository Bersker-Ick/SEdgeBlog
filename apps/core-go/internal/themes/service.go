// Package themes preserves immutable theme packages, versioned appearance
// drafts, and the explicitly previewed publishing snapshot.
package themes

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	buildservice "github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Service struct {
	// CandidatePreviewCheck performs local expiry, baseline and grant checks.
	CandidatePreviewCheck                                                  func(context.Context, string) error
	Security                                                               *security.Service
	DB                                                                     *database.Store
	Root, BuiltinRoot, RuntimeDigest, DataDir, PreviewPattern, AdminOrigin string
	Parse                                                                  func(string, any) (Object, error)
	Executors                                                              *executor.Manager
	Build                                                                  func(context.Context, Object, string) (*buildservice.Artifact, error)
	MakeBundle                                                             func(context.Context, []Object, Object, Object, Object) (Object, error)
	ReleaseIdentity                                                        func(context.Context) (Object, error)
	PersistRelease                                                         func(context.Context, Object, []string) (Object, error)
	ExtensionsFingerprint                                                  func(context.Context) (string, error)
	EnsureExtensions                                                       func(context.Context) error
	mu                                                                     sync.Mutex
	initialized                                                            bool
}

func (s *Service) parse(name string, v any) (Object, error) {
	if s.Parse != nil {
		return s.Parse(name, v)
	}
	return contracts.ParseObject(name, v)
}
func (s *Service) audit(ctx context.Context, action, subject string) error {
	auditID, e := database.NewID()
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, action, subject, database.Now())
	return e
}
func (s *Service) Ensure(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initialized {
		return nil
	}
	if e := os.MkdirAll(s.Root, 0700); e != nil {
		return e
	}
	state, e := s.DB.One(ctx, "SELECT * FROM theme_state WHERE id=1")
	if e != nil {
		return e
	}
	if state == nil {
		collision, e := s.DB.One(ctx, `SELECT c.id FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.selected_revision WHERE c.withdrawn=0 AND (json_extract(r.value,'$.path')='/_themes' OR json_extract(r.value,'$.path') GLOB '/_themes/*') UNION SELECT path FROM redirects WHERE path='/_themes' OR path GLOB '/_themes/*' LIMIT 1`)
		if e != nil {
			return e
		}
		if collision != nil {
			return apierr.New(409, "THEME_ROUTE_CONFLICT", "已有公开内容使用了主题资源地址 /_themes，请先处理地址冲突再启用主题系统")
		}
	}
	packages := []*Package{}
	if s.BuiltinRoot != "" {
		for _, name := range []string{"paper", "column", "dream"} {
			source := filepath.Join(s.BuiltinRoot, name)
			files, e := packageInventory(source, true)
			if e != nil {
				return e
			}
			digest := hash(packageFilesJSON(files))
			row, e := s.DB.One(ctx, "SELECT package_digest FROM themes WHERE package_digest=?", digest)
			if e != nil {
				return e
			}
			if row != nil {
				pkg, e := s.ReadPackage(ctx, digest)
				if e != nil {
					return e
				}
				packages = append(packages, pkg)
				continue
			}
			builtin, e := database.NewID()
			if e != nil {
				return e
			}
			path := filepath.Join(s.Root, ".builtin-"+builtin+".zip")
			if e = s.packBuiltin(source, path); e != nil {
				os.Remove(path)
				return e
			}
			pkg, e := s.storeArchive(ctx, path, true)
			os.Remove(path)
			if e != nil {
				return e
			}
			packages = append(packages, pkg)
		}
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		for _, pkg := range packages {
			if e := s.register(ctx, pkg, true, "bundled"); e != nil {
				return e
			}
		}
		paper, e := s.DB.One(ctx, "SELECT package_digest FROM themes WHERE theme_id='sedge.paper' AND builtin=1 ORDER BY installed_at LIMIT 1")
		if e != nil {
			return e
		}
		if paper == nil {
			return apierr.New(503, "BUILTIN_THEME_MISSING", "内置主题缺失，请恢复安装文件")
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO theme_state(id,selected_digest) VALUES(1,?)", paper.String("package_digest")); e != nil {
			return e
		}
		current, e := s.DB.One(ctx, "SELECT published_snapshot FROM theme_state WHERE id=1")
		if e != nil {
			return e
		}
		if current.String("published_snapshot") != "" {
			return nil
		}
		pkg, e := s.ReadPackage(ctx, paper.String("package_digest"))
		if e != nil {
			return e
		}
		initial, e := s.DB.One(ctx, "SELECT revision,options FROM theme_configs WHERE package_digest=? ORDER BY revision LIMIT 1", pkg.Digest)
		if e != nil {
			return e
		}
		options, e := decode([]byte(initial.String("options")))
		if e != nil {
			return e
		}
		baseline, e := s.snapshot(pkg, initial.Int("revision"), options)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE theme_state SET published_snapshot=? WHERE id=1 AND published_snapshot IS NULL", string(raw(baseline)))
		return e
	})
	if e == nil {
		s.initialized = true
	}
	return e
}
func (s *Service) register(ctx context.Context, pkg *Package, builtin bool, trustedBy string) error {
	conflict, e := s.DB.One(ctx, "SELECT package_digest FROM themes WHERE theme_id=? AND version=?", text(pkg.Manifest, "id"), text(pkg.Manifest, "version"))
	if e != nil {
		return e
	}
	if conflict != nil && conflict.String("package_digest") != pkg.Digest {
		return apierr.New(409, "THEME_VERSION_CONFLICT", "这个主题版本已安装了不同内容，请使用新的版本号")
	}
	_, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO themes(package_digest,theme_id,version,manifest,settings_schema,installed_at,builtin,trusted_by) VALUES(?,?,?,?,?,?,?,?)", pkg.Digest, text(pkg.Manifest, "id"), text(pkg.Manifest, "version"), string(raw(pkg.Manifest)), string(raw(pkg.Settings)), database.Now(), builtin, trustedBy)
	if e != nil {
		return e
	}
	config, e := s.DB.One(ctx, "SELECT revision FROM theme_configs WHERE package_digest=? LIMIT 1", pkg.Digest)
	if e != nil || config != nil {
		return e
	}
	options, e := ValidateOptions(pkg.Settings, Object{})
	if e != nil {
		return e
	}
	properties, _ := object(value(pkg.Settings, "properties"))
	if builtin && text(pkg.Manifest, "id") == "sedge.paper" && exists(properties, "accent") {
		settings, e := s.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
		if e != nil {
			return e
		}
		if settings != nil {
			legacy, e := decode([]byte(settings.String("value")))
			if e != nil {
				return e
			}
			if text(legacy, "accent") != "" {
				options = set(options, "accent", value(legacy, "accent"))
			}
		}
	}
	options, e = ValidateOptions(pkg.Settings, options)
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO theme_configs VALUES(?,1,?,?)", pkg.Digest, string(raw(options)), database.Now())
	return e
}
func (s *Service) themeRow(ctx context.Context, digest string) (database.Row, database.Row, error) {
	if _, e := s.ArchivePath(digest); e != nil {
		return nil, nil, e
	}
	theme, e := s.DB.One(ctx, "SELECT * FROM themes WHERE package_digest=?", digest)
	if e != nil {
		return nil, nil, e
	}
	if theme == nil {
		return nil, nil, apierr.New(404, "THEME_NOT_FOUND", "主题不存在，请重新选择")
	}
	config, e := s.DB.One(ctx, "SELECT revision,options FROM theme_configs WHERE package_digest=? ORDER BY revision DESC LIMIT 1", digest)
	return theme, config, e
}
func (s *Service) Installed(ctx context.Context, digest string) (map[string]any, error) {
	theme, config, e := s.themeRow(ctx, digest)
	if e != nil {
		return nil, e
	}
	manifest, e := decode([]byte(theme.String("manifest")))
	if e != nil {
		return nil, e
	}
	out := map[string]any{"packageDigest": digest, "manifest": json.RawMessage(theme.String("manifest")), "settingsSchema": json.RawMessage(theme.String("settings_schema")), "installedAt": theme.String("installed_at"), "builtin": theme.Bool("builtin"), "enabled": theme.Bool("enabled"), "config": map[string]any{"revision": config.Int("revision"), "options": json.RawMessage(config.String("options"))}}
	if text(manifest, "screenshot") != "" {
		out["screenshotUrl"] = "/api/admin/themes/" + digest + "/screenshot"
	}
	return out, nil
}
func (s *Service) snapshot(pkg *Package, revision int64, options Object) (Object, error) {
	options, e := ValidateOptions(pkg.Settings, options)
	if e != nil {
		return nil, e
	}
	return s.parse("ThemeSnapshotSchema", Object{structField("id", value(pkg.Manifest, "id")), structField("version", value(pkg.Manifest, "version")), structField("packageDigest", pkg.Digest), structField("themeApiVersion", "1.0.0"), structField("settingsSchemaVersion", value(pkg.Manifest, "settingsSchemaVersion")), structField("configRevision", revision), structField("options", options), structField("runtimeDigest", s.RuntimeDigest)})
}
func (s *Service) Freeze(ctx context.Context, digest string, revision *int64) (Object, error) {
	theme, config, e := s.themeRow(ctx, digest)
	if e != nil {
		return nil, e
	}
	if !theme.Bool("enabled") {
		return nil, apierr.New(409, "THEME_DISABLED", "这个主题已卸载，请重新安装后使用")
	}
	if revision != nil && *revision != config.Int("revision") {
		return nil, apierr.New(409, "THEME_CONFIG_CONFLICT", "主题配置已在其他窗口修改，请读取最新配置后重试")
	}
	pkg, e := s.ReadPackage(ctx, digest)
	if e != nil {
		return nil, e
	}
	options, e := decode([]byte(config.String("options")))
	if e != nil {
		return nil, e
	}
	return s.snapshot(pkg, config.Int("revision"), options)
}
func (s *Service) Publishing(ctx context.Context) (Object, error) {
	if e := s.Ensure(ctx); e != nil {
		return nil, e
	}
	state, e := s.DB.One(ctx, "SELECT published_snapshot FROM theme_state WHERE id=1")
	if e != nil {
		return nil, e
	}
	saved, e := decode([]byte(state.String("published_snapshot")))
	if e != nil {
		return nil, e
	}
	snapshot, e := s.parse("ThemeSnapshotSchema", saved)
	if e != nil {
		return nil, e
	}
	pkg, e := s.ReadPackage(ctx, text(snapshot, "packageDigest"))
	if e != nil {
		return nil, e
	}
	if _, e = ValidateOptions(pkg.Settings, value(snapshot, "options")); e != nil {
		return nil, e
	}
	return snapshot, nil
}
func (s *Service) AssertPublishingCompatibility(ctx context.Context, theme, extensions Object) error {
	if text(theme, "runtimeDigest") != s.RuntimeDigest && (s.Executors == nil || !s.Executors.HasHistoricalBuildRuntime(text(theme, "runtimeDigest"))) {
		return apierr.New(409, "THEME_RUNTIME_UPGRADE_REQUIRED", "构建环境已升级，请在外观中重新生成预览并发布，再发布内容")
	}
	pkg, e := s.ReadPackage(ctx, text(theme, "packageDigest"))
	if e != nil {
		return e
	}
	supported, _ := value(pkg.Manifest, "capabilities").([]any)
	required, _ := value(extensions, "capabilities").([]any)
	for _, v := range required {
		capability, _ := stringOf(v)
		if len(capability) < 11 || capability[:11] != "collection:" {
			continue
		}
		found := false
		for _, got := range supported {
			if same(v, got) {
				found = true
			}
		}
		if !found {
			return apierr.New(409, "THEME_CAPABILITY_REQUIRED", "当前主题不支持已启用的内容集合，请选择新版主题并预览后发布")
		}
	}
	return nil
}
func (s *Service) State(ctx context.Context, adminOrigin string) (map[string]any, error) {
	if e := s.Ensure(ctx); e != nil {
		return nil, e
	}
	state, e := s.DB.One(ctx, "SELECT * FROM theme_state WHERE id=1")
	if e != nil {
		return nil, e
	}
	rows, e := s.DB.Query(ctx, "SELECT package_digest FROM themes ORDER BY builtin DESC,installed_at,theme_id,version")
	if e != nil {
		return nil, e
	}
	themes := []any{}
	for _, r := range rows {
		t, e := s.Installed(ctx, r.String("package_digest"))
		if e != nil {
			return nil, e
		}
		themes = append(themes, t)
	}
	rows, e = s.DB.Query(ctx, `SELECT d.target,d.release_id,d.state,r.bundle FROM deployments d JOIN releases r ON r.id=d.release_id WHERE d.state='succeeded' AND d.generation=(SELECT max(d2.generation) FROM deployments d2 WHERE d2.target=d.target AND d2.state='succeeded') ORDER BY d.target`)
	if e != nil {
		return nil, e
	}
	current := []any{}
	for _, r := range rows {
		bundle, e := decode([]byte(r.String("bundle")))
		if e != nil {
			return nil, e
		}
		current = append(current, map[string]any{"target": r.String("target"), "releaseId": r.String("release_id"), "state": r.String("state"), "theme": raw(value(bundle, "theme"))})
	}
	rows, e = s.DB.Query(ctx, "SELECT id,created_at,bundle FROM releases ORDER BY generation DESC LIMIT 100")
	if e != nil {
		return nil, e
	}
	history := []any{}
	for _, r := range rows {
		bundle, e := decode([]byte(r.String("bundle")))
		if e != nil {
			return nil, e
		}
		if exists(bundle, "theme") {
			history = append(history, map[string]any{"releaseId": r.String("id"), "createdAt": r.String("created_at"), "theme": raw(value(bundle, "theme"))})
		}
	}
	return map[string]any{"themes": themes, "selectedDigest": state.String("selected_digest"), "selectionRevision": state.Int("selection_revision"), "current": current, "history": history, "previewAvailable": s.PreviewOrigin("example", adminOrigin) != ""}, nil
}
func (s *Service) Select(ctx context.Context, digest string, baseRevision int64) (map[string]any, error) {
	if e := s.Ensure(ctx); e != nil {
		return nil, e
	}
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT selection_revision FROM theme_state WHERE id=1")
		if e != nil {
			return e
		}
		if row.Int("selection_revision") != baseRevision {
			return apierr.New(409, "THEME_SELECTION_CONFLICT", "外观选择已在其他窗口改变，请重新读取后选择")
		}
		if _, e = s.Freeze(ctx, digest, nil); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE theme_state SET selected_digest=?,selection_revision=selection_revision+1 WHERE id=1", digest); e != nil {
			return e
		}
		return s.audit(ctx, "theme.select", digest)
	})
	if e != nil {
		return nil, e
	}
	return s.State(ctx, "")
}
func (s *Service) SaveConfig(ctx context.Context, digest string, baseRevision int64, input any) (map[string]any, error) {
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		theme, config, e := s.themeRow(ctx, digest)
		if e != nil {
			return e
		}
		if !theme.Bool("enabled") {
			return apierr.New(409, "THEME_DISABLED", "这个主题已卸载，请重新安装后使用")
		}
		if config.Int("revision") != baseRevision {
			return apierr.New(409, "THEME_CONFIG_CONFLICT", "主题配置已在其他窗口修改，请读取最新配置后合并")
		}
		schema, e := decode([]byte(theme.String("settings_schema")))
		if e != nil {
			return e
		}
		options, e := ValidateOptions(schema, input)
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO theme_configs VALUES(?,?,?,?)", digest, baseRevision+1, string(raw(options)), database.Now()); e != nil {
			return e
		}
		return s.audit(ctx, "theme.configure", digest)
	})
	if e != nil {
		return nil, e
	}
	return s.Installed(ctx, digest)
}
func (s *Service) Install(ctx context.Context, archive, trustedBy string, authorize func(context.Context) error) (map[string]any, error) {
	return s.InstallExpected(ctx, archive, trustedBy, "", authorize)
}
func (s *Service) InstallExpected(ctx context.Context, archive, trustedBy, expectedDigest string, authorize func(context.Context) error) (map[string]any, error) {
	if authorize != nil {
		if e := authorize(ctx); e != nil {
			return nil, e
		}
	}
	if e := s.Ensure(ctx); e != nil {
		return nil, e
	}
	pkg, e := s.storeArchiveExpected(ctx, archive, true, expectedDigest)
	if e != nil {
		return nil, e
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if authorize != nil {
			if e := authorize(ctx); e != nil {
				return e
			}
		}
		if e := s.register(ctx, pkg, false, trustedBy); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "UPDATE themes SET enabled=1,trusted_by=? WHERE package_digest=?", trustedBy, pkg.Digest); e != nil {
			return e
		}
		return s.audit(ctx, "theme.install", pkg.Digest)
	})
	if e != nil {
		return nil, e
	}
	return s.Installed(ctx, pkg.Digest)
}
func (s *Service) CopyConfig(ctx context.Context, digest, fromDigest string, baseRevision int64) (map[string]any, error) {
	return s.CopyConfigRevision(ctx, digest, fromDigest, -1, baseRevision)
}
func (s *Service) CopyConfigRevision(ctx context.Context, digest, fromDigest string, sourceRevision, baseRevision int64) (map[string]any, error) {
	var result map[string]any
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		_, from, e := s.themeRow(ctx, fromDigest)
		if e != nil {
			return e
		}
		if sourceRevision >= 0 && from.Int("revision") != sourceRevision {
			return apierr.New(409, "THEME_CONFIG_CONFLICT", "来源配置已修改，请重新准备更新计划")
		}
		to, _, e := s.themeRow(ctx, digest)
		if e != nil {
			return e
		}
		schema, e := decode([]byte(to.String("settings_schema")))
		if e != nil {
			return e
		}
		previous, e := decode([]byte(from.String("options")))
		if e != nil {
			return e
		}
		options, reset, e := MigrateOptions(schema, previous)
		if e != nil {
			return e
		}
		theme, e := s.SaveConfig(ctx, digest, baseRevision, options)
		if e != nil {
			return e
		}
		result = map[string]any{"theme": theme, "resetFields": reset}
		return nil
	})
	return result, e
}
func (s *Service) Disable(ctx context.Context, digest string) error {
	if e := s.Ensure(ctx); e != nil {
		return e
	}
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		state, e := s.DB.One(ctx, "SELECT selected_digest FROM theme_state WHERE id=1")
		if e != nil {
			return e
		}
		if _, _, e = s.themeRow(ctx, digest); e != nil {
			return e
		}
		if state.String("selected_digest") == digest {
			return apierr.New(409, "THEME_SELECTED", "请先选择另一个主题，再卸载此主题")
		}
		if _, e = s.DB.Exec(ctx, "UPDATE themes SET enabled=0 WHERE package_digest=?", digest); e != nil {
			return e
		}
		return s.audit(ctx, "theme.disable", digest)
	})
}
func (s *Service) Restore(ctx context.Context, releaseID string, baseRevision int64) (map[string]any, error) {
	if e := s.Ensure(ctx); e != nil {
		return nil, e
	}
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		state, e := s.DB.One(ctx, "SELECT selection_revision FROM theme_state WHERE id=1")
		if e != nil {
			return e
		}
		if state.Int("selection_revision") != baseRevision {
			return apierr.New(409, "THEME_SELECTION_CONFLICT", "外观选择已在其他窗口改变，请重新读取后恢复")
		}
		row, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", releaseID)
		if e != nil {
			return e
		}
		if row == nil {
			return apierr.New(404, "NOT_FOUND", "发布记录不存在")
		}
		bundle, e := decode([]byte(row.String("bundle")))
		if e != nil {
			return e
		}
		snapshot, ok := object(value(bundle, "theme"))
		if !ok {
			return apierr.New(409, "LEGACY_THEME_UNAVAILABLE", "此历史发布未记录主题包，请手动选择内置主题")
		}
		digest := text(snapshot, "packageDigest")
		if _, e = s.ReadPackage(ctx, digest); e != nil {
			return e
		}
		_, config, e := s.themeRow(ctx, digest)
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE themes SET enabled=1 WHERE package_digest=?", digest); e != nil {
			return e
		}
		if _, e = s.SaveConfig(ctx, digest, config.Int("revision"), value(snapshot, "options")); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE theme_state SET selected_digest=?,selection_revision=selection_revision+1 WHERE id=1", digest); e != nil {
			return e
		}
		return s.audit(ctx, "theme.restore-draft", releaseID)
	})
	if e != nil {
		return nil, e
	}
	return s.State(ctx, "")
}

package extensions

import (
	"context"
	"encoding/json"
	"net/mail"
	"net/url"
	"strconv"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/analytics"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/notifications"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Options struct {
	AIAPIKey string
	Request  Requester
}
type Service struct {
	DB        *database.Store
	Security  *security.Service
	Content   *content.Service
	Analytics *analytics.Service
	Mailer    *notifications.Service
	Options   Options
}
type Plugin struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Version      string         `json:"version"`
	Capabilities []string       `json:"capabilities"`
	Enabled      bool           `json:"enabled"`
	Revision     int64          `json:"revision"`
	Settings     map[string]any `json:"settings"`
	Configured   bool           `json:"configured"`
}

var registry = map[string]Plugin{
	"links":   {Name: "友链", Description: "整理朋友的网站并发布友链目录", Capabilities: []string{"content:link", "collection:links"}},
	"moments": {Name: "瞬间", Description: "记录短篇动态", Capabilities: []string{"content:moment", "collection:moments"}},
	"photos":  {Name: "相册", Description: "整理照片与相册", Capabilities: []string{"content:album", "collection:photos"}},
	"feeds":   {Name: "订阅源", Description: "收集朋友网站的公开更新", Capabilities: []string{"collection:feeds", "task:feed.refresh"}},
	"ai":      {Name: "文章摘要", Description: "基于选定修订生成摘要草稿", Capabilities: []string{"task:ai.summarize"}},
	"mail":    {Name: "邮件订阅", Description: "确认订阅后接收新文章通知", Capabilities: []string{"subscription", "task:mail.send"}},
	"music":   {Name: "音乐", Description: "配置读者可以主动播放的曲目", Capabilities: []string{"music"}},
}

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }
func obj(v any) map[string]any              { r, _ := v.(map[string]any); return r }
func arr(v any) []any                       { r, _ := v.([]any); return r }
func number(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
func parse(schema string, v any) (map[string]any, error) {
	p, e := contracts.Parse(schema, v)
	if e != nil {
		return nil, e
	}
	return obj(contracts.Plain(p)), nil
}
func decode(s string) map[string]any {
	var v map[string]any
	_ = json.Unmarshal([]byte(s), &v)
	return v
}
func encode(v any) string { b, _ := json.Marshal(v); return string(b) }
func (s *Service) audit(ctx context.Context, action, id string) error {
	auditID, e := database.NewID()
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, action, id, database.Now())
	return e
}
func (s *Service) InvalidatePreviews(ctx context.Context) error {
	_, e := s.DB.Exec(ctx, "UPDATE theme_previews SET state='expired',expires_at=?,error='扩展内容或配置已改变，请重新预览' WHERE state IN ('queued','building','ready'); DELETE FROM theme_preview_tickets; DELETE FROM theme_preview_sessions", database.Now())
	return e
}
func (s *Service) Ensure(ctx context.Context) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		defaults, e := parse("PluginSettingsSchema", map[string]any{})
		if e != nil {
			return e
		}
		for id := range registry {
			if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO plugins(id,version,enabled,revision,settings,updated_at) VALUES(?,'1.0.0',0,1,?,?)", id, encode(defaults), database.Now()); e != nil {
				return e
			}
			r, e := s.DB.One(ctx, "SELECT * FROM plugins WHERE id=?", id)
			if e != nil {
				return e
			}
			if r.String("version") == "1.0.0" {
				continue
			}
			parts := strings.Split(r.String("version"), ".")
			valid := len(parts) == 3
			previous := []int{0, 0, 0}
			for i, p := range parts {
				v, e := strconv.Atoi(p)
				if e != nil || i >= 3 || v < 0 {
					valid = false
					break
				}
				previous[i] = v
			}
			if !valid || previous[0] >= 1 {
				return apierr.New(503, "PLUGIN_VERSION_UNSUPPORTED", "扩展数据版本较新，请恢复对应核心版本")
			}
			settings, e := parse("PluginSettingsSchema", decode(r.String("settings")))
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO plugin_revisions VALUES(?,?,?,?,?,?)", id, r.Int("revision"), r.String("version"), r.Int("enabled"), r.String("settings"), database.Now()); e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "UPDATE plugins SET version='1.0.0',revision=revision+1,settings=?,updated_at=? WHERE id=?", encode(settings), database.Now(), id); e != nil {
				return e
			}
			if e = s.InvalidatePreviews(ctx); e != nil {
				return e
			}
		}
		return nil
	})
}
func (s *Service) configured(id string, p map[string]any) bool {
	if id == "ai" {
		return s.Options.AIAPIKey != "" && str(p, "endpoint") != "" && str(p, "model") != ""
	}
	if id == "mail" {
		return s.Mailer != nil && s.Mailer.Options.Host != "" && s.Mailer.Options.Port > 0 && str(p, "from") != "" && (s.Mailer.Options.Username == "" || s.Mailer.Options.Password != "")
	}
	return true
}
func (s *Service) ListPlugins(ctx context.Context) ([]Plugin, error) {
	if e := s.Ensure(ctx); e != nil {
		return nil, e
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM plugins ORDER BY id")
	if e != nil {
		return nil, e
	}
	out := []Plugin{}
	for _, r := range rows {
		p, ok := registry[r.String("id")]
		if !ok {
			return nil, apierr.New(503, "PLUGIN_VERSION_UNSUPPORTED", "扩展数据版本较新，请恢复对应核心版本")
		}
		cfg, e := parse("PluginSettingsSchema", decode(r.String("settings")))
		if e != nil {
			return nil, e
		}
		p.ID, p.Version, p.Enabled, p.Revision, p.Settings, p.Configured = r.String("id"), r.String("version"), r.Bool("enabled"), r.Int("revision"), cfg, s.configured(r.String("id"), cfg)
		out = append(out, p)
	}
	return out, nil
}
func (s *Service) Plugin(ctx context.Context, id string) (*Plugin, error) {
	list, e := s.ListPlugins(ctx)
	if e != nil {
		return nil, e
	}
	for _, p := range list {
		if p.ID == id {
			return &p, nil
		}
	}
	return nil, apierr.New(404, "PLUGIN_NOT_FOUND", "扩展不存在")
}
func (s *Service) Require(ctx context.Context, id string, configured bool) (*Plugin, error) {
	p, e := s.Plugin(ctx, id)
	if e != nil {
		return nil, e
	}
	if !p.Enabled {
		return nil, apierr.New(409, "PLUGIN_DISABLED", "请先在扩展功能中启用此功能")
	}
	if configured && !p.Configured {
		return nil, apierr.New(503, "PLUGIN_UNCONFIGURED", "请先完成此功能的服务配置")
	}
	return p, nil
}
func secureAI(endpoint string) error {
	u, e := url.Parse(endpoint)
	if e != nil || u.Scheme != "https" {
		return apierr.New(400, "AI_HTTPS_REQUIRED", "摘要服务地址必须使用 HTTPS，以保护凭据和文章内容")
	}
	return nil
}
func (s *Service) UpdatePlugin(ctx context.Context, id string, raw any) (*Plugin, error) {
	if _, e := contracts.Parse("PluginIdSchema", id); e != nil {
		return nil, e
	}
	input, e := parse("PluginUpdateInputSchema", raw)
	if e != nil {
		return nil, e
	}
	var result *Plugin
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		before, e := s.Plugin(ctx, id)
		if e != nil {
			return e
		}
		if before.Revision != number(input["baseRevision"]) {
			return apierr.New(409, "REVISION_CONFLICT", "配置已改变，请重新读取后保存")
		}
		cfg := obj(input["settings"])
		if id == "ai" && str(cfg, "endpoint") != "" {
			if e = secureAI(str(cfg, "endpoint")); e != nil {
				return e
			}
		}
		if id == "mail" && str(cfg, "from") != "" {
			address, e := mail.ParseAddress(str(cfg, "from"))
			if e != nil || address.Address != str(cfg, "from") {
				return apierr.New(400, "INVALID_FROM", "请输入有效的发件邮箱")
			}
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO plugin_revisions VALUES(?,?,?,?,?,?)", id, before.Revision, before.Version, before.Enabled, encode(before.Settings), database.Now()); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE plugins SET enabled=?,revision=revision+1,settings=?,updated_at=? WHERE id=?", input["enabled"] == true, encode(cfg), database.Now(), id); e != nil {
			return e
		}
		if input["enabled"] != true {
			if _, e = s.DB.Exec(ctx, "UPDATE extension_jobs SET state='failed',error='功能已停用',lease_owner=NULL,lease_until=NULL WHERE plugin_id=? AND state='queued'", id); e != nil {
				return e
			}
		}
		if id == "mail" && input["enabled"] == true && !before.Enabled {
			rows, e := s.DB.Query(ctx, "SELECT r.id,r.bundle FROM releases r WHERE r.revoked=0 AND EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state='succeeded') AND NOT EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state!='succeeded')")
			if e != nil {
				return e
			}
			for _, r := range rows {
				if e = s.mailBaseline(ctx, r); e != nil {
					return e
				}
			}
		}
		if e = s.InvalidatePreviews(ctx); e != nil {
			return e
		}
		if e = s.audit(ctx, "plugin.update", id); e != nil {
			return e
		}
		result, e = s.Plugin(ctx, id)
		return e
	})
	return result, e
}
func (s *Service) mailBaseline(ctx context.Context, r database.Row) error {
	if _, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO mail_release_receipts VALUES(?,?)", r.String("id"), database.Now()); e != nil {
		return e
	}
	for _, v := range arr(decode(r.String("bundle"))["contents"]) {
		c := obj(v)
		if str(c, "kind") == "post" {
			if _, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO mail_notified_contents VALUES(?,?,?)", str(c, "id"), r.String("id"), database.Now()); e != nil {
				return e
			}
		}
	}
	return nil
}
func (s *Service) Freeze(ctx context.Context) (map[string]any, error) {
	plugins, e := s.ListPlugins(ctx)
	if e != nil {
		return nil, e
	}
	collections := map[string]any{}
	published := []any{}
	capabilities := []string{}
	feeds := []database.Row{}
	music := []any{}
	for _, p := range plugins {
		if !p.Enabled {
			continue
		}
		published = append(published, map[string]any{"id": p.ID, "version": p.Version, "revision": p.Revision})
		capabilities = append(capabilities, p.Capabilities...)
		switch p.ID {
		case "links", "moments", "photos", "feeds":
			collections[p.ID] = map[string]any{"title": p.Settings["title"], "pageSize": p.Settings["pageSize"]}
		}
		if p.ID == "music" {
			music = arr(p.Settings["tracks"])
		}
		if p.ID == "feeds" {
			feeds, e = s.DB.Query(ctx, "SELECT e.id,e.source_id sourceId,s.title sourceTitle,e.title,e.url,e.excerpt,e.published_at publishedAt FROM feed_entries e JOIN feed_sources s ON s.id=e.source_id WHERE s.enabled=1 ORDER BY e.published_at DESC,e.id LIMIT 1000")
			if e != nil {
				return nil, e
			}
		}
	}
	raw, e := contracts.DecodeJSON([]byte(encode(map[string]any{"schemaVersion": 1, "collections": collections, "plugins": published, "capabilities": capabilities, "feeds": feeds, "music": music})))
	if e != nil {
		return nil, e
	}
	return parse("PublishedExtensionsSchema", raw)
}
func (s *Service) Fingerprint(ctx context.Context) (map[string]any, error) {
	plugins, e := s.DB.Query(ctx, "SELECT id,version,revision,enabled FROM plugins ORDER BY id")
	if e != nil {
		return nil, e
	}
	feeds, e := s.DB.Query(ctx, "SELECT id,revision,enabled,last_fetched_at FROM feed_sources ORDER BY id")
	return map[string]any{"plugins": plugins, "feeds": feeds}, e
}
func (s *Service) ResetAfterRestore(ctx context.Context) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.DB.Exec(ctx, "DELETE FROM subscription_tokens; UPDATE extension_jobs SET state=CASE WHEN plugin_id='mail' THEN 'unknown' ELSE 'failed' END,error='从备份恢复，需人工核对后处理',lease_owner=NULL,lease_until=NULL WHERE state IN ('queued','running')"); e != nil {
			return e
		}
		rows, e := s.DB.Query(ctx, "SELECT id,bundle FROM releases")
		if e != nil {
			return e
		}
		for _, r := range rows {
			if e = s.mailBaseline(ctx, r); e != nil {
				return e
			}
		}
		return nil
	})
}

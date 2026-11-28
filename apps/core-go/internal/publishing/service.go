// Package publishing freezes content revisions and release identity atomically.
package publishing

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/writing"
)

type Object = cryptox.OrderedObject
type Selection = writing.Selection
type Service struct {
	DB                  *database.Store
	Security            *security.Service
	Content             *content.Service
	PublishingTheme     func(context.Context) (Object, error)
	FreezeExtensions    func(context.Context) (Object, error)
	PublicAnalytics     func(context.Context) (Object, error)
	FreezeMedia         func(context.Context, Object) (Object, error)
	AssertCompatibility func(context.Context, Object, Object) error
	ValidatePaths       func(Object) error
	// Prepare runs executor-dependent parsing outside the write transaction and
	// returns a context holding immutable parse results. It must never mutate DB.
	Prepare func(context.Context, []Selection) (context.Context, error)
	// RequireBuildDevice fails closed when the site builds on a paired device
	// but none is online. It runs before the freeze transaction.
	RequireBuildDevice func(context.Context) error
}

func get(o any, k string) any    { return contracts.Get(o, k) }
func str(o any, k string) string { v, _ := get(o, k).(string); return v }
func num(o any, k string) int64  { return content.Number(get(o, k)) }
func set(o Object, k string, v any) Object {
	out := append(Object{}, o...)
	for i := range out {
		if out[i].Name == k {
			out[i].Value = v
			return out
		}
	}
	return append(out, cryptox.Field{Name: k, Value: v})
}
func obj(v any) (Object, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	d, e := contracts.DecodeJSON(b)
	if e != nil {
		return nil, e
	}
	o, ok := d.(Object)
	if !ok {
		return nil, errors.New("expected object")
	}
	return o, nil
}
func decode(b []byte) (Object, error) {
	v, e := contracts.DecodeJSON(b)
	if e != nil {
		return nil, e
	}
	o, ok := v.(Object)
	if !ok {
		return nil, errors.New("expected JSON object")
	}
	return o, nil
}
func (s *Service) Identity(ctx context.Context) (Object, error) {
	r, e := s.DB.One(ctx, "SELECT coalesce(max(generation),0)+1 n FROM releases")
	if e != nil {
		return nil, e
	}
	release, e := database.NewID()
	if e != nil {
		return nil, e
	}
	return Object{{Name: "releaseId", Value: release}, {Name: "generation", Value: r.Int("n")}, {Name: "generatedAt", Value: database.Now()}}, nil
}
func (s *Service) enabled(ctx context.Context, c Object) (bool, error) {
	kind := str(c, "kind")
	plugin := map[string]string{"link": "links", "moment": "moments", "album": "photos"}[kind]
	if plugin == "" {
		plugin = map[string]string{"links": "links", "moments": "moments", "photos": "photos", "feeds": "feeds"}[str(get(c, "features"), "template")]
	}
	if plugin == "" {
		return true, nil
	}
	r, e := s.DB.One(ctx, "SELECT enabled FROM plugins WHERE id=?", plugin)
	return r != nil && r.Bool("enabled"), e
}
func (s *Service) Selected(ctx context.Context, selections []Selection) ([]Object, error) {
	seen := map[string]bool{}
	for _, v := range selections {
		if seen[v.ID] {
			return nil, apierr.New(400, "DUPLICATE_SELECTION", "同一文章只能选择一个修订")
		}
		seen[v.ID] = true
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM contents WHERE withdrawn=0 AND selected_revision IS NOT NULL")
	if e != nil {
		return nil, e
	}
	ids := []string{}
	revisions := map[string]int64{}
	for _, r := range rows {
		ids = append(ids, r.String("id"))
		revisions[r.String("id")] = r.Int("selected_revision")
	}
	for _, v := range selections {
		r, e := s.Content.Row(ctx, v.ID)
		if e != nil {
			return nil, e
		}
		if r.Bool("withdrawn") {
			return nil, apierr.New(409, "WITHDRAWN", "撤回内容不能再次发布，请新建内容")
		}
		raw, e := s.Content.Revision(ctx, v.ID, v.Revision)
		if e != nil {
			return nil, e
		}
		c, e := decode(raw)
		if e != nil {
			return nil, e
		}
		if e = s.Content.RequirePlugin(ctx, c); e != nil {
			return nil, e
		}
		if _, ok := revisions[v.ID]; !ok {
			ids = append(ids, v.ID)
		}
		revisions[v.ID] = v.Revision
	}
	out := []Object{}
	for _, id := range ids {
		revision := revisions[id]
		raw, e := s.Content.Revision(ctx, id, revision)
		if e != nil {
			return nil, e
		}
		c, e := decode(raw)
		if e != nil {
			return nil, e
		}
		enabled, e := s.enabled(ctx, c)
		if e != nil {
			return nil, e
		}
		if !enabled {
			continue
		}
		published := str(c, "publishedAt")
		if published != "" {
			at, e := time.Parse(time.RFC3339Nano, published)
			if e != nil {
				return nil, e
			}
			if at.After(time.Now()) {
				return nil, apierr.New(409, "FUTURE_DATE", "发布时间尚未到达，请调整后再发布")
			}
		}
		if e = s.Content.CheckPath(ctx, str(c, "path"), id); e != nil {
			return nil, e
		}
		created, e := s.DB.One(ctx, "SELECT created_at FROM revisions WHERE content_id=? AND revision=?", id, revision)
		if e != nil {
			return nil, e
		}
		if published == "" {
			published = created.String("created_at")
		}
		snapshot, e := s.Content.Snapshot(ctx, id)
		if e != nil {
			return nil, e
		}
		snap, e := obj(snapshot)
		if e != nil {
			return nil, e
		}
		c = set(c, "id", id)
		c = set(c, "revision", revision)
		c = set(c, "publishedAt", published)
		c = set(c, "updatedAt", created.String("created_at"))
		c = set(c, "snapshot", snap)
		out = append(out, c)
	}
	return out, nil
}

// MakeBundle uses a supplied identity so previews and publishing share one contract.
// A nil extension snapshot freezes current extensions; omitExtensions preserves v1 history.
func (s *Service) MakeBundle(ctx context.Context, selections []Selection, theme, identity, extensionSnapshot Object, omitExtensions bool) (Object, error) {
	if s.PublicAnalytics == nil || s.FreezeMedia == nil || s.AssertCompatibility == nil || s.ValidatePaths == nil {
		return nil, apierr.New(503, "PUBLISHING_UNAVAILABLE", "发布服务尚未配置完整")
	}
	analytics, e := s.PublicAnalytics(ctx)
	if e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	settings, e := decode([]byte(row.String("value")))
	if e != nil {
		return nil, e
	}
	settings, e = contracts.ParseObject("SiteSettingsSchema", settings)
	if e != nil {
		return nil, e
	}
	contents, e := s.Selected(ctx, selections)
	if e != nil {
		return nil, e
	}
	bundle := Object{{Name: "schemaVersion", Value: 2}, {Name: "analytics", Value: analytics}}
	bundle = append(bundle, identity...)
	bundle = append(bundle, cryptox.Field{Name: "theme", Value: theme}, cryptox.Field{Name: "settings", Value: settings}, cryptox.Field{Name: "contents", Value: array(contents)})
	if !omitExtensions {
		if extensionSnapshot == nil {
			if s.FreezeExtensions == nil {
				return nil, errors.New("extension freezer unavailable")
			}
			extensionSnapshot, e = s.FreezeExtensions(ctx)
			if e != nil {
				return nil, e
			}
		}
		bundle = append(bundle, cryptox.Field{Name: "extensions", Value: extensionSnapshot})
	}
	redirects, e := s.DB.Query(ctx, "SELECT path,destination FROM redirects")
	if e != nil {
		return nil, e
	}
	rr := []Object{}
	for _, r := range redirects {
		rr = append(rr, Object{{Name: "from", Value: r.String("path")}, {Name: "to", Value: r.String("destination")}})
	}
	bundle = append(bundle, cryptox.Field{Name: "redirects", Value: array(rr)})
	bundle, e = s.FreezeMedia(ctx, bundle)
	if e != nil {
		return nil, e
	}
	if e = s.AssertCompatibility(ctx, theme, extensionSnapshot); e != nil {
		return nil, e
	}
	if e = s.ValidatePaths(bundle); e != nil {
		return nil, apierr.New(409, "PATH_CONFLICT", "所选内容与站点导航、分类或标签地址冲突，请修改后重试")
	}
	return bundle, nil
}
func objects(v any) []Object {
	if x, ok := v.([]Object); ok {
		return x
	}
	out := []Object{}
	if x, ok := v.([]any); ok {
		for _, a := range x {
			if o, ok := a.(Object); ok {
				out = append(out, o)
			}
		}
	}
	return out
}

// Persist must share the caller's transaction with authorization and selections.
func (s *Service) Persist(ctx context.Context, bundle Object, targets []string, selectContent bool) (result Object, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if selectContent {
			for _, c := range objects(get(bundle, "contents")) {
				if _, e := s.DB.Exec(ctx, "UPDATE contents SET selected_revision=? WHERE id=?", num(c, "revision"), str(c, "id")); e != nil {
					return e
				}
			}
		}
		raw, e := cryptox.EncodeLegacyJSON(bundle)
		if e != nil {
			return e
		}
		if targets == nil {
			targets = []string{}
		}
		targetJSON, e := json.Marshal(targets)
		if e != nil {
			return e
		}
		id := str(bundle, "releaseId")
		if _, e = s.DB.Exec(ctx, "INSERT INTO releases(id,generation,bundle,created_at,targets) VALUES(?,?,?,?,?)", id, num(bundle, "generation"), string(raw), str(bundle, "generatedAt"), string(targetJSON)); e != nil {
			return e
		}
		if e = s.indexRelease(ctx, id, string(raw)); e != nil {
			return e
		}
		summary, e := database.ReleaseThemeSummary(string(raw))
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR REPLACE INTO release_summaries VALUES(?,?)", id, summary); e != nil {
			return e
		}
		job, e := database.NewID()
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO jobs(id,release_id) VALUES(?,?)", job, id); e != nil {
			return e
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "release.queue", id, database.Now()); e != nil {
			return e
		}
		result = Object{{Name: "releaseId", Value: id}, {Name: "generation", Value: get(bundle, "generation")}}
		return nil
	})
	return
}

// indexRelease records the contents and comments a frozen release carries so a
// later withdrawal can locate affected releases without decoding every bundle.
func (s *Service) indexRelease(ctx context.Context, id, raw string) error {
	contents, comments, e := database.ReleaseBundleRefs(raw)
	if e != nil {
		return e
	}
	for _, content := range contents {
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO release_content_refs VALUES(?,?)", id, content); e != nil {
			return e
		}
	}
	for _, comment := range comments {
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO release_comment_refs VALUES(?,?)", id, comment); e != nil {
			return e
		}
	}
	return nil
}
func (s *Service) Queue(ctx context.Context, selections []Selection, targets []string) (result Object, err error) {
	if s.PublishingTheme == nil {
		return nil, apierr.New(503, "PUBLISHING_UNAVAILABLE", "发布主题尚未配置")
	}
	if s.RequireBuildDevice != nil {
		if err = s.RequireBuildDevice(ctx); err != nil {
			return nil, err
		}
	}
	if s.Prepare != nil {
		ctx, err = s.Prepare(ctx, selections)
		if err != nil {
			return nil, err
		}
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		theme, e := s.PublishingTheme(ctx)
		if e != nil {
			return e
		}
		identity, e := s.Identity(ctx)
		if e != nil {
			return e
		}
		bundle, e := s.MakeBundle(ctx, selections, theme, identity, nil, false)
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "DELETE FROM snapshot_dirty"); e != nil {
			return e
		}
		result, e = s.Persist(ctx, bundle, targets, true)
		return e
	})
	return
}

func array(objects []Object) []any {
	result := make([]any, len(objects))
	for i, o := range objects {
		result[i] = o
	}
	return result
}

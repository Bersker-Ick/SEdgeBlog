// Package content preserves immutable revisions and public paths. All writes
// including ownership and audit records share the caller's SQLite transaction.
package content

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type Object = cryptox.OrderedObject
type ParseFunc func(string, any) (Object, error)
type Service struct {
	DB    *database.Store
	Parse ParseFunc
}
type AdminContent struct {
	ID                string          `json:"id"`
	Revision          int64           `json:"revision"`
	PublishedRevision any             `json:"publishedRevision"`
	Withdrawn         bool            `json:"withdrawn"`
	UpdatedAt         string          `json:"updatedAt"`
	Content           json.RawMessage `json:"content"`
}

func Value(o Object, key string) any {
	for _, f := range o {
		if f.Name == key {
			return f.Value
		}
	}
	return nil
}
func Text(o Object, key string) string { v, _ := Value(o, key).(string); return v }
func Number(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	}
	return -1
}
func (s *Service) Row(ctx context.Context, id string) (database.Row, error) {
	r, e := s.DB.One(ctx, "SELECT * FROM contents WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "NOT_FOUND", "内容不存在")
	}
	return r, nil
}
func (s *Service) Revision(ctx context.Context, id string, revision int64) (json.RawMessage, error) {
	r, e := s.DB.One(ctx, "SELECT value FROM revisions WHERE content_id=? AND revision=?", id, revision)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "REVISION_NOT_FOUND", "文章修订不存在")
	}
	return json.RawMessage(r.String("value")), nil
}
func (s *Service) Get(ctx context.Context, id string) (*AdminContent, error) {
	row, e := s.Row(ctx, id)
	if e != nil {
		return nil, e
	}
	v, e := s.Revision(ctx, id, row.Int("revision"))
	if e != nil {
		return nil, e
	}
	return &AdminContent{id, row.Int("revision"), row["selected_revision"], row.Bool("withdrawn"), row.String("updated_at"), v}, nil
}
func (s *Service) CheckPath(ctx context.Context, path, id string) error {
	switch path {
	case "/", "/archives", "/tags", "/categories", "/search", "/404":
		return apierr.New(409, "RESERVED_PATH", "该地址已由站点导航使用")
	}
	for _, prefix := range []string{"/page/", "/index/", "/_themes/", "/_media/"} {
		if strings.HasPrefix(path, prefix) {
			return apierr.New(409, "RESERVED_PATH", "该地址已由站点导航使用")
		}
	}
	if path == "/_themes" || path == "/_media" {
		return apierr.New(409, "RESERVED_PATH", "该地址已由站点导航使用")
	}
	for _, q := range []struct {
		sql, message string
		args         []any
	}{
		{"SELECT id FROM contents WHERE path=? AND id!=?", "该地址已被其他内容使用", []any{path, id}},
		{"SELECT c.id FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.selected_revision WHERE json_extract(r.value,'$.path')=? AND c.id!=?", "该地址已被其他内容的公开修订使用", []any{path, id}},
		{"SELECT destination FROM redirects WHERE path=?", "该地址已用于历史跳转，请选用其他地址", []any{path}},
	} {
		r, e := s.DB.One(ctx, q.sql, q.args...)
		if e != nil {
			return e
		}
		if r != nil {
			return apierr.New(409, "PATH_CONFLICT", q.message)
		}
	}
	return nil
}
func (s *Service) RequirePlugin(ctx context.Context, input Object) error {
	kind := Text(input, "kind")
	features, _ := Value(input, "features").(Object)
	plugin := map[string]string{"link": "links", "moment": "moments", "album": "photos"}[kind]
	if plugin == "" {
		plugin = map[string]string{"links": "links", "moments": "moments", "photos": "photos", "feeds": "feeds"}[Text(features, "template")]
	}
	if plugin != "" {
		r, e := s.DB.One(ctx, "SELECT enabled FROM plugins WHERE id=?", plugin)
		if e != nil {
			return e
		}
		if r == nil || !r.Bool("enabled") {
			return apierr.New(409, "PLUGIN_DISABLED", "请先在扩展功能中启用此功能")
		}
	}
	if kind == "link" {
		link, _ := Value(features, "link").(Object)
		if Text(link, "url") == "" {
			return apierr.New(400, "LINK_REQUIRED", "请填写友链地址")
		}
	}
	if kind == "album" {
		photos, _ := Value(features, "photos").([]any)
		if len(photos) == 0 {
			return apierr.New(400, "PHOTOS_REQUIRED", "请至少添加一张照片")
		}
	}
	return nil
}
func (s *Service) Save(ctx context.Context, raw any, id, accountID string) (saved *AdminContent, err error) {
	input, err := s.Parse("ContentInputSchema", raw)
	if err != nil {
		return nil, err
	}
	clean := make(Object, 0, len(input))
	for _, f := range input {
		if f.Name != "baseRevision" {
			clean = append(clean, f)
		}
	}
	encoded, err := cryptox.EncodeLegacyJSON(clean)
	if err != nil {
		return nil, err
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.RequirePlugin(ctx, input); e != nil {
			return e
		}
		var row database.Row
		if id != "" {
			var e error
			row, e = s.Row(ctx, id)
			if e != nil {
				return e
			}
			before, e := s.Revision(ctx, id, row.Int("revision"))
			if e != nil {
				return e
			}
			var rawBefore any
			if e = json.Unmarshal(before, &rawBefore); e != nil {
				return e
			}
			old, e := s.Parse("ContentInputSchema", rawBefore)
			if e != nil {
				return e
			}
			if e = s.RequirePlugin(ctx, old); e != nil {
				return e
			}
		}
		if e := s.CheckPath(ctx, Text(input, "path"), id); e != nil {
			return e
		}
		revision := int64(1)
		stamp := database.Now()
		if row != nil {
			if Number(Value(input, "baseRevision")) != row.Int("revision") {
				return apierr.New(409, "REVISION_CONFLICT", "文章已在其他窗口修改，请重新载入后合并")
			}
			if row["selected_revision"] != nil && Text(input, "path") != row.String("path") {
				return apierr.New(409, "PUBLISHED_PATH_LOCKED", "已发布内容需保留原地址；请新建页面并配置迁移跳转")
			}
			revision = row.Int("revision") + 1
			if _, e := s.DB.Exec(ctx, "UPDATE contents SET path=?,revision=revision+1,updated_at=? WHERE id=?", Text(input, "path"), stamp, id); e != nil {
				return e
			}
		} else {
			var e error
			id, e = database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO contents(id,path,revision,updated_at) VALUES(?,?,1,?)", id, Text(input, "path"), stamp); e != nil {
				return e
			}
		}
		if _, e := s.DB.Exec(ctx, "INSERT INTO revisions VALUES(?,?,?,?)", id, revision, string(encoded), stamp); e != nil {
			return e
		}
		auditID, auditErr := database.NewID()
		if auditErr != nil {
			return auditErr
		}
		if _, e := s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "content.save", id, stamp); e != nil {
			return e
		}
		if accountID != "" {
			if _, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO content_ownership VALUES(?,?)", id, accountID); e != nil {
				return e
			}
			if _, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO revision_audit VALUES(?,?,?,?)", id, revision, accountID, stamp); e != nil {
				return e
			}
		}
		var e error
		saved, e = s.Get(ctx, id)
		return e
	})
	return
}

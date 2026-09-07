package assets

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

const mediaSelect = `SELECT m.id,m.url,m.original_url originalUrl,m.name,m.mime,m.size,m.created_at createdAt,COALESCE(d.alt,'') alt,COALESCE(d.group_name,'') "group",d.archived_at archivedAt,COALESCE(d.revision,1) revision,COALESCE(d.updated_at,m.created_at) updatedAt FROM media m LEFT JOIN media_details d ON d.media_id=m.id`

func (s *Service) Media(ctx context.Context, id string) (map[string]any, error) {
	r, e := s.DB.One(ctx, mediaSelect+" WHERE m.id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, fail(404, "MEDIA_NOT_FOUND", "图片不存在")
	}
	return s.mediaStorageFields(ctx, r)
}
func (s *Service) mediaStorageFields(ctx context.Context, item database.Row) (map[string]any, error) {
	r, e := s.DB.One(ctx, "SELECT b.binding FROM asset_versions v JOIN asset_storage_bindings b ON b.entity_type='version' AND b.entity_id=v.id WHERE v.media_id=?", item.String("id"))
	if e != nil {
		return nil, e
	}
	out := cloneMap(item)
	if r == nil {
		return out, nil
	}
	var b storage.Binding
	if e = json.Unmarshal([]byte(r.String("binding")), &b); e != nil {
		return nil, e
	}
	p, e := s.DB.One(ctx, "SELECT name FROM storage_policies WHERE id=?", b.PolicyID)
	if e != nil {
		return nil, e
	}
	name := p.String("name")
	if name == "" {
		name = "原存储"
	}
	mode := "external"
	if b.Driver == "local-bundle" {
		mode = "bundled"
	}
	merge(out, map[string]any{"storagePolicyId": b.PolicyID, "storageName": name, "deliveryMode": mode})
	return out, nil
}
func (s *Service) QueryMedia(ctx context.Context, p *security.Principal, raw any) (map[string]any, error) {
	var q struct {
		Q        string  `json:"q"`
		Group    *string `json:"group"`
		State    string  `json:"state"`
		MIME     string  `json:"mime"`
		Page     int64   `json:"page"`
		PageSize int64   `json:"pageSize"`
	}
	if _, e := parse("MediaQuerySchema", raw, &q); e != nil {
		return nil, e
	}
	clauses := []string{}
	args := []any{}
	if p != nil {
		if e := s.authorize(ctx, p, "media.read"); e != nil {
			return nil, e
		}
		if p.Role != "owner" && p.Role != "admin" {
			clauses = append(clauses, "EXISTS (SELECT 1 FROM media_ownership o WHERE o.media_id=m.id AND (o.account_id=? OR o.shared=1))")
			args = append(args, p.AccountID)
		}
	}
	if q.State != "all" {
		term := "d.archived_at IS NULL"
		if q.State == "archived" {
			term = "d.archived_at IS NOT NULL"
		}
		clauses = append(clauses, term)
	}
	if q.Group != nil {
		clauses = append(clauses, "COALESCE(d.group_name,'')=?")
		args = append(args, *q.Group)
	}
	if q.MIME != "" {
		clauses = append(clauses, "m.mime=?")
		args = append(args, q.MIME)
	}
	if q.Q != "" {
		clauses = append(clauses, "(instr(lower(m.name),lower(?)) OR instr(lower(COALESCE(d.alt,'')),lower(?)) OR instr(lower(COALESCE(d.group_name,'')),lower(?)))")
		args = append(args, q.Q, q.Q, q.Q)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	r, e := s.DB.One(ctx, "SELECT COUNT(*) n FROM media m LEFT JOIN media_details d ON d.media_id=m.id"+where, args...)
	if e != nil {
		return nil, e
	}
	total := r.Int("n")
	rows, e := s.DB.Query(ctx, mediaSelect+where+" ORDER BY m.created_at DESC,m.id DESC LIMIT ? OFFSET ?", append(args, q.PageSize, (q.Page-1)*q.PageSize)...)
	if e != nil {
		return nil, e
	}
	items := []any{}
	for _, r := range rows {
		item, e := s.mediaStorageFields(ctx, r)
		if e != nil {
			return nil, e
		}
		items = append(items, item)
	}
	return map[string]any{"items": items, "page": q.Page, "pageSize": q.PageSize, "total": total, "totalPages": (total + q.PageSize - 1) / q.PageSize}, nil
}
func (s *Service) writeMediaDetails(ctx context.Context, item map[string]any) error {
	if _, e := s.DB.Exec(ctx, "INSERT INTO media_details(media_id,alt,group_name,archived_at,revision,updated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(media_id) DO UPDATE SET alt=excluded.alt,group_name=excluded.group_name,archived_at=excluded.archived_at,revision=excluded.revision,updated_at=excluded.updated_at", item["id"], item["alt"], item["group"], item["archivedAt"], item["revision"], item["updatedAt"]); e != nil {
		return e
	}
	if _, e := s.DB.Exec(ctx, "UPDATE media SET name=? WHERE id=?", item["name"], item["id"]); e != nil {
		return e
	}
	v, e := s.DB.One(ctx, "SELECT source_id FROM asset_versions WHERE media_id=?", item["id"])
	if e != nil {
		return e
	}
	if v == nil {
		return nil
	}
	id := v.String("source_id")
	if _, e = s.DB.Exec(ctx, "UPDATE asset_sources SET name=?,alt=?,group_name=?,archived=?,revision=revision+1 WHERE id=?", item["name"], item["alt"], item["group"], item["archivedAt"] != nil, id); e != nil {
		return e
	}
	if _, e = s.DB.Exec(ctx, "UPDATE media SET name=? WHERE id IN(SELECT media_id FROM asset_versions WHERE source_id=?)", item["name"], id); e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "UPDATE media_details SET alt=?,group_name=?,archived_at=?,revision=revision+1,updated_at=? WHERE media_id!=? AND media_id IN(SELECT media_id FROM asset_versions WHERE source_id=?)", item["alt"], item["group"], item["archivedAt"], item["updatedAt"], item["id"], id)
	return e
}
func (s *Service) UpdateMedia(ctx context.Context, p *security.Principal, id string, raw any) (out map[string]any, err error) {
	var patch struct {
		BaseRevision int64   `json:"baseRevision"`
		Name         *string `json:"name"`
		Alt          *string `json:"alt"`
		Group        *string `json:"group"`
	}
	if _, e := parse("MediaUpdateSchema", raw, &patch); e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if p != nil {
			if _, e := s.Security.Authorize(ctx, p, "media.write", security.Resource{MediaID: id}); e != nil {
				return e
			}
		}
		item, e := s.Media(ctx, id)
		if e != nil {
			return e
		}
		if database.Row(item).Int("revision") != patch.BaseRevision {
			return fail(409, "MEDIA_CONFLICT", "图片已被修改，请刷新后重新编辑")
		}
		out = cloneMap(item)
		if patch.Name != nil {
			out["name"] = *patch.Name
		}
		if patch.Alt != nil {
			out["alt"] = *patch.Alt
		}
		if patch.Group != nil {
			out["group"] = *patch.Group
		}
		out["revision"] = patch.BaseRevision + 1
		out["updatedAt"] = s.now()
		if e = s.writeMediaDetails(ctx, out); e != nil {
			return e
		}
		return s.audit(ctx, "media.update", id)
	})
	return
}
func (s *Service) BatchMedia(ctx context.Context, p *security.Principal, raw any) (out []any, err error) {
	var input struct {
		Action     string `json:"action"`
		Selections []struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
		} `json:"selections"`
		Group string `json:"group"`
	}
	if _, e := parse("MediaBatchSchema", raw, &input); e != nil {
		return nil, e
	}
	out = []any{}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		items := []map[string]any{}
		for _, selection := range input.Selections {
			if _, e := s.Security.Authorize(ctx, p, "media.write", security.Resource{MediaID: selection.ID}); e != nil {
				return e
			}
			item, e := s.Media(ctx, selection.ID)
			if e != nil {
				return e
			}
			if database.Row(item).Int("revision") != selection.Revision {
				return fail(409, "MEDIA_CONFLICT", "所选图片已被修改，请刷新后重新选择")
			}
			items = append(items, item)
		}
		for _, item := range items {
			v := cloneMap(item)
			switch input.Action {
			case "group":
				v["group"] = input.Group
			case "archive":
				v["archivedAt"] = s.now()
			case "restore":
				v["archivedAt"] = nil
			}
			v["revision"] = database.Row(item).Int("revision") + 1
			v["updatedAt"] = s.now()
			if e := s.writeMediaDetails(ctx, v); e != nil {
				return e
			}
			if e := s.audit(ctx, "media."+input.Action, database.Row(item).String("id")); e != nil {
				return e
			}
			out = append(out, v)
		}
		return nil
	})
	return
}
func (s *Service) MediaGroups(ctx context.Context, p *security.Principal) ([]any, error) {
	out := []any{}
	index := map[string]int{}
	for page := int64(1); ; page++ {
		result, e := s.QueryMedia(ctx, p, map[string]any{"page": page, "pageSize": 100})
		if e != nil {
			return nil, e
		}
		for _, raw := range result["items"].([]any) {
			item := raw.(map[string]any)
			name := item["group"].(string)
			if i, ok := index[name]; ok {
				entry := out[i].(map[string]any)
				entry["count"] = entry["count"].(int) + 1
			} else {
				index[name] = len(out)
				out = append(out, map[string]any{"name": name, "count": 1})
			}
		}
		if page >= result["totalPages"].(int64) {
			break
		}
	}
	return out, nil
}
func (s *Service) MediaReferences(ctx context.Context, p *security.Principal, id string) ([]any, error) {
	if _, e := s.Security.Authorize(ctx, p, "media.read", security.Resource{MediaID: id}); e != nil {
		return nil, e
	}
	item, e := s.Media(ctx, id)
	if e != nil {
		return nil, e
	}
	out := []any{}
	scans := []struct {
		Table, Kind, ID, Revision, Label string
		Fields                           []string
	}{
		{"revisions", "revision", "content_id", "revision", "内容修订", []string{"value"}}, {"releases", "release", "id", "", "发布快照", []string{"bundle"}}, {"theme_configs", "theme", "package_digest", "revision", "主题配置", []string{"options"}}, {"theme_state", "theme", "id", "", "已发布主题", []string{"published_snapshot"}}, {"theme_previews", "preview", "id", "", "主题预览", []string{"bundle"}}, {"settings", "settings", "id", "", "站点设置", []string{"value"}}, {"plugins", "plugin", "id", "", "扩展配置", []string{"settings"}}, {"plugin_revisions", "plugin", "plugin_id", "revision", "扩展历史配置", []string{"settings"}}, {"extension_jobs", "task", "id", "", "任务记录", []string{"payload", "result"}},
	}
	for _, scan := range scans {
		if p.Role != "owner" && p.Role != "admin" && scan.Table != "revisions" {
			continue
		}
		rows, e := s.DB.Query(ctx, "SELECT * FROM "+scan.Table)
		if e != nil {
			return nil, e
		}
		for _, row := range rows {
			if scan.Table == "revisions" {
				can, e := s.Security.Can(ctx, p, "content.read", security.Resource{ContentID: row.String("content_id")})
				if e != nil {
					return nil, e
				}
				if !can {
					continue
				}
			}
			found := false
			for _, field := range scan.Fields {
				if strings.Contains(strings.ReplaceAll(row.String(field), `\/`, "/"), item["originalUrl"].(string)) {
					found = true
				}
			}
			if !found {
				continue
			}
			entry := map[string]any{"kind": scan.Kind, "label": scan.Label, "id": fmt.Sprint(row[scan.ID])}
			if scan.Revision != "" {
				entry["revision"] = row.Int(scan.Revision)
			}
			if row["created_at"] != nil {
				entry["createdAt"] = row["created_at"]
			}
			if scan.Kind == "revision" {
				var content map[string]any
				if json.Unmarshal([]byte(row.String("value")), &content) == nil {
					if title, ok := content["title"].(string); ok {
						r := []rune(title)
						entry["label"] = string(r[:min(200, len(r))])
					}
					section := map[string]string{"post": "posts", "page": "pages", "link": "links", "moment": "moments", "album": "albums"}[fmt.Sprint(content["kind"])]
					if section != "" {
						entry["href"] = "/admin/" + section + "/" + row.String(scan.ID)
					}
				}
			}
			out = append(out, entry)
		}
	}
	return out, nil
}

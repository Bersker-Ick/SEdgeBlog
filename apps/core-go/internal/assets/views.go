package assets

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (s *Service) publicVersion(ctx context.Context, row database.Row) (map[string]any, error) {
	out, e := s.storageFields(ctx, row.String("id"))
	if e != nil {
		return nil, e
	}
	j, e := s.DB.One(ctx, "SELECT id FROM asset_jobs WHERE version_id=?", row.String("id"))
	if e != nil {
		return nil, e
	}
	var job any
	if j != nil {
		job = j["id"]
	}
	var recipe any
	if e = json.Unmarshal([]byte(row.String("recipe")), &recipe); e != nil {
		return nil, e
	}
	variants := []any{}
	if row.String("state") == "ready" {
		files, e := s.DB.Query(ctx, "SELECT * FROM asset_files WHERE version_id=? AND remote_verified=1 ORDER BY width,role", row.String("id"))
		if e != nil {
			return nil, e
		}
		for _, f := range files {
			variants = append(variants, map[string]any{"id": f["id"], "role": f["role"], "url": f["url"], "mime": f["mime"], "size": f["size"], "sha256": f["sha256"], "width": f["width"], "height": f["height"]})
		}
	}
	merge(out, map[string]any{"id": row["id"], "jobId": job, "sourceId": row["source_id"], "state": row["state"], "recipe": recipe, "processorVersion": row["processor_version"], "mediaId": row["media_id"], "createdAt": row["created_at"], "error": row["error"], "variants": variants})
	return out, nil
}
func (s *Service) Get(ctx context.Context, p *security.Principal, id string) (map[string]any, error) {
	source, e := s.AuthorizeAsset(ctx, p, id, false)
	if e != nil {
		return nil, e
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM asset_versions WHERE source_id=? ORDER BY created_at DESC,rowid DESC", id)
	if e != nil {
		return nil, e
	}
	versions := []any{}
	var ready map[string]any
	for _, row := range rows {
		v, e := s.publicVersion(ctx, row)
		if e != nil {
			return nil, e
		}
		versions = append(versions, v)
		if ready == nil && v["state"] == "ready" {
			ready = v
		}
	}
	var original, poster any
	out := map[string]any{}
	if ready != nil {
		fields, e := s.storageFields(ctx, ready["id"].(string))
		if e != nil {
			return nil, e
		}
		merge(out, fields)
		for _, raw := range ready["variants"].([]any) {
			v := raw.(map[string]any)
			if v["role"] == "original" {
				original = v["url"]
			}
		}
	} else if len(versions) > 0 {
		fields, e := s.storageFields(ctx, versions[0].(map[string]any)["id"].(string))
		if e != nil {
			return nil, e
		}
		merge(out, fields)
	}
	if source.String("poster_media_id") != "" {
		if m, e := s.Media(ctx, source.String("poster_media_id")); e == nil {
			poster = m["url"]
		}
	}
	state := "processing"
	if len(versions) > 0 {
		state = versions[0].(map[string]any)["state"].(string)
	}
	merge(out, map[string]any{"id": source["id"], "kind": source["kind"], "name": source["name"], "mime": source["mime"], "size": source["size"], "alt": source["alt"], "group": source["group_name"], "width": source["width"], "height": source["height"], "animated": source.Bool("animated"), "playable": source.Bool("playable"), "scanState": source["scan_state"], "archived": source.Bool("archived"), "shared": source.Bool("shared"), "revision": source["revision"], "createdAt": source["created_at"], "legacy": false, "canEdit": p.Role == "owner" || p.Role == "admin" || source.String("account_id") == p.AccountID, "state": state, "url": original, "originalUrl": original, "posterUrl": poster, "versions": versions})
	if p.Role == "owner" {
		rescan, e := s.DB.One(ctx, "SELECT id FROM asset_rescan_jobs WHERE source_id=? ORDER BY created_at DESC,rowid DESC LIMIT 1", id)
		if e != nil {
			return nil, e
		}
		out["rescanJobId"] = rescan["id"]
	}
	return out, nil
}
func (s *Service) UploadReceipt(ctx context.Context, p *security.Principal, id string) (map[string]any, error) {
	if e := s.authorize(ctx, p, "media.read"); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM asset_uploads WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("account_id") != p.AccountID {
		return nil, fail(404, "ASSET_UPLOAD_MISSING", "上传记录不存在，请重新选择文件")
	}
	parts, e := s.DB.Query(ctx, "SELECT part,sha256,size FROM asset_parts WHERE upload_id=? ORDER BY part", id)
	if e != nil {
		return nil, e
	}
	if parts == nil {
		parts = []database.Row{}
	}
	out := map[string]any{"id": id, "state": row["state"], "name": row["name"], "mime": row["mime"], "size": row["size"], "sha256": row["sha256"], "partBytes": int64(5 << 20), "partCount": (row.Int("size") + (5 << 20) - 1) / (5 << 20), "receivedParts": parts, "expiresAt": row["expires_at"], "sourceId": row["source_id"], "jobId": row["job_id"], "error": row["error"]}
	if sourceID := row.String("source_id"); sourceID != "" {
		exists, e := s.DB.One(ctx, "SELECT 1 FROM asset_sources WHERE id=?", sourceID)
		if e != nil {
			return nil, e
		}
		if exists != nil {
			asset, e := s.Get(ctx, p, sourceID)
			if e != nil {
				return nil, e
			}
			out["asset"] = asset
		}
	}
	return out, nil
}
func (s *Service) List(ctx context.Context, p *security.Principal, input map[string]string) (map[string]any, error) {
	if e := s.authorize(ctx, p, "media.read"); e != nil {
		return nil, e
	}
	number := func(s string, def float64) float64 {
		n, e := strconv.ParseFloat(s, 64)
		if e != nil || n == 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return def
		}
		return n
	}
	page := math.Max(1, number(input["page"], 1))
	pageSize := math.Min(100, math.Max(1, number(input["pageSize"], 24)))
	search := input["q"]
	runes := []rune(search)
	search = string(runes[:min(200, len(runes))])
	kinds := map[string]bool{}
	for _, kind := range strings.Split(input["kind"], ",") {
		if kind == "image" || kind == "audio" || kind == "video" || kind == "pdf" {
			kinds[kind] = true
		}
	}
	rows, e := s.DB.Query(ctx, "SELECT id FROM asset_sources ORDER BY created_at DESC,id DESC")
	if e != nil {
		return nil, e
	}
	items := []any{}
	for _, r := range rows {
		item, e := s.Get(ctx, p, r.String("id"))
		if e != nil {
			var a *apierr.Error
			if errors.As(e, &a) && a.Status == 404 {
				continue
			}
			return nil, e
		}
		versionMatch := input["versionId"] == ""
		for _, raw := range item["versions"].([]any) {
			if raw.(map[string]any)["id"] == input["versionId"] {
				versionMatch = true
			}
		}
		text := item["name"].(string) + " " + item["alt"].(string) + " " + item["group"].(string)
		if versionMatch && (item["archived"].(bool) == (input["state"] == "archived")) && (len(kinds) == 0 || kinds[item["kind"].(string)]) && (search == "" || strings.Contains(strings.ToLower(text), strings.ToLower(search))) {
			items = append(items, item)
		}
	}
	if len(kinds) == 0 || kinds["image"] {
		mapped := map[string]bool{}
		rows, e := s.DB.Query(ctx, "SELECT media_id FROM asset_versions WHERE media_id IS NOT NULL")
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			mapped[r.String("media_id")] = true
		}
		for n := int64(1); ; n++ {
			state := "active"
			if input["state"] == "archived" {
				state = "archived"
			}
			legacy, e := s.QueryMedia(ctx, p, map[string]any{"page": n, "pageSize": 100, "state": state, "q": search})
			if e != nil {
				return nil, e
			}
			for _, raw := range legacy["items"].([]any) {
				m := raw.(map[string]any)
				if mapped[m["id"].(string)] {
					continue
				}
				items = append(items, map[string]any{"id": m["id"], "kind": "image", "name": m["name"], "mime": m["mime"], "size": m["size"], "alt": m["alt"], "group": m["group"], "width": nil, "height": nil, "animated": m["mime"] == "image/gif", "playable": false, "scanState": "not-required", "archived": m["archivedAt"] != nil, "shared": false, "revision": m["revision"], "createdAt": m["createdAt"], "legacy": true, "canEdit": false, "state": "ready", "url": m["url"], "originalUrl": m["originalUrl"], "posterUrl": nil, "versions": []any{}})
			}
			if n >= legacy["totalPages"].(int64) {
				break
			}
		}
	}
	uploads := []any{}
	rows, e = s.DB.Query(ctx, "SELECT id FROM asset_uploads WHERE account_id=? AND state!='ready' ORDER BY created_at DESC LIMIT 30", p.AccountID)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		receipt, e := s.UploadReceipt(ctx, p, r.String("id"))
		if e != nil {
			return nil, e
		}
		uploads = append(uploads, receipt)
	}
	capabilities, e := s.Capabilities(ctx)
	if e != nil {
		return nil, e
	}
	if e = s.authorize(ctx, p, "media.read"); e != nil {
		return nil, e
	}
	start := min(len(items), int(math.Min(float64(len(items)), (page-1)*pageSize)))
	end := min(len(items), int(math.Min(float64(len(items)), page*pageSize)))
	return map[string]any{"items": items[start:end], "total": len(items), "page": page, "pageSize": pageSize, "totalPages": math.Ceil(float64(len(items)) / pageSize), "uploads": uploads, "capabilities": capabilities}, nil
}

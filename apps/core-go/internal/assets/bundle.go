package assets

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func (s *Service) MediaManifest(ctx context.Context) (map[string]any, error) {
	images, attachments := []any{}, []any{}
	rows, e := s.DB.Query(ctx, "SELECT v.*,s.kind,s.playable,s.animated,s.poster_media_id FROM asset_versions v JOIN asset_sources s ON s.id=v.source_id WHERE v.state='ready' AND s.scan_state!='rejected'")
	if e != nil {
		return nil, e
	}
	for _, row := range rows {
		files, e := s.DB.Query(ctx, "SELECT * FROM asset_files WHERE version_id=? AND remote_verified=1", row["id"])
		if e != nil {
			return nil, e
		}
		var original database.Row
		for _, file := range files {
			if file.String("role") == "original" {
				original = file
			}
		}
		if original == nil {
			continue
		}
		if row.String("kind") == "image" {
			variants := []any{}
			if !row.Bool("animated") {
				for _, file := range files {
					if strings.HasPrefix(file.String("role"), "responsive-") {
						variants = append(variants, map[string]any{"url": file["url"], "width": file["width"], "height": file["height"], "mime": file["mime"], "sha256": file["sha256"]})
					}
				}
			}
			images = append(images, map[string]any{"mediaId": row["media_id"], "sourceId": row["source_id"], "versionId": row["id"], "url": original["url"], "originalUrl": original["url"], "width": original["width"], "height": original["height"], "variants": variants})
		} else {
			item := map[string]any{"sourceId": row["source_id"], "versionId": row["id"], "url": original["url"], "mime": original["mime"], "size": original["size"], "sha256": original["sha256"], "kind": row["kind"], "playable": row.Bool("playable")}
			if row.String("poster_media_id") != "" {
				if media, e := s.Media(ctx, row.String("poster_media_id")); e == nil {
					item["posterUrl"] = media["url"]
				}
			}
			attachments = append(attachments, item)
		}
	}
	return map[string]any{"schemaVersion": 1, "images": images, "attachments": attachments}, nil
}
func mediaReference(value, site string) string {
	if strings.HasPrefix(value, "/_media/") {
		return strings.FieldsFunc(value, func(r rune) bool { return r == '?' || r == '#' })[0]
	}
	if site == "" || !(strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "//")) {
		return value
	}
	base, e := url.Parse(site)
	if e != nil || base.Host == "" {
		return value
	}
	u, e := base.Parse(value)
	if e != nil || u.User != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) || !strings.HasPrefix(u.Path, "/_media/") {
		return value
	}
	return u.EscapedPath()
}
func (s *Service) FreezeBundleMedia(ctx context.Context, bundle cryptox.OrderedObject) (cryptox.OrderedObject, error) {
	urls := map[string]bool{}
	site, _ := contracts.Get(contracts.Get(bundle, "settings"), "siteUrl").(string)
	var structured func(any)
	structured = func(value any) {
		switch v := value.(type) {
		case string:
			ref := mediaReference(v, site)
			if strings.HasPrefix(ref, "/_media/") || strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") {
				urls[ref] = true
			}
		case cryptox.JSString:
			structured(string(utf16.Decode([]uint16(v))))
		case []any:
			for _, x := range v {
				structured(x)
			}
		case cryptox.OrderedObject:
			for _, f := range v {
				structured(f.Value)
			}
		case map[string]any:
			for _, x := range v {
				structured(x)
			}
		}
	}
	contents, _ := contracts.Get(bundle, "contents").([]any)
	for _, content := range contents {
		body, _ := contracts.Get(content, "body").(string)
		if js, ok := contracts.Get(content, "body").(cryptox.JSString); ok {
			body = string(utf16.Decode([]uint16(js)))
		}
		format, _ := contracts.Get(content, "format").(string)
		if body != "" {
			if s.options.BodyMediaReferences == nil {
				return nil, fail(503, "EXECUTOR_UNAVAILABLE", "此任务的执行服务尚未配置")
			}
			references, e := s.options.BodyMediaReferences(ctx, format, body)
			if e != nil {
				return nil, e
			}
			for _, value := range references {
				urls[mediaReference(value, site)] = true
			}
		}
		for k, v := range contracts.Map(content) {
			if k != "body" {
				structured(v)
			}
		}
	}
	structured(contracts.Get(bundle, "settings"))
	structured(contracts.Get(contracts.Get(bundle, "theme"), "options"))
	structured(contracts.Get(bundle, "extensions"))
	forbidden, e := s.DB.Query(ctx, "SELECT f.url FROM asset_files f JOIN asset_versions v ON v.id=f.version_id JOIN asset_sources s ON s.id=v.source_id WHERE s.scan_state='rejected' AND f.url IS NOT NULL")
	if e != nil {
		return nil, e
	}
	normalized := map[string]bool{}
	for ref := range urls {
		normalized[scanReference(ref, site)] = true
	}
	for _, file := range forbidden {
		if normalized[scanReference(file.String("url"), site)] {
			return nil, fail(422, "ASSET_SCAN_REJECTED", "内容引用的附件未通过检查，请移除该附件或使用可信来源重新导出")
		}
	}
	all, e := s.MediaManifest(ctx)
	if e != nil {
		return nil, e
	}
	versions := map[string]bool{}
	selectedOrder := []string{}
	allItems := append(append([]any{}, all["images"].([]any)...), all["attachments"].([]any)...)
	changed := true
	for changed {
		changed = false
		for _, raw := range allItems {
			item := raw.(map[string]any)
			id := item["versionId"].(string)
			if versions[id] {
				continue
			}
			candidates := []string{item["url"].(string)}
			if variants, ok := item["variants"].([]any); ok {
				for _, raw := range variants {
					candidates = append(candidates, raw.(map[string]any)["url"].(string))
				}
			}
			matched := false
			for _, u := range candidates {
				if urls[mediaReference(u, site)] || normalized[scanReference(u, site)] {
					matched = true
				}
			}
			if !matched {
				continue
			}
			versions[id] = true
			selectedOrder = append(selectedOrder, id)
			for _, u := range candidates {
				urls[mediaReference(u, site)] = true
			}
			if poster, ok := item["posterUrl"].(string); ok && poster != "" {
				urls[mediaReference(poster, site)] = true
			}
			changed = true
		}
	}
	files := []any{}
	known := map[string]bool{}
	for _, id := range selectedOrder {
		rows, e := s.DB.Query(ctx, "SELECT f.*,v.source_id FROM asset_files f JOIN asset_versions v ON v.id=f.version_id WHERE f.version_id=? AND f.remote_verified=1", id)
		if e != nil {
			return nil, e
		}
		for _, file := range rows {
			u := file.String("url")
			if !strings.HasPrefix(u, "/_media/") {
				continue
			}
			known[u] = true
			files = append(files, map[string]any{"path": u[1:], "sourcePath": file["path"], "sha256": file["sha256"], "size": file["size"], "mime": file["mime"], "sourceId": file["source_id"], "versionId": id, "fileId": file["id"]})
		}
	}
	for u := range urls {
		if strings.HasPrefix(u, "/_media/") && !known[u] {
			return nil, fail(409, "LOCAL_MEDIA_MISSING", "内容引用的本地素材尚未就绪或已丢失，请重新选择素材")
		}
	}
	images, attachments := []any{}, []any{}
	for _, raw := range all["images"].([]any) {
		if versions[raw.(map[string]any)["versionId"].(string)] {
			images = append(images, raw)
		}
	}
	for _, raw := range all["attachments"].([]any) {
		if versions[raw.(map[string]any)["versionId"].(string)] {
			attachments = append(attachments, raw)
		}
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].(map[string]any)["path"].(string) < files[j].(map[string]any)["path"].(string)
	})
	out := append(cryptox.OrderedObject{}, bundle...)
	values := []cryptox.Field{{Name: "mediaManifest", Value: map[string]any{"schemaVersion": 1, "images": images, "attachments": attachments}}, {Name: "localAssets", Value: files}}
	for _, field := range values {
		replaced := false
		for i := range out {
			if out[i].Name == field.Name {
				out[i] = field
				replaced = true
			}
		}
		if !replaced {
			out = append(out, field)
		}
	}
	for i := range out {
		if out[i].Name == "mediaManifest" || out[i].Name == "localAssets" {
			out[i].Value = orderedMedia(out[i].Value)
		}
	}
	if e := s.CheckBundleScan(ctx, out); e != nil {
		return nil, e
	}
	return out, nil
}
func scanReference(value, site string) string {
	ref := mediaReference(value, site)
	u, e := url.Parse(ref)
	if e != nil {
		return ref
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Host = strings.ToLower(u.Host)
	return u.String()
}
func orderedMedia(value any) any {
	switch v := value.(type) {
	case []any:
		out := []any{}
		for _, x := range v {
			out = append(out, orderedMedia(x))
		}
		return out
	case map[string]any:
		order := []string{}
		if _, ok := v["schemaVersion"]; ok {
			order = []string{"schemaVersion", "images", "attachments"}
		} else if _, ok := v["sourcePath"]; ok {
			order = []string{"path", "sourcePath", "sha256", "size", "mime", "sourceId", "versionId", "fileId"}
		} else if _, ok := v["mediaId"]; ok {
			order = []string{"mediaId", "sourceId", "versionId", "url", "originalUrl", "width", "height", "variants"}
		} else if _, ok := v["sourceId"]; ok {
			order = []string{"sourceId", "versionId", "url", "mime", "size", "sha256", "kind", "playable", "posterUrl"}
		} else {
			order = []string{"url", "width", "height", "mime", "sha256"}
		}
		out := cryptox.OrderedObject{}
		for _, key := range order {
			if x, ok := v[key]; ok {
				out = append(out, cryptox.Field{Name: key, Value: orderedMedia(x)})
			}
		}
		return out
	default:
		return value
	}
}

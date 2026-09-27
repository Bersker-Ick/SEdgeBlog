package assets

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"io"
	"os"
	"strings"
)

func (s *Service) legacyImageReceipt(ctx context.Context, p *security.Principal, id string) (map[string]any, error) {
	if e := s.authorize(ctx, p, "media.read"); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM media_upload_operations WHERE operation_id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("account_id") != p.AccountID {
		return nil, fail(404, "UPLOAD_NOT_FOUND", "未找到上传记录，可使用原文件重试")
	}
	out := map[string]any{"operationId": id, "state": row["state"], "updatedAt": row["updated_at"]}
	if row.String("error") != "" {
		out["error"] = row["error"]
	}
	if row.String("state") == "succeeded" {
		if _, e = s.Security.Authorize(ctx, p, "media.read", security.Resource{MediaID: row.String("media_id")}); e != nil {
			return nil, e
		}
		out["media"], e = s.Media(ctx, row.String("media_id"))
	}
	return out, e
}
func (s *Service) replayLegacyImage(ctx context.Context, p *security.Principal, id string, file io.ReadSeeker, size int64, digest string) (out map[string]any, err error) {
	if e := s.authorize(ctx, p, "media.write"); e != nil {
		return nil, e
	}
	head := make([]byte, 64)
	n, e := file.Read(head)
	if e != nil && e != io.EOF {
		return nil, e
	}
	mime, _ := protocol.Signature(head[:n])
	if !strings.HasPrefix(mime, "image/") {
		return nil, fail(400, "INVALID_IMAGE", "请选择 PNG、JPEG、GIF 或 WebP 图片")
	}
	if _, e = file.Seek(0, 0); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM media_upload_operations WHERE operation_id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("account_id") != p.AccountID {
		return nil, fail(404, "UPLOAD_NOT_FOUND", "上传记录不存在")
	}
	if row.String("sha256") != digest || row.Int("size") != size || row.String("mime") != mime {
		return nil, fail(409, "UPLOAD_CONFLICT", "该上传记录对应不同文件，请重新选择图片")
	}
	if row.String("state") == "succeeded" {
		if _, e = s.Security.Authorize(ctx, p, "media.read", security.Resource{MediaID: row.String("media_id")}); e != nil {
			return nil, e
		}
		return s.Media(ctx, row.String("media_id"))
	}
	binding, e := s.Storage.LegacyBinding(ctx)
	if e != nil {
		return nil, e
	}
	config, e := s.Storage.Config(ctx, binding)
	if e != nil {
		return nil, e
	}
	identity, e := cryptox.LegacyJSONHash([]any{config.Bucket, config.Endpoint, config.Prefix, config.PublicBaseURL})
	if e != nil {
		return nil, e
	}
	if identity != row.String("storage_id") {
		return nil, fail(409, "MEDIA_CONFIG_CHANGED", "上传位置已变更，请联系管理员核对原上传记录")
	}
	if s.options.DeliverObject == nil {
		return nil, fail(409, "EXECUTOR_UNAVAILABLE", "上传组件暂不可用，请稍后重试")
	}
	path, e := privateImage(file)
	if e != nil {
		return nil, e
	}
	defer os.Remove(path)
	owner, e := database.NewID()
	if e != nil {
		return nil, e
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "media.write"); e != nil {
			return e
		}
		res, e := s.DB.Exec(ctx, "UPDATE media_upload_operations SET state='uploading',lease_owner=?,lease_until=?,updated_at=?,error=NULL WHERE operation_id=? AND state!='succeeded' AND (lease_until IS NULL OR lease_until<?)", owner, s.options.Now().UnixMilli()+120000, s.now(), id, s.options.Now().UnixMilli())
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return fail(409, "UPLOAD_IN_PROGRESS", "图片仍在上传或核对，请稍后使用同一文件重试")
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	defer func() {
		if err != nil {
			s.DB.Exec(context.WithoutCancel(ctx), "UPDATE media_upload_operations SET state='unknown',error=?,lease_owner=NULL,lease_until=NULL,updated_at=? WHERE operation_id=? AND lease_owner=?", "尚未确认上传结果，请保留原文件并重试", s.now(), id, owner)
			err = fail(502, "UPLOAD_UNKNOWN", "尚未确认上传结果，请保留原文件并重试")
		}
	}()
	result, e := s.options.DeliverObject(ctx, DeliveryRequest{Legacy: true, AssetJobID: id, FileID: row.String("media_id"), Binding: binding, ObjectKey: row.String("object_key"), URL: row.String("original_url"), SourcePath: path, Expected: storage.Object{Owner: row.String("media_id"), SHA256: digest, Size: size, MIME: mime}}, func(json.RawMessage) error { return s.authorize(ctx, p, "media.write") })
	if e != nil {
		return nil, e
	}
	if !result.Verified {
		return nil, fail(502, "UPLOAD_UNKNOWN", "尚未确认上传结果，请保留原文件并重试")
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "media.write"); e != nil {
			return e
		}
		current, e := s.DB.One(ctx, "SELECT * FROM media_upload_operations WHERE operation_id=?", id)
		if e != nil {
			return e
		}
		if current.String("lease_owner") != owner {
			return fail(409, "UPLOAD_IN_PROGRESS", "图片正在核对，请稍后刷新")
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO media(id,object_key,url,original_url,name,mime,size,sha256,created_at) VALUES(?,?,?,?,?,?,?,?,?)", row["media_id"], row["object_key"], row["url"], row["original_url"], row["name"], row["mime"], row["size"], row["sha256"], row["created_at"]); e != nil {
			return e
		}
		if e = s.writeMediaDetails(ctx, map[string]any{"id": row["media_id"], "name": row["name"], "alt": row["alt"], "group": row["group_name"], "archivedAt": nil, "revision": 1, "updatedAt": s.now()}); e != nil {
			return e
		}
		if e = s.Security.OwnMedia(ctx, row.String("media_id"), p); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE media_upload_operations SET state='succeeded',lease_owner=NULL,lease_until=NULL,error=NULL,updated_at=? WHERE operation_id=?", s.now(), id); e != nil {
			return e
		}
		if e = s.audit(ctx, "media.upload", row.String("media_id")); e != nil {
			return e
		}
		out, e = s.Media(ctx, row.String("media_id"))
		return e
	})
	return
}

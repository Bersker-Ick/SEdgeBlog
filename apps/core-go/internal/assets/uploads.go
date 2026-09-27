package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type UploadInput struct {
	OperationID     string `json:"operationId"`
	StoragePolicyID string `json:"storagePolicyId"`
	Name            string `json:"name"`
	MIME            string `json:"mime"`
	Size            int64  `json:"size"`
	SHA256          string `json:"sha256"`
	Alt             string `json:"alt"`
	Group           string `json:"group"`
}

func (s *Service) CreateUpload(ctx context.Context, p *security.Principal, raw any) (out map[string]any, err error) {
	var input UploadInput
	o, e := parse("AssetUploadSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	if e = s.authorize(ctx, p, "media.write"); e != nil {
		return nil, e
	}
	hash, e := cryptox.LegacyJSONHash(o)
	if e != nil {
		return nil, e
	}
	checkPrior := func(ctx context.Context) (bool, error) {
		existing, e := s.DB.One(ctx, "SELECT account_id,request_hash FROM asset_uploads WHERE id=?", input.OperationID)
		if e != nil {
			return false, e
		}
		if existing == nil {
			return false, nil
		}
		if existing.String("account_id") != p.AccountID || existing.String("request_hash") != hash {
			return false, fail(409, "ASSET_UPLOAD_CONFLICT", "上传编号对应其他文件，请重新选择")
		}
		out, e = s.UploadReceipt(ctx, p, input.OperationID)
		return true, e
	}
	if exists, e := checkPrior(ctx); exists || e != nil {
		return out, e
	}
	t, e := declared(input.Name, input.MIME, input.Size)
	if e != nil {
		return nil, e
	}
	binding, e := s.Storage.Select(ctx, p, input.StoragePolicyID, t.Kind, false)
	if e != nil {
		return nil, e
	}
	policy, e := s.ScanPolicy(ctx)
	if e != nil {
		return nil, e
	}
	if t.Kind != "image" && policy.Enabled && !s.available("scan") {
		return nil, fail(409, "ASSET_SCANNER_UNAVAILABLE", "附件上传尚未启用，请联系管理员配置扫描组件")
	}
	if t.Kind != "image" && !s.available("inspect") {
		return nil, fail(409, "MEDIA_PROBE_UNAVAILABLE", "音视频检查未完成，请检查文件与媒体组件")
	}
	if e = s.space(ctx, input.Size); e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "media.write"); e != nil {
			return e
		}
		if exists, e := checkPrior(ctx); exists || e != nil {
			return e
		}
		active, e := s.DB.One(ctx, "SELECT count(*) n FROM asset_uploads WHERE account_id=? AND state IN ('receiving','validating') AND expires_at>?", p.AccountID, s.now())
		if e != nil {
			return e
		}
		if active.Int("n") >= 2 {
			return fail(429, "ASSET_UPLOAD_LIMIT", "请先完成或取消当前上传，再选择新文件")
		}
		reserved, e := s.DB.One(ctx, "SELECT COALESCE(sum(size),0) n FROM asset_uploads WHERE state IN ('receiving','validating') AND expires_at>?", s.now())
		if e != nil {
			return e
		}
		if reserved.Int("n")+input.Size > 2<<30 {
			return fail(507, "ASSET_TEMP_QUOTA", "暂存空间不足，请稍后重试")
		}
		if e = s.quota(ctx, input.Size); e != nil {
			return e
		}
		policy, e = s.ScanPolicy(ctx)
		if e != nil {
			return e
		}
		if t.Kind != "image" && policy.Enabled && !s.available("scan") {
			return fail(409, "ASSET_SCANNER_UNAVAILABLE", "附件上传尚未启用，请联系管理员配置扫描组件")
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO asset_uploads VALUES(?,?,?,?,?,?,?,?,?,'receiving',NULL,NULL,?,?,NULL,NULL,NULL)", input.OperationID, p.AccountID, hash, input.Name, input.MIME, input.Size, input.SHA256, input.Alt, input.Group, s.stamp(s.options.Now().Add(24*time.Hour)), s.now()); e != nil {
			return e
		}
		if e = s.Storage.AuthorizeBinding(ctx, p, binding, t.Kind, false); e != nil {
			return e
		}
		if e = s.Security.BindAgentJob(ctx, p, "asset-upload", input.OperationID); e != nil {
			return e
		}
		if e = s.bindStorage(ctx, "upload", input.OperationID, binding); e != nil {
			return e
		}
		if e = s.bindScan(ctx, "upload", input.OperationID, policy.Revision); e != nil {
			return e
		}
		if e = s.audit(ctx, "asset.upload.start", input.OperationID); e != nil {
			return e
		}
		out, e = s.UploadReceipt(ctx, p, input.OperationID)
		return e
	})
	return
}
func (s *Service) receiving(ctx context.Context, p *security.Principal, id string) (database.Row, error) {
	if e := s.authorize(ctx, p, "media.write"); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM asset_uploads WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("account_id") != p.AccountID {
		return nil, fail(404, "ASSET_UPLOAD_MISSING", "上传记录不存在")
	}
	if _, e = s.Security.RecheckAgentJob(ctx, p, "asset-upload", id); e != nil {
		return nil, e
	}
	b, e := s.Binding(ctx, "upload", id)
	if e != nil {
		return nil, e
	}
	t, e := declared(row.String("name"), row.String("mime"), row.Int("size"))
	if e != nil {
		return nil, e
	}
	if e = s.Storage.AuthorizeBinding(ctx, p, b, t.Kind, false); e != nil {
		return nil, e
	}
	if row.String("expires_at") <= s.now() {
		return nil, fail(410, "ASSET_UPLOAD_EXPIRED", "上传已过期，请重新选择文件")
	}
	if row.String("state") != "receiving" {
		return nil, fail(409, "ASSET_UPLOAD_STATE", "上传已进入检查或已取消，请刷新状态")
	}
	return row, nil
}
func (s *Service) ReceivePart(ctx context.Context, p *security.Principal, id string, part int64, digest string, body io.ReadCloser) (out map[string]any, err error) {
	if part < 0 || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(digest) {
		return nil, fail(400, "ASSET_PART", "上传分片编号无效")
	}
	row, e := s.receiving(ctx, p, id)
	if e != nil {
		return nil, e
	}
	count := (row.Int("size") + protocol.PartBytes - 1) / protocol.PartBytes
	if part >= count || body == nil {
		return nil, fail(400, "ASSET_PART", "上传分片编号无效")
	}
	defer body.Close()
	expected := min(protocol.PartBytes, row.Int("size")-part*protocol.PartBytes)
	prior, e := s.DB.One(ctx, "SELECT * FROM asset_parts WHERE upload_id=? AND part=?", id, part)
	if e != nil {
		return nil, e
	}
	if prior != nil {
		if prior.String("sha256") != digest {
			return nil, fail(409, "ASSET_PART_CONFLICT", "分片与已接收内容不同，请重新选择原文件")
		}
		return s.UploadReceipt(ctx, p, id)
	}
	owner, e := database.NewID()
	if e != nil {
		return nil, e
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.receiving(ctx, p, id); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "DELETE FROM asset_part_leases WHERE expires_at<?", s.options.Now().UnixMilli()); e != nil {
			return e
		}
		active, e := s.DB.One(ctx, "SELECT count(*) n FROM asset_part_leases l JOIN asset_uploads u ON u.id=l.upload_id WHERE u.account_id=?", p.AccountID)
		if e != nil {
			return e
		}
		if active.Int("n") >= 2 {
			return fail(429, "ASSET_PART_BUSY", "已有分片正在接收，请稍后继续")
		}
		r, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO asset_part_leases VALUES(?,?,?,?)", id, part, owner, s.options.Now().UnixMilli()+90000)
		if e != nil {
			return e
		}
		n, _ := r.RowsAffected()
		if n == 0 {
			return fail(409, "ASSET_PART_BUSY", "此分片正在接收，请稍后核对")
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	defer func() {
		_, _ = s.DB.Exec(context.WithoutCancel(ctx), "DELETE FROM asset_part_leases WHERE upload_id=? AND part=? AND owner=?", id, part, owner)
	}()
	partial, e := database.NewID()
	if e != nil {
		return nil, e
	}
	tempRelative := "uploads/" + id + "/" + partial + ".partial"
	temp, e := s.path(tempRelative)
	if e != nil {
		return nil, e
	}
	if e = os.MkdirAll(filepath.Dir(temp), 0700); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	defer os.Remove(temp)
	timer := time.AfterFunc(60*time.Second, func() { body.Close() })
	defer timer.Stop()
	hash := sha256.New()
	size, e := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, expected+1))
	if e != nil {
		return nil, e
	}
	if size > expected {
		return nil, fail(413, "ASSET_PART_SIZE", "上传分片超过预期大小")
	}
	if size != expected || hex.EncodeToString(hash.Sum(nil)) != digest {
		return nil, fail(400, "ASSET_PART_HASH", "上传分片校验失败，请重试")
	}
	if e = f.Sync(); e != nil {
		return nil, e
	}
	if e = f.Close(); e != nil {
		return nil, e
	}
	if _, e = s.receiving(ctx, p, id); e != nil {
		return nil, e
	}
	path := fmt.Sprintf("uploads/%s/%d-%s.part", id, part, digest)
	destination, e := s.path(path)
	if e != nil {
		return nil, e
	}
	if e = linkVerified(temp, destination, size, digest); e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.receiving(ctx, p, id); e != nil {
			return e
		}
		existing, e := s.DB.One(ctx, "SELECT sha256 FROM asset_parts WHERE upload_id=? AND part=?", id, part)
		if e != nil {
			return e
		}
		if existing != nil && existing.String("sha256") != digest {
			return fail(409, "ASSET_PART_CONFLICT", "分片已被不同内容占用")
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO asset_parts VALUES(?,?,?,?,?)", id, part, size, digest, path); e != nil {
			return e
		}
		out, e = s.UploadReceipt(ctx, p, id)
		return e
	})
	return
}
func (s *Service) CompleteUpload(ctx context.Context, p *security.Principal, id string) (out map[string]any, err error) {
	if e := s.authorize(ctx, p, "media.write"); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM asset_uploads WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("account_id") != p.AccountID {
		return nil, fail(404, "ASSET_UPLOAD_MISSING", "上传记录不存在")
	}
	if sourceID := row.String("source_id"); sourceID != "" {
		source, e := s.DB.One(ctx, "SELECT id FROM asset_sources WHERE id=?", sourceID)
		if e != nil {
			return nil, e
		}
		if source != nil {
			return s.UploadReceipt(ctx, p, id)
		}
	}
	if row.String("state") == "validating" && row.Int("lease_until") < s.options.Now().UnixMilli() {
		if _, e = s.DB.Exec(ctx, "UPDATE asset_uploads SET state='receiving',lease_owner=NULL WHERE id=? AND lease_until<?", id, s.options.Now().UnixMilli()); e != nil {
			return nil, e
		}
	}
	row, e = s.receiving(ctx, p, id)
	if e != nil {
		return nil, e
	}
	parts, e := s.DB.Query(ctx, "SELECT * FROM asset_parts WHERE upload_id=? ORDER BY part", id)
	if e != nil {
		return nil, e
	}
	if int64(len(parts)) != (row.Int("size")+protocol.PartBytes-1)/protocol.PartBytes {
		return nil, fail(409, "ASSET_PARTS_MISSING", "还有文件分片未上传，请继续上传")
	}
	owner, e := database.NewID()
	if e != nil {
		return nil, e
	}
	sourceID := row.String("source_id")
	if sourceID == "" {
		sourceID, e = database.NewID()
		if e != nil {
			return nil, e
		}
	}
	r, e := s.DB.Exec(ctx, "UPDATE asset_uploads SET state='validating',lease_owner=?,lease_until=?,source_id=? WHERE id=? AND state='receiving'", owner, s.options.Now().UnixMilli()+120000, sourceID, id)
	if e != nil {
		return nil, e
	}
	changed, _ := r.RowsAffected()
	if changed == 0 {
		return nil, fail(409, "ASSET_UPLOAD_BUSY", "文件正在检查，请稍后刷新")
	}
	owns := func(ctx context.Context) bool {
		r, e := s.DB.One(ctx, "SELECT 1 FROM asset_uploads WHERE id=? AND lease_owner=? AND state='validating'", id, owner)
		return e == nil && r != nil
	}
	defer func() {
		if err != nil && owns(context.WithoutCancel(ctx)) {
			message := "文件检查未完成，请取消后重新上传"
			var a *apierr.Error
			if errors.As(err, &a) {
				message = a.Message
			}
			_, _ = s.DB.Exec(context.WithoutCancel(ctx), "UPDATE asset_uploads SET state='failed',error=?,lease_owner=NULL,lease_until=NULL WHERE id=? AND lease_owner=?", message, id, owner)
		}
	}()
	t, e := declared(row.String("name"), row.String("mime"), row.Int("size"))
	if e != nil {
		return nil, e
	}
	path := "sources/" + sourceID + "/original." + t.Extension
	destination, e := s.path(path)
	if e != nil {
		return nil, e
	}
	if e = s.space(ctx, row.Int("size")); e != nil {
		return nil, e
	}
	if e = os.MkdirAll(filepath.Dir(destination), 0700); e != nil {
		return nil, e
	}
	partial, e := database.NewID()
	if e != nil {
		return nil, e
	}
	temp := filepath.Join(filepath.Dir(destination), partial+".partial")
	output, e := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, e
	}
	defer output.Close()
	defer os.Remove(temp)
	hash := sha256.New()
	total := int64(0)
	for i, part := range parts {
		if part.Int("part") != int64(i) {
			return nil, fail(400, "ASSET_PART_HASH", "暂存分片校验失败，请重新上传")
		}
		partPath, e := s.path(part.String("path"))
		if e != nil {
			return nil, e
		}
		actual, digest, e := DigestFile(partPath)
		if e != nil {
			return nil, e
		}
		if actual != part.Int("size") || digest != part.String("sha256") {
			return nil, fail(400, "ASSET_PART_HASH", "暂存分片校验失败，请重新上传")
		}
		f, e := os.Open(partPath)
		if e != nil {
			return nil, e
		}
		n, e := io.Copy(io.MultiWriter(output, hash), io.LimitReader(f, part.Int("size")+1))
		f.Close()
		if e != nil {
			return nil, e
		}
		total += n
		if total > row.Int("size") {
			return nil, fail(400, "ASSET_UPLOAD_HASH", "文件摘要不匹配，请重新选择同一文件")
		}
	}
	if e = output.Sync(); e != nil {
		return nil, e
	}
	if e = output.Close(); e != nil {
		return nil, e
	}
	if total != row.Int("size") || hex.EncodeToString(hash.Sum(nil)) != row.String("sha256") {
		return nil, fail(400, "ASSET_UPLOAD_HASH", "文件摘要不匹配，请重新选择同一文件")
	}
	if e = validateType(temp, row.String("name"), row.String("mime"), row.Int("size")); e != nil {
		return nil, e
	}
	if e = s.authorize(ctx, p, "media.write"); e != nil {
		return nil, e
	}
	if !owns(ctx) {
		return nil, fail(409, "ASSET_UPLOAD_BUSY", "上传状态已变更，请刷新")
	}
	if e = linkVerified(temp, destination, row.Int("size"), row.String("sha256")); e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "media.write"); e != nil {
			return e
		}
		if !owns(ctx) {
			return fail(409, "ASSET_UPLOAD_BUSY", "上传状态已变更")
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO asset_sources(id,account_id,name,mime,kind,size,sha256,path,alt,group_name,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", sourceID, p.AccountID, row["name"], t.Canonical, t.Kind, row["size"], row["sha256"], path, row["alt"], row["group_name"], s.now()); e != nil {
			return e
		}
		source, e := s.Source(ctx, sourceID)
		if e != nil {
			return e
		}
		binding, e := s.Binding(ctx, "upload", id)
		if e != nil {
			return e
		}
		policy, e := s.scanBinding(ctx, "upload", id)
		if e != nil {
			return e
		}
		version, e := s.enqueueVersion(ctx, p, source, map[string]any{}, binding, policy)
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO asset_scan_bindings SELECT 'required-version',?,revision FROM asset_scan_bindings WHERE entity_type='required-upload' AND entity_id=? ON CONFLICT(entity_type,entity_id) DO UPDATE SET revision=MAX(revision,excluded.revision)", version["versionId"], id); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_uploads SET state='processing',job_id=?,lease_owner=NULL,lease_until=NULL,error=NULL WHERE id=?", version["jobId"], id); e != nil {
			return e
		}
		if e = s.audit(ctx, "asset.source.create", sourceID); e != nil {
			return e
		}
		out, e = s.UploadReceipt(ctx, p, id)
		return e
	})
	if err == nil {
		_ = os.RemoveAll(filepath.Join(s.options.Root, "uploads", id))
	}
	return
}
func (s *Service) CancelUpload(ctx context.Context, p *security.Principal, id string) (out map[string]any, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "media.write"); e != nil {
			return e
		}
		r, e := s.DB.One(ctx, "SELECT state,account_id FROM asset_uploads WHERE id=?", id)
		if e != nil {
			return e
		}
		if r == nil || r.String("account_id") != p.AccountID {
			return fail(404, "ASSET_UPLOAD_MISSING", "上传记录不存在")
		}
		if r.String("state") != "cancelled" {
			change, e := s.DB.Exec(ctx, "UPDATE asset_uploads SET state='cancelled',error=NULL WHERE id=? AND account_id=? AND state IN ('receiving','failed') AND NOT EXISTS(SELECT 1 FROM asset_sources WHERE id=asset_uploads.source_id)", id, p.AccountID)
			if e != nil {
				return e
			}
			n, _ := change.RowsAffected()
			if n == 0 {
				return fail(409, "ASSET_CANCEL_STATE", "文件已进入处理或上传，请刷新状态后核对")
			}
		}
		out = map[string]any{"cancelled": true}
		return nil
	})
	return
}

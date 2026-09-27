package assets

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

// RunJob advances at most one persistent asset job. id empty selects the oldest
// eligible job. A lease covers both local work and cloud reconciliation.
func (s *Service) RunJob(ctx context.Context, id string) (worked bool, err error) {
	if e := os.MkdirAll(s.options.Root, 0700); e != nil {
		return false, e
	}
	owner, e := database.NewID()
	if e != nil {
		return false, e
	}
	var job database.Row
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		r, e := s.DB.Exec(ctx, "INSERT INTO asset_lock VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at WHERE asset_lock.expires_at<?", owner, s.options.Now().UnixMilli()+120000, s.options.Now().UnixMilli())
		if e != nil {
			return e
		}
		n, _ := r.RowsAffected()
		if n == 0 {
			return nil
		}
		stale, e := s.DB.Query(ctx, "SELECT id,state FROM asset_jobs WHERE lease_owner IS NOT NULL AND lease_until<?", s.options.Now().UnixMilli())
		if e != nil {
			return e
		}
		for _, r := range stale {
			state := "processing"
			message := "处理已中断，可重新检查"
			if r.String("state") == "uploading" {
				state = "unknown"
				message = "上传已中断，请先核对远端结果"
			} else if r.String("state") == "scanning" {
				state = "scanning"
			}
			if e = s.setJobState(ctx, r.String("id"), state, message, 0); e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "UPDATE asset_jobs SET lease_owner=NULL,lease_until=NULL WHERE id=?", r["id"]); e != nil {
				return e
			}
		}
		query := "SELECT j.*,v.source_id,v.recipe,v.processor_version FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.state='processing' AND j.lease_owner IS NULL"
		args := []any{}
		if id != "" {
			query += " AND j.id=?"
			args = append(args, id)
		}
		query += " ORDER BY j.created_at,j.rowid LIMIT 1"
		job, e = s.DB.One(ctx, query, args...)
		if e != nil {
			return e
		}
		if job == nil {
			_, e = s.DB.Exec(ctx, "DELETE FROM asset_lock WHERE owner=?", owner)
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE asset_jobs SET lease_owner=?,lease_until=?,attempts=attempts+1,updated_at=? WHERE id=?", owner, s.options.Now().UnixMilli()+120000, s.now(), job["id"])
		return e
	})
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, nil
	}
	worked = true
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var lost atomic.Bool
	owned := func(checkCtx context.Context) bool {
		if lost.Load() {
			return false
		}
		r, e := s.DB.One(checkCtx, "SELECT 1 FROM asset_jobs j JOIN asset_lock l ON l.id=1 WHERE j.id=? AND j.lease_owner=? AND j.lease_until>? AND l.owner=? AND l.expires_at>?", job["id"], owner, s.options.Now().UnixMilli(), owner, s.options.Now().UnixMilli())
		return e == nil && r != nil
	}
	guard := func(checkCtx context.Context) error {
		if e := checkCtx.Err(); e != nil {
			return e
		}
		if !owned(checkCtx) {
			return errors.New("asset job lease lost")
		}
		_, e := s.jobActor(checkCtx, job)
		return e
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if !owned(runCtx) {
					lost.Store(true)
					cancel()
					return
				}
				e := s.DB.Tx(runCtx, func(ctx context.Context) error {
					if !owned(ctx) {
						return errors.New("lease lost")
					}
					if _, e := s.DB.Exec(ctx, "UPDATE asset_lock SET expires_at=? WHERE id=1 AND owner=?", s.options.Now().UnixMilli()+120000, owner); e != nil {
						return e
					}
					_, e := s.DB.Exec(ctx, "UPDATE asset_jobs SET lease_until=? WHERE id=? AND lease_owner=?", s.options.Now().UnixMilli()+120000, job["id"], owner)
					return e
				})
				if e != nil {
					lost.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	externalStarted := false
	workErr := func() error {
		if e := guard(runCtx); e != nil {
			return e
		}
		source, e := s.Source(runCtx, job.String("source_id"))
		if e != nil {
			return e
		}
		original, e := s.path(source.String("path"))
		if e != nil {
			return e
		}
		size, digest, e := DigestFile(original)
		if e != nil {
			return e
		}
		if size != source.Int("size") || digest != source.String("sha256") {
			return &storage.ObjectMismatch{Message: "原始文件已改变，请从备份恢复"}
		}
		if e = guard(runCtx); e != nil {
			return e
		}
		files, e := s.prepareFiles(runCtx, job, source, original, guard)
		if e != nil {
			return e
		}
		if files == nil {
			return nil
		}
		if e = s.ensureDeliveryScan(runCtx, job, original, guard); e != nil {
			return e
		}
		b, e := s.Binding(runCtx, "version", job.String("version_id"))
		if e != nil {
			return e
		}
		config, e := s.Storage.Config(runCtx, b)
		if e != nil {
			return e
		}
		if b.Driver != "local-bundle" && s.options.DeliverObject == nil {
			return fail(503, "EXECUTOR_UNAVAILABLE", "此任务的执行服务尚未配置")
		}
		for _, file := range files {
			if e = s.checkDeliveryScan(runCtx, job); e != nil {
				return e
			}
			if e = guard(runCtx); e != nil {
				return e
			}
			local, e := s.path(file.String("path"))
			if e != nil {
				return e
			}
			size, digest, e := DigestFile(local)
			if e != nil {
				return e
			}
			if e = guard(runCtx); e != nil {
				return e
			}
			if size != file.Int("size") || digest != file.String("sha256") {
				return &storage.ObjectMismatch{Message: "版本文件校验失败，请从备份恢复"}
			}
			if file.String("storage_id") != "" && file.String("storage_id") != b.Identity {
				return &storage.ObjectMismatch{Message: "素材存储位置已变更，请恢复原配置后核对"}
			}
			if b.Driver == "local-bundle" {
				extension := strings.TrimPrefix(filepath.Ext(file.String("path")), ".")
				extra := ""
				if source.String("kind") == "pdf" {
					extra = "pdf/"
				}
				key := "_media/" + job.String("version_id") + "/" + extra + file.String("id") + "." + extension
				file["object_key"] = key
				file["url"] = "/" + key
				if e = s.DB.Tx(runCtx, func(ctx context.Context) error {
					if e := guard(ctx); e != nil {
						return e
					}
					_, e := s.DB.Exec(ctx, "UPDATE asset_files SET object_key=?,url=?,storage_id=?,remote_verified=1,checkpoint=NULL WHERE id=?", key, file["url"], b.Identity, file["id"])
					return e
				}); e != nil {
					return e
				}
				continue
			}
			if file.String("object_key") == "" {
				key := config.Prefix + "/assets/" + source.String("id") + "/" + job.String("version_id") + "/" + file.String("id") + filepath.Ext(file.String("path"))
				if e = s.DB.Tx(runCtx, func(ctx context.Context) error {
					if e := guard(ctx); e != nil {
						return e
					}
					_, e := s.DB.Exec(ctx, "UPDATE asset_files SET object_key=?,url=?,storage_id=? WHERE id=?", key, config.PublicBaseURL+"/"+key, b.Identity, file["id"])
					return e
				}); e != nil {
					return e
				}
				file["object_key"], file["url"] = key, config.PublicBaseURL+"/"+key
			}
			expected := storage.Object{Owner: file.String("id"), SHA256: file.String("sha256"), Size: file.Int("size"), MIME: file.String("mime")}
			if e = s.setJobState(runCtx, job.String("id"), "uploading", nil, 65); e != nil {
				return e
			}
			externalStarted = true
			saveCheckpoint := func(raw json.RawMessage) error {
				if e := guard(runCtx); e != nil {
					return e
				}
				if len(raw) > 100000 || !json.Valid(raw) {
					return errors.New("checkpoint invalid")
				}
				_, e := s.DB.Exec(runCtx, "UPDATE asset_files SET checkpoint=? WHERE id=?", string(raw), file["id"])
				return e
			}
			if e = s.checkDeliveryScan(runCtx, job); e != nil {
				return e
			}
			delivered, e := s.options.DeliverObject(runCtx, DeliveryRequest{AssetJobID: job.String("id"), FileID: file.String("id"), Binding: b, ObjectKey: file.String("object_key"), URL: file.String("url"), SourcePath: local, Expected: expected, Checkpoint: json.RawMessage(file.String("checkpoint")), ReconcileOnly: job.String("action") == "reconcile", VerifyDelivery: source.String("kind") != "image", Download: source.String("kind") == "pdf"}, saveCheckpoint)
			if e != nil {
				return e
			}
			if e = guard(runCtx); e != nil {
				return e
			}
			if !delivered.Verified {
				return errors.New("remote verification pending")
			}
			if e = s.DB.Tx(runCtx, func(ctx context.Context) error {
				if e := guard(ctx); e != nil {
					return e
				}
				_, e := s.DB.Exec(ctx, "UPDATE asset_files SET remote_verified=1,checkpoint=NULL WHERE id=?", file["id"])
				return e
			}); e != nil {
				return e
			}
		}
		return s.DB.Tx(runCtx, func(ctx context.Context) error {
			if e := guard(ctx); e != nil {
				return e
			}
			if e := s.checkDeliveryScan(ctx, job); e != nil {
				return e
			}
			actor, e := s.jobActor(ctx, job)
			if e != nil {
				return e
			}
			source, e := s.Source(ctx, source.String("id"))
			if e != nil {
				return e
			}
			var original database.Row
			for _, file := range files {
				if file.String("role") == "original" {
					original = file
				}
			}
			if original == nil {
				return errors.New("original output missing")
			}
			if source.String("kind") == "image" {
				version, e := s.DB.One(ctx, "SELECT media_id FROM asset_versions WHERE id=?", job["version_id"])
				if e != nil {
					return e
				}
				if version.String("media_id") == "" {
					mediaID, e := database.NewID()
					if e != nil {
						return e
					}
					if _, e = s.DB.Exec(ctx, "INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)", mediaID, original["object_key"], original["url"], original["url"], source["name"], original["mime"], original["size"], original["sha256"], s.now()); e != nil {
						return e
					}
					var archived any
					if source.Bool("archived") {
						archived = s.now()
					}
					if _, e = s.DB.Exec(ctx, "INSERT INTO media_details VALUES(?,?,?,?,1,?)", mediaID, source["alt"], source["group_name"], archived, s.now()); e != nil {
						return e
					}
					ownerActor := *actor
					ownerActor.AccountID = source.String("account_id")
					if e = s.Security.OwnMedia(ctx, mediaID, &ownerActor); e != nil {
						return e
					}
					if _, e = s.DB.Exec(ctx, "UPDATE media_ownership SET shared=? WHERE media_id=?", source["shared"], mediaID); e != nil {
						return e
					}
					if _, e = s.DB.Exec(ctx, "UPDATE asset_versions SET media_id=? WHERE id=?", mediaID, job["version_id"]); e != nil {
						return e
					}
				}
			}
			if e = s.setJobState(ctx, job.String("id"), "ready", nil, 100); e != nil {
				return e
			}
			return s.audit(ctx, "asset.version.ready", job.String("version_id"))
		})
	}()
	cancel()
	<-done
	background := context.WithoutCancel(ctx)
	if workErr != nil && owned(background) {
		state := "failed"
		var mismatch *storage.ObjectMismatch
		var conflict *storage.WriteConflict
		var public *apierr.Error
		var securityErr *security.APIError
		isPublic := errors.As(workErr, &public) || errors.As(workErr, &securityErr)
		if !errors.As(workErr, &mismatch) && !errors.As(workErr, &conflict) && !isPublic && (externalStarted || job.String("action") == "reconcile") {
			state = "unknown"
		}
		message := "素材处理未完成，请检查文件与服务配置后重试"
		var delivery *storage.DeliveryError
		if isPublic || errors.As(workErr, &mismatch) || errors.As(workErr, &conflict) || errors.As(workErr, &delivery) {
			message = workErr.Error()
		} else if state == "unknown" {
			message = "远端结果尚未确认，请先核对再决定重试"
		} else if r, _ := utf8.DecodeRuneInString(workErr.Error()); r >= 0x4e00 && r <= 0x9fff {
			message = workErr.Error()
		}
		if public != nil && public.ErrorCode() == "ASSET_SCAN_REQUIRED" {
			state = "processing"
		}
		if public != nil && public.ErrorCode() == "ASSET_SCAN_UNAVAILABLE" {
			state = "scanning"
		}
		if e := s.setJobState(background, job.String("id"), state, message, 0); e != nil {
			err = e
		}
	}
	if _, e := s.DB.Exec(background, "UPDATE asset_jobs SET lease_owner=NULL,lease_until=NULL WHERE id=? AND lease_owner=?", job["id"], owner); err == nil {
		err = e
	}
	if _, e := s.DB.Exec(background, "DELETE FROM asset_lock WHERE owner=?", owner); err == nil {
		err = e
	}
	return worked, err
}
func (s *Service) prepareFiles(ctx context.Context, job, source database.Row, original string, guard func(context.Context) error) ([]database.Row, error) {
	files, e := s.DB.Query(ctx, "SELECT * FROM asset_files WHERE version_id=? ORDER BY role", job["version_id"])
	if e != nil {
		return nil, e
	}
	transfer, e := s.DB.One(ctx, "SELECT source_version_id FROM asset_transfers WHERE version_id=?", job["version_id"])
	if e != nil {
		return nil, e
	}
	if source.String("scan_state") == "rejected" && (len(files) > 0 || transfer != nil) {
		return nil, fail(422, "ASSET_SCAN_REJECTED", "附件未通过检查，请移除文件并使用可信来源重新导出")
	}
	if transfer != nil {
		originals, e := s.DB.Query(ctx, "SELECT * FROM asset_files WHERE version_id=? AND remote_verified=1 ORDER BY role", transfer["source_version_id"])
		if e != nil {
			return nil, e
		}
		if len(originals) == 0 {
			return nil, &storage.ObjectMismatch{Message: "原版本文件缺失"}
		}
		existing := map[string]database.Row{}
		for _, file := range files {
			existing[file.String("role")] = file
		}
		additional := int64(0)
		for _, file := range originals {
			if existing[file.String("role")] == nil {
				additional += file.Int("size")
			}
		}
		if e = s.space(ctx, additional); e != nil {
			return nil, e
		}
		for _, file := range originals {
			if e = guard(ctx); e != nil {
				return nil, e
			}
			path, e := s.path(file.String("path"))
			if e != nil {
				return nil, e
			}
			size, digest, e := DigestFile(path)
			if e != nil {
				return nil, e
			}
			if size != file.Int("size") || digest != file.String("sha256") {
				return nil, &storage.ObjectMismatch{Message: "原版本文件校验失败"}
			}
			if old := existing[file.String("role")]; old != nil {
				if old.Int("size") != size || old.String("sha256") != digest {
					return nil, &storage.ObjectMismatch{Message: "转存文件不一致"}
				}
				continue
			}
			relative := "versions/" + job.String("version_id") + "/" + filepath.Base(file.String("path"))
			target, e := s.path(relative)
			if e != nil {
				return nil, e
			}
			if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
				return nil, e
			}
			if e = linkVerified(path, target, size, digest); e != nil {
				return nil, e
			}
			if e = s.DB.Tx(ctx, func(ctx context.Context) error {
				if e := guard(ctx); e != nil {
					return e
				}
				fileID, e := database.NewID()
				if e != nil {
					return e
				}
				_, e = s.DB.Exec(ctx, "INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,width,height) VALUES(?,?,?,?,?,?,?,?,?)", fileID, job["version_id"], file["role"], relative, file["mime"], size, digest, file["width"], file["height"])
				return e
			}); e != nil {
				return nil, e
			}
		}
		return s.DB.Query(ctx, "SELECT * FROM asset_files WHERE version_id=? ORDER BY role", job["version_id"])
	}
	if len(files) > 0 {
		return files, nil
	}
	if job.String("action") == "reconcile" {
		return nil, &storage.ObjectMismatch{Message: "没有可核对的上传记录"}
	}
	additional := source.Int("size")
	if source.String("kind") == "image" {
		additional = protocol.OutputLimit
	}
	if e = s.space(ctx, additional); e != nil {
		return nil, e
	}
	if e = guard(ctx); e != nil {
		return nil, e
	}
	if source.String("kind") == "image" {
		output, e := os.MkdirTemp(s.options.Root, "processing-")
		if e != nil {
			return nil, e
		}
		defer os.RemoveAll(output)
		result, e := s.processedImage(ctx, job, original, output, guard)
		if e != nil {
			return nil, e
		}
		prepared := []database.Row{}
		for _, file := range result.Files {
			relative := "versions/" + job.String("version_id") + "/" + file.Name
			target, e := s.path(relative)
			if e != nil {
				return nil, e
			}
			if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
				return nil, e
			}
			if e = linkVerified(filepath.Join(output, file.Name), target, file.Size, file.SHA256); e != nil {
				return nil, e
			}
			fileID, e := database.NewID()
			if e != nil {
				return nil, e
			}
			prepared = append(prepared, database.Row{"id": fileID, "path": relative, "role": file.Role, "mime": file.MIME, "size": file.Size, "sha256": file.SHA256, "width": file.Width, "height": file.Height})
		}
		e = s.DB.Tx(ctx, func(ctx context.Context) error {
			if e := guard(ctx); e != nil {
				return e
			}
			for _, file := range prepared {
				if _, e := s.DB.Exec(ctx, "INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,width,height) VALUES(?,?,?,?,?,?,?,?,?)", file["id"], job["version_id"], file["role"], file["path"], file["mime"], file["size"], file["sha256"], file["width"], file["height"]); e != nil {
					return e
				}
			}
			if _, e := s.DB.Exec(ctx, "UPDATE asset_sources SET width=COALESCE(width,?),height=COALESCE(height,?),animated=?,scan_state='not-required' WHERE id=?", result.Width, result.Height, result.Animated, source["id"]); e != nil {
				return e
			}
			return s.setJobState(ctx, job.String("id"), "processing", nil, 55)
		})
		if e != nil {
			return nil, e
		}
	} else {
		policy, e := s.scanBinding(ctx, "version", job.String("version_id"))
		if e != nil {
			return nil, e
		}
		path, e := s.execute(ctx, job, "inspect", protocol.InspectRequest{SchemaVersion: 1, Kind: source.String("kind"), ScanPolicyRevision: policy.Revision}, original, guard)
		if e != nil {
			return nil, e
		}
		var inspection protocol.InspectResult
		if e = readResult(path, &inspection); e != nil {
			return nil, e
		}
		if inspection.MIME != source.String("mime") || inspection.Ext == "" || (inspection.Width != nil && (*inspection.Width <= 0 || *inspection.Width > protocol.DimensionLimit)) || (inspection.Height != nil && (*inspection.Height <= 0 || *inspection.Height > protocol.DimensionLimit)) {
			return nil, fail(400, "ASSET_SIGNATURE", "文件内容与名称或声明类型不符，请重新导出文件")
		}
		if e = s.DB.Tx(ctx, func(ctx context.Context) error {
			if e := guard(ctx); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "UPDATE asset_sources SET width=?,height=?,playable=? WHERE id=?", inspection.Width, inspection.Height, inspection.Playable, source["id"])
			return e
		}); e != nil {
			return nil, e
		}

		t, e := declared(source.String("name"), source.String("mime"), source.Int("size"))
		if e != nil {
			return nil, e
		}
		relative := "versions/" + job.String("version_id") + "/original." + t.Extension
		target, e := s.path(relative)
		if e != nil {
			return nil, e
		}
		if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			return nil, e
		}
		if e = linkVerified(original, target, source.Int("size"), source.String("sha256")); e != nil {
			return nil, e
		}
		if e = s.DB.Tx(ctx, func(ctx context.Context) error {
			if e := guard(ctx); e != nil {
				return e
			}
			fileID, e := database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,width,height) VALUES(?,?,?,?,?,?,?,?,?)", fileID, job["version_id"], "original", relative, source["mime"], source["size"], source["sha256"], inspection.Width, inspection.Height); e != nil {
				return e
			}
			return s.setJobState(ctx, job.String("id"), "processing", nil, 55)
		}); e != nil {
			return nil, e
		}
	}
	return s.DB.Query(ctx, "SELECT * FROM asset_files WHERE version_id=? ORDER BY role", job["version_id"])
}

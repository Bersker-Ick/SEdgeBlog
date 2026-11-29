package operations

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
)

func (s *Service) RunOne(ctx context.Context, owner string, external func() bool) (worked bool, err error) {
	if external == nil {
		external = func() bool { return true }
	}
	if !external() {
		return false, nil
	}
	ready, e := s.taskAuth().BackgroundReady(ctx)
	if e != nil || !ready {
		return false, e
	}
	if owner == "" {
		owner, e = database.NewID()
		if e != nil {
			return false, e
		}
	}
	acquired, e := s.DB.Exec(ctx, "INSERT INTO ops_lock VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at WHERE ops_lock.expires_at<?", owner, time.Now().UnixMilli()+900000, time.Now().UnixMilli())
	if e != nil {
		return false, e
	}
	n, e := acquired.RowsAffected()
	if e != nil || n == 0 {
		return false, e
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	owns := func() bool {
		if !external() || runCtx.Err() != nil {
			return false
		}
		r, e := s.DB.One(runCtx, "SELECT 1 FROM ops_lock WHERE id=1 AND owner=? AND expires_at>?", owner, time.Now().UnixMilli())
		return e == nil && r != nil
	}
	heartbeat, stop := context.WithCancel(runCtx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTicker(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-heartbeat.Done():
				return
			case <-timer.C:
				if !owns() {
					cancelRun()
					return
				}
				res, hbErr := s.DB.Exec(heartbeat, "UPDATE ops_lock SET expires_at=? WHERE id=1 AND owner=?", time.Now().UnixMilli()+900000, owner)
				if hbErr != nil {
					slog.Error("operations: ops_lock heartbeat failed, cancelling run", "owner", owner, "error", hbErr)
					cancelRun()
					return
				}
				if n, _ := res.RowsAffected(); n != 1 {
					slog.Warn("operations: ops_lock lease lost, cancelling run", "owner", owner)
					cancelRun()
					return
				}
			}
		}
	}()
	defer func() {
		stop()
		wg.Wait()
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = s.DB.Exec(cleanup, "DELETE FROM ops_lock WHERE owner=?", owner)
	}()
	if !owns() {
		return false, nil
	}
	if _, e = s.DB.Exec(runCtx, "UPDATE ops_backups SET state=CASE WHEN state IN ('uploading','checking') OR action='check' THEN 'unknown' ELSE 'queued' END,error='上次运行已中断，请核对状态' WHERE state IN ('running','uploading','checking')"); e != nil {
		return false, e
	}
	worked, e = s.runSchedules(runCtx, owns)
	if e != nil {
		return worked, e
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		r, cfg, e := s.settings(ctx)
		if e != nil {
			return e
		}
		if get(cfg, "enabled") != true || r.String("next_backup_at") == "" || r.String("next_backup_at") > database.Now() {
			return nil
		}
		if !owns() {
			return errOwnershipLost
		}
		if _, e = s.newBackup(ctx, "scheduled", extensions.Identity{Service: "backup-scheduler"}); e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE ops_settings SET next_backup_at=? WHERE id=1", time.Now().UTC().Add(time.Duration(num(cfg, "intervalHours"))*time.Hour).Format("2006-01-02T15:04:05.000Z"))
		return e
	})
	if e != nil {
		return worked, e
	}
	if e = s.CollectAlerts(ctx, owns); e != nil {
		return worked, e
	}
	if !owns() {
		return worked, nil
	}
	row, e := s.DB.One(ctx, "SELECT * FROM ops_backups WHERE state='queued' ORDER BY created_at,rowid LIMIT 1")
	if e != nil {
		return worked, e
	}
	if row == nil {
		return worked, s.retainBackups(ctx, owns)
	}
	worked = true
	state := "running"
	if row.String("action") == "check" {
		state = "checking"
	}
	if _, e = s.DB.Exec(ctx, "UPDATE ops_backups SET state=?,started_at=?,attempts=attempts+1,error=NULL WHERE id=?", state, database.Now(), row.String("id")); e != nil {
		return worked, e
	}
	remoteStarted := row.String("action") == "check"
	check := func() error {
		if !owns() {
			return errOwnershipLost
		}
		_, e := s.taskAuth().ValidateTask(ctx, "backup", row.String("id"), "backup-scheduler")
		return e
	}
	e = func() error {
		if e := check(); e != nil {
			return e
		}
		var remote BackupRemote
		if row.Bool("remote_required") {
			if s.Options.Remote == nil {
				return remoteMismatch{}
			}
			remote, e = s.Options.Remote(ctx)
			if e != nil {
				return e
			}
			if e = remote.AssertPrivate(ctx); e != nil {
				return e
			}
			if e = check(); e != nil {
				return e
			}
			if row.String("remote_target") != "" && row.String("remote_target") != remote.Identity() {
				return remoteMismatch{}
			}
			if row.String("remote_target") == "" {
				settings, _, e := s.settings(ctx)
				if e != nil {
					return e
				}
				key := remote.Prefix() + "/" + settings.String("instance_id") + "/" + row.String("id") + ".tar.gz"
				if _, e = s.DB.Exec(ctx, "UPDATE ops_backups SET remote_target=?,remote_key=? WHERE id=?", remote.Identity(), key, row.String("id")); e != nil {
					return e
				}
				row["remote_target"] = remote.Identity()
				row["remote_key"] = key
			}
		}
		root, e := s.root()
		if e != nil {
			return e
		}
		if row.String("backup_id") == "" {
			if row.String("action") == "check" {
				return remoteMismatch{}
			}
			backup, e := s.CreateFullBackup(ctx, func() bool { return check() == nil })
			if e != nil {
				return e
			}
			if e = check(); e != nil {
				return e
			}
			id, _ := backup["id"].(string)
			path := filepath.Join(root, "backups", id+".tar.gz")
			digest, e := fileDigest(path)
			if e != nil {
				return e
			}
			meta, e := fileDigest(path + ".json")
			if e != nil {
				return e
			}
			if e = check(); e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "UPDATE ops_backups SET backup_id=?,size=?,sha256=?,metadata_sha256=?,metadata_size=? WHERE id=?", id, digest.Size, digest.SHA256, meta.SHA256, meta.Size, row.String("id")); e != nil {
				return e
			}
			row["backup_id"] = id
			row["size"] = digest.Size
			row["sha256"] = digest.SHA256
			row["metadata_sha256"] = meta.SHA256
			row["metadata_size"] = meta.Size
		}
		if !idPattern.MatchString(row.String("backup_id")) {
			return remoteMismatch{}
		}
		path := filepath.Join(root, "backups", row.String("backup_id")+".tar.gz")
		for _, file := range []struct {
			path, key, sha string
			size           int64
		}{{path, row.String("remote_key"), row.String("sha256"), row.Int("size")}, {path + ".json", row.String("remote_key") + ".json", row.String("metadata_sha256"), row.Int("metadata_size")}} {
			if row.String("action") != "check" {
				digest, e := fileDigest(file.path)
				if e != nil {
					return e
				}
				if digest.SHA256 != file.sha || digest.Size != file.size {
					return remoteMismatch{}
				}
			}
			if remote == nil {
				continue
			}
			if e = check(); e != nil {
				return e
			}
			want := Expected{row.String("id"), file.sha, file.size}
			present, e := remote.Inspect(ctx, file.key, want)
			if e != nil {
				return e
			}
			if e = check(); e != nil {
				return e
			}
			if !present {
				if row.String("action") == "check" {
					return remoteMismatch{}
				}
				if _, e = s.DB.Exec(ctx, "UPDATE ops_backups SET state='uploading' WHERE id=?", row.String("id")); e != nil {
					return e
				}
				remoteStarted = true
				if e = remote.Put(ctx, file.key, file.path, want); e != nil {
					return e
				}
				if e = check(); e != nil {
					return e
				}
				present, e = remote.Inspect(ctx, file.key, want)
				if e != nil {
					return e
				}
				if !present {
					return errors.New("remote verification pending")
				}
			}
		}
		if e = check(); e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE ops_backups SET state='succeeded',remote_verified=?,finished_at=?,error=NULL,action='backup' WHERE id=?", remote != nil, database.Now(), row.String("id"))
		if e != nil {
			return e
		}
		return s.retainBackups(ctx, owns)
	}()
	if e != nil && owns() {
		var mismatch remoteMismatch
		unknown := remoteStarted && !errors.As(e, &mismatch)
		message := safeError(e, "备份未完成，请检查数据目录与存储连接后重试")
		state := "failed"
		if unknown {
			state = "unknown"
			message = "异地上传结果尚未确认，请核对结果后再决定重试"
		} else if errors.As(e, &mismatch) {
			message = "备份文件、归属或私有存储检查未通过，请检查配置与文件后重试"
		}
		if _, err = s.DB.Exec(ctx, "UPDATE ops_backups SET state=?,finished_at=?,error=? WHERE id=?", state, database.Now(), message, row.String("id")); err != nil {
			return worked, err
		}
	}
	return worked, s.CollectAlerts(ctx, owns)
}
func (s *Service) retainBackups(ctx context.Context, owns func() bool) error {
	_, cfg, e := s.settings(ctx)
	if e != nil {
		return e
	}
	root, e := s.root()
	if e != nil {
		return e
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM ops_backups WHERE state='succeeded' AND local_deleted_at IS NULL ORDER BY finished_at DESC,rowid DESC")
	if e != nil {
		return e
	}
	count := int(num(cfg, "retainCount"))
	if count < 1 {
		count = 1
	}
	if len(rows) <= count {
		return nil
	}
	for _, r := range rows[count:] {
		if !owns() {
			return nil
		}
		if !idPattern.MatchString(r.String("backup_id")) {
			continue
		}
		path := filepath.Join(root, "backups", r.String("backup_id")+".tar.gz")
		record, e := s.DB.One(ctx, "SELECT path FROM backups WHERE id=?", r.String("backup_id"))
		if e != nil {
			return e
		}
		if record == nil || filepath.Clean(record.String("path")) != path {
			continue
		}
		digest, e := fileDigest(path)
		if e != nil {
			continue
		}
		meta, e := fileDigest(path + ".json")
		if e != nil || digest.SHA256 != r.String("sha256") || meta.SHA256 != r.String("metadata_sha256") || !owns() {
			continue
		}
		if os.Remove(path) != nil {
			continue
		}
		if os.Remove(path+".json") != nil {
			continue
		}
		if !owns() {
			return nil
		}
		if e = s.DB.Tx(ctx, func(ctx context.Context) error {
			if _, e := s.DB.Exec(ctx, "DELETE FROM backups WHERE id=?", r.String("backup_id")); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "UPDATE ops_backups SET local_deleted_at=? WHERE id=?", database.Now(), r.String("id"))
			return e
		}); e != nil {
			return e
		}
	}
	return nil
}

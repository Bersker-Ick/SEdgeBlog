package assets

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

// RunRescan owns a separate durable job. It never changes an already delivered
// asset version or withdraws published content, even when a new scan rejects it.
func (s *Service) RunRescan(ctx context.Context, id string) (bool, error) {
	if e := os.MkdirAll(s.Root(), 0700); e != nil {
		return false, e
	}
	owner, e := database.NewID()
	if e != nil {
		return false, e
	}
	var job database.Row
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		now := s.options.Now().UnixMilli()
		claim, e := s.DB.Exec(ctx, "INSERT INTO asset_lock VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at WHERE asset_lock.expires_at<?", owner, now+120000, now)
		if e != nil {
			return e
		}
		n, _ := claim.RowsAffected()
		if n == 0 {
			return nil
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_rescan_jobs SET state='queued',lease_owner=NULL,lease_until=NULL WHERE state IN ('queued','scanning') AND lease_until<?", now); e != nil {
			return e
		}
		query := "SELECT * FROM asset_rescan_jobs WHERE state='queued' AND lease_owner IS NULL"
		params := []any{}
		if id != "" {
			query += " AND id=?"
			params = append(params, id)
		}
		job, e = s.DB.One(ctx, query+" ORDER BY created_at,rowid LIMIT 1", params...)
		if e != nil {
			return e
		}
		if job == nil {
			_, e = s.DB.Exec(ctx, "DELETE FROM asset_lock WHERE owner=?", owner)
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE asset_rescan_jobs SET state='scanning',lease_owner=?,lease_until=?,updated_at=? WHERE id=?", owner, now+120000, s.now(), job["id"])
		return e
	})
	if e != nil || job == nil {
		return false, e
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var lost atomic.Bool
	owned := func(ctx context.Context) bool {
		if lost.Load() {
			return false
		}
		r, e := s.DB.One(ctx, "SELECT 1 FROM asset_rescan_jobs j JOIN asset_lock l ON l.id=1 WHERE j.id=? AND j.lease_owner=? AND j.lease_until>? AND l.owner=? AND l.expires_at>?", job["id"], owner, s.options.Now().UnixMilli(), owner, s.options.Now().UnixMilli())
		return e == nil && r != nil
	}
	guard := func(ctx context.Context) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if !owned(ctx) {
			return errors.New("rescan lease lost")
		}
		p, e := s.Security.ResolveActor(ctx, job.String("username"))
		if e != nil {
			return e
		}
		if p.Role != "owner" || p.AccountID != job.String("actor_id") || p.SecurityVersion != job.Int("security_version") || p.PermissionsVersion != job.Int("permissions_version") {
			return fail(401, "ASSET_AUTH_CHANGED", "所有者账号已更新，请重新创建补扫任务")
		}
		p, e = s.Security.RecheckAgentJob(ctx, p, "asset-rescan", job.String("id"))
		if e != nil {
			return e
		}
		source, e := s.AuthorizeAsset(ctx, p, job.String("source_id"), true)
		if e != nil {
			return e
		}
		if source.Int("revision") != job.Int("source_revision") || source.String("sha256") != job.String("source_sha256") {
			return fail(409, "ASSET_CONFLICT", "素材已更新，请重新创建补扫任务")
		}
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-tick.C:
				e := s.DB.Tx(runCtx, func(ctx context.Context) error {
					if e := guard(ctx); e != nil {
						return e
					}
					if _, e := s.DB.Exec(ctx, "UPDATE asset_lock SET expires_at=? WHERE owner=?", s.options.Now().UnixMilli()+120000, owner); e != nil {
						return e
					}
					_, e := s.DB.Exec(ctx, "UPDATE asset_rescan_jobs SET lease_until=? WHERE id=? AND lease_owner=?", s.options.Now().UnixMilli()+120000, job["id"], owner)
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
		if size != source.Int("size") || digest != job.String("source_sha256") {
			return fail(409, "ASSET_SOURCE_CHANGED", "原始附件已改变，请从备份恢复后重试")
		}
		if e = s.space(runCtx, size); e != nil {
			return e
		}
		scan := protocol.ScanResult{State: "unavailable", Message: "附件检查服务暂不可用，请恢复服务后重新补扫"}
		if s.available("scan") {
			path, runErr := s.execute(runCtx, job, "scan", protocol.ScanRequest{SchemaVersion: 1, ScanPolicyRevision: job.Int("policy_revision")}, original, guard)
			if runErr == nil {
				e = readResult(path, &scan)
			} else {
				e = runErr
			}
			if e != nil {
				if e := guard(runCtx); e != nil {
					return e
				}
				scan = protocol.ScanResult{State: "unavailable", Message: "附件检查未完成，请恢复服务后重新补扫"}
			}
		}
		if scan.State != "clean" && scan.State != "rejected" && scan.State != "unavailable" {
			return errors.New("invalid rescan result")
		}
		return s.DB.Tx(runCtx, func(ctx context.Context) error {
			if e := guard(ctx); e != nil {
				return e
			}
			// An unavailable retry does not erase an earlier clean/rejected receipt.
			if scan.State != "unavailable" {
				if _, e := s.DB.Exec(ctx, "UPDATE asset_sources SET scan_state=?,scan_version=?,revision=revision+1 WHERE id=?", scan.State, scan.Version, job["source_id"]); e != nil {
					return e
				}
			}
			var message any
			if scan.State == "unavailable" {
				message = scan.Message
			}
			if _, e := s.DB.Exec(ctx, "UPDATE asset_rescan_jobs SET state=?,result=?,error=?,execution_job_id=(SELECT execution_job_id FROM asset_executor_jobs WHERE asset_job_id=? AND stage='scan'),updated_at=? WHERE id=?", scan.State, jsonText(scan), message, job["id"], s.now(), job["id"]); e != nil {
				return e
			}
			return s.audit(ctx, "asset.rescan."+scan.State, job.String("id"))
		})
	}()
	cancel()
	<-done
	background := context.WithoutCancel(ctx)
	// A service shutdown leaves the durable scan queued for the next worker.
	// Account/source conflicts still terminate the attempt with a receipt.
	if workErr != nil && ctx.Err() == nil && owned(background) {
		_, e = s.DB.Exec(background, "UPDATE asset_rescan_jobs SET state='failed',error='附件补扫未完成，请刷新素材后重新创建任务',updated_at=? WHERE id=?", s.now(), job["id"])
	}
	if _, err := s.DB.Exec(background, "UPDATE asset_rescan_jobs SET state=CASE WHEN state='scanning' THEN 'queued' ELSE state END,lease_owner=NULL,lease_until=NULL WHERE id=? AND lease_owner=?", job["id"], owner); e == nil {
		e = err
	}
	if _, err := s.DB.Exec(background, "DELETE FROM asset_lock WHERE owner=?", owner); e == nil {
		e = err
	}
	return true, e
}

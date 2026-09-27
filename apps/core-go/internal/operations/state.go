package operations

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

var errOwnershipLost = errors.New("operations ownership lost")

func safeError(e error, fallback string) string {
	var safe interface {
		ErrorCode() string
		Error() string
	}
	if errors.As(e, &safe) {
		return safe.Error()
	}
	return fallback
}
func (s *Service) Update(ctx context.Context, raw any) (map[string]any, error) {
	input, e := contracts.ParseObject("OperationsUpdateInputSchema", raw)
	if e != nil {
		return nil, e
	}
	cfg := get(input, "settings")
	if get(cfg, "remoteEnabled") == true {
		if s.Options.Remote == nil {
			return nil, apierr.New(409, "BACKUP_REMOTE_CONFIG", "请先配置独立的私有异地备份存储")
		}
		if _, e = s.Options.Remote(ctx); e != nil {
			return nil, e
		}
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		current, old, e := s.settings(ctx)
		if e != nil {
			return e
		}
		if current.Int("revision") != num(input, "baseRevision") {
			return apierr.New(409, "SETTINGS_CHANGED", "设置已变更，请重新读取后保存")
		}
		var next any
		if get(cfg, "enabled") == true {
			if get(old, "enabled") == true && num(old, "intervalHours") == num(cfg, "intervalHours") {
				next = current["next_backup_at"]
			} else {
				next = time.Now().UTC().Add(time.Duration(num(cfg, "intervalHours")) * time.Hour).Format("2006-01-02T15:04:05.000Z")
			}
		}
		data, e := json.Marshal(contracts.Plain(cfg))
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE ops_settings SET value=?,revision=revision+1,next_backup_at=? WHERE id=1", string(data), next); e != nil {
			return e
		}
		return s.audit(ctx, "operations.settings", "")
	})
	if e != nil {
		return nil, e
	}
	return s.State(ctx)
}
func (s *Service) newBackup(ctx context.Context, trigger string, identity extensions.Identity) (Object, error) {
	_, cfg, e := s.settings(ctx)
	if e != nil {
		return nil, e
	}
	id, e := database.NewID()
	if e != nil {
		return nil, e
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO ops_backups(id,trigger,state,created_at,remote_required) VALUES(?,?,'queued',?,?)", id, trigger, database.Now(), get(cfg, "remoteEnabled") == true); e != nil {
		return nil, e
	}
	if e = s.taskAuth().BindTask(ctx, "backup", id, identity, "backup.manage", ""); e != nil {
		return nil, e
	}
	return Object{{Name: "id", Value: id}}, nil
}
func (s *Service) EnqueueBackup(ctx context.Context, actor *security.Principal, operationID string) (Object, error) {
	if _, e := contracts.ParseObject("BackupOperationInputSchema", map[string]any{"operationId": operationID}); e != nil {
		return nil, e
	}
	if _, e := s.Security.Authorize(ctx, actor, "backup.manage", security.Resource{}); e != nil {
		return nil, e
	}
	return s.receipt(ctx, actor.AccountID, operationID, Object{{Name: "kind", Value: "backup"}}, func(ctx context.Context) (Object, error) {
		if _, e := s.Security.Authorize(ctx, actor, "backup.manage", security.Resource{}); e != nil {
			return nil, e
		}
		return s.newBackup(ctx, "manual", extensions.Identity{Actor: actor})
	})
}
func (s *Service) RetryBackup(ctx context.Context, id string, reconcile bool, actor *security.Principal) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		r, e := s.DB.One(ctx, "SELECT * FROM ops_backups WHERE id=?", id)
		if e != nil {
			return e
		}
		if r == nil {
			return apierr.New(404, "BACKUP_MISSING", "备份记录不存在")
		}
		if (reconcile && r.String("state") != "unknown") || (!reconcile && (r.String("state") != "failed" || r.Int("attempts") >= 3)) {
			return apierr.New(409, "BACKUP_STATE", "此备份当前不能执行该操作")
		}
		if actor != nil {
			if e = s.taskAuth().BindTask(ctx, "backup", id, extensions.Identity{Actor: actor}, "backup.manage", ""); e != nil {
				return e
			}
		} else {
			if _, e = s.taskAuth().ValidateTask(ctx, "backup", id, "backup-scheduler"); e != nil {
				return e
			}
		}
		action := "backup"
		if reconcile {
			action = "check"
		}
		_, e = s.DB.Exec(ctx, "UPDATE ops_backups SET state='queued',action=?,error=NULL WHERE id=?", action, id)
		return e
	})
}
func (s *Service) AcknowledgeAlert(ctx context.Context, id string) error {
	_, e := s.DB.Exec(ctx, "UPDATE ops_alerts SET state='acknowledged',acknowledged_at=? WHERE id=? AND state='open'", database.Now(), id)
	return e
}
func (s *Service) State(ctx context.Context) (map[string]any, error) {
	row, cfg, e := s.settings(ctx)
	if e != nil {
		return nil, e
	}
	configured := true
	var remoteError any
	if s.Options.Remote == nil {
		configured = false
		remoteError = "请先配置独立的私有异地备份存储"
	} else if _, e = s.Options.Remote(ctx); e != nil {
		configured = false
		remoteError = safeError(e, "异地存储配置不可用")
	}
	targets, e := s.targets(ctx)
	if e != nil {
		return nil, e
	}
	var disk any
	if row.String("disk") != "" {
		if e = json.Unmarshal([]byte(row.String("disk")), &disk); e != nil {
			return nil, e
		}
	}
	rows, e := s.DB.Query(ctx, "SELECT r.*,EXISTS(SELECT 1 FROM backups b WHERE b.id=r.backup_id) has_local FROM ops_backups r ORDER BY created_at DESC,rowid DESC LIMIT 100")
	if e != nil {
		return nil, e
	}
	backups := []any{}
	for _, r := range rows {
		backups = append(backups, map[string]any{"id": r["id"], "trigger": r["trigger"], "state": r["state"], "createdAt": r["created_at"], "startedAt": r["started_at"], "finishedAt": r["finished_at"], "backupId": r["backup_id"], "size": r["size"], "sha256": r["sha256"], "remoteRequired": r.Bool("remote_required"), "remoteVerified": r.Bool("remote_verified"), "localAvailable": r.String("backup_id") != "" && r.String("local_deleted_at") == "" && r.Bool("has_local"), "attempts": r["attempts"], "error": r["error"]})
	}
	rows, e = s.DB.Query(ctx, "SELECT * FROM ops_alerts ORDER BY CASE state WHEN 'open' THEN 0 WHEN 'acknowledged' THEN 1 ELSE 2 END,last_seen_at DESC LIMIT 100")
	if e != nil {
		return nil, e
	}
	alerts := []any{}
	for _, r := range rows {
		action, e := s.alertAction(ctx, r.String("source"))
		if e != nil {
			return nil, e
		}
		v := map[string]any{"id": r["id"], "kind": r["kind"], "severity": r["severity"], "state": r["state"], "title": r["title"], "message": r["message"], "firstSeenAt": r["first_seen_at"], "lastSeenAt": r["last_seen_at"], "acknowledgedAt": r["acknowledged_at"], "resolvedAt": r["resolved_at"], "occurrences": r["occurrences"]}
		for k, value := range action {
			v[k] = value
		}
		alerts = append(alerts, v)
	}
	return map[string]any{"settings": contracts.Plain(cfg), "revision": row["revision"], "nextBackupAt": row["next_backup_at"], "remoteConfigured": configured, "remoteError": remoteError, "availableTargets": targets, "disk": disk, "backups": backups, "alerts": alerts}, nil
}
func (s *Service) ResetAfterRestore(ctx context.Context) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.DB.Exec(ctx, "UPDATE ops_schedules SET state='cancelled',revision=revision+1,error='备份恢复后已取消，请重新安排' WHERE state='scheduled'; UPDATE ops_backups SET state='failed',error='备份恢复后已停止，请新建备份',attempts=3 WHERE state IN ('queued','running','uploading','checking','unknown'); DELETE FROM ops_lock;"); e != nil {
			return e
		}
		_, cfg, e := s.settings(ctx)
		if e != nil {
			return e
		}
		cfg = set(cfg, "enabled", false)
		instance, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE ops_settings SET value=?,revision=revision+1,next_backup_at=NULL,instance_id=? WHERE id=1", encode(contracts.Plain(cfg)), instance)
		return e
	})
}

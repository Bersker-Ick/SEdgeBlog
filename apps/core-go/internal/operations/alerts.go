package operations

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"golang.org/x/sys/unix"
	"os"
	"strings"
)

func (s *Service) alertAction(ctx context.Context, source string) (map[string]string, error) {
	if strings.HasPrefix(source, "ops_backups:") {
		return map[string]string{"actionPath": "#backup-history", "actionLabel": "查看备份记录"}, nil
	}
	if strings.HasPrefix(source, "ops_schedules:") {
		row, e := s.DB.One(ctx, "SELECT s.content_id,r.value FROM ops_schedules s JOIN revisions r ON r.content_id=s.content_id AND r.revision=s.content_revision WHERE s.id=?", strings.TrimPrefix(source, "ops_schedules:"))
		if e != nil {
			return nil, e
		}
		if row != nil {
			c, e := decode(row.String("value"))
			if e != nil {
				return nil, e
			}
			section := map[string]string{"post": "posts", "page": "pages", "link": "links", "moment": "moments", "album": "albums"}[str(c, "kind")]
			if section == "" {
				section = "posts"
			}
			return map[string]string{"actionPath": "/" + section + "/" + row.String("content_id"), "actionLabel": "处理发布计划"}, nil
		}
	}
	if strings.HasPrefix(source, "extension_jobs:") {
		return map[string]string{"actionPath": "/plugins", "actionLabel": "查看扩展任务"}, nil
	}
	if strings.HasPrefix(source, "jobs:") || strings.HasPrefix(source, "deployments:") {
		return map[string]string{"actionPath": "/releases", "actionLabel": "查看发布记录"}, nil
	}
	return map[string]string{"actionPath": "/backups", "actionLabel": "查看备份文件"}, nil
}
func (s *Service) alert(ctx context.Context, source string, active bool, kind, title, message string) error {
	stamp := database.Now()
	prior, e := s.DB.One(ctx, "SELECT * FROM ops_alerts WHERE source=?", source)
	if e != nil {
		return e
	}
	if !active {
		if prior != nil && prior.String("state") != "resolved" {
			_, e = s.DB.Exec(ctx, "UPDATE ops_alerts SET state='resolved',resolved_at=?,last_seen_at=? WHERE source=?", stamp, stamp, source)
		}
		return e
	}
	if prior == nil {
		alertID, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO ops_alerts VALUES(?,?,?,'warning','open',?,?,?,?,NULL,NULL,1)", alertID, source, kind, title, message, stamp, stamp)
	} else {
		_, e = s.DB.Exec(ctx, "UPDATE ops_alerts SET state=CASE WHEN state='resolved' THEN 'open' ELSE state END,acknowledged_at=CASE WHEN state='resolved' THEN NULL ELSE acknowledged_at END,resolved_at=NULL,occurrences=occurrences+CASE WHEN state='resolved' THEN 1 ELSE 0 END,last_seen_at=?,title=?,message=? WHERE source=?", stamp, title, message, source)
	}
	return e
}
func diskUsage(root string) (int64, int64, error) {
	var stat unix.Statfs_t
	e := unix.Statfs(root, &stat)
	if e != nil {
		return 0, 0, e
	}
	return int64(stat.Bavail) * int64(stat.Bsize), int64(stat.Blocks) * int64(stat.Bsize), nil
}
func (s *Service) CollectAlerts(ctx context.Context, owns func() bool) error {
	if owns == nil {
		owns = func() bool { return true }
	}
	disk := s.Options.Disk
	if disk == nil {
		disk = diskUsage
	}
	e := os.MkdirAll(s.Options.DataDir, 0700)
	var available, total int64
	if e == nil {
		available, total, e = disk(s.Options.DataDir)
	}
	if !owns() {
		return nil
	}
	diskErr := e
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if !owns() {
			return errOwnershipLost
		}
		if diskErr != nil {
			if e := s.alert(ctx, "disk-check", true, "disk", "无法检查磁盘空间", "请检查数据目录权限"); e != nil {
				return e
			}
		} else {
			_, cfg, e := s.settings(ctx)
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "UPDATE ops_settings SET disk=? WHERE id=1", encode(map[string]any{"availableBytes": available, "totalBytes": total, "measuredAt": database.Now()})); e != nil {
				return e
			}
			low := available < num(cfg, "diskMinimumBytes") || (total > 0 && float64(available)/float64(total)*100 < fraction(cfg, "diskMinimumPercent"))
			if e = s.alert(ctx, "disk", low, "disk", "磁盘空间不足", "请清理不再需要的文件或扩容，避免发布与备份失败"); e != nil {
				return e
			}
			if e = s.alert(ctx, "disk-check", false, "disk", "", ""); e != nil {
				return e
			}
		}
		for _, spec := range []struct{ table, kind, title string }{{"ops_backups", "backup", "备份需要处理"}, {"ops_schedules", "task", "定时发布失败"}, {"jobs", "task", "站点构建失败"}, {"deployments", "task", "站点部署需要处理"}, {"extension_jobs", "task", "扩展任务需要处理"}} {
			rows, e := s.DB.Query(ctx, "SELECT id,state FROM "+spec.table)
			if e != nil {
				return e
			}
			for _, row := range rows {
				if e = s.alert(ctx, spec.table+":"+row.String("id"), row.String("state") == "failed" || row.String("state") == "unknown", spec.kind, spec.title, "请打开对应记录查看原因并重试或核对结果"); e != nil {
					return e
				}
			}
		}
		return nil
	})
}

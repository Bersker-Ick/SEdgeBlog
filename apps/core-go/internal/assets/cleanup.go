package assets

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// CleanupUploads removes only expired or explicitly cancelled owned upload
// directories. Source/version objects referenced by the database are retained.
func (s *Service) CleanupUploads(ctx context.Context) error {
	if _, e := s.DB.Exec(ctx, "UPDATE asset_uploads SET state='receiving',lease_owner=NULL,lease_until=NULL WHERE state='validating' AND lease_until<?", s.options.Now().UnixMilli()); e != nil {
		return e
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM asset_uploads WHERE (state='cancelled' OR (expires_at<? AND state IN ('receiving','failed'))) AND NOT EXISTS(SELECT 1 FROM asset_upload_cleanup WHERE upload_id=asset_uploads.id) ORDER BY created_at LIMIT 20", s.now())
	if e != nil {
		return e
	}
	for _, r := range rows {
		if e = ctx.Err(); e != nil {
			return e
		}
		id := r.String("id")
		if !uuidPattern.MatchString(id) {
			return fail(409, "ASSET_PATH_INVALID", "上传路径无效")
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_uploads SET state='cancelled',error=COALESCE(error,'上传已过期，请重新选择文件') WHERE id=?", id); e != nil {
			return e
		}
		path, e := s.path("uploads/" + id + "/unused")
		if e != nil {
			return e
		}
		if e = os.RemoveAll(filepath.Dir(path)); e != nil {
			return e
		}
		source := r.String("source_id")
		if source != "" {
			exists, e := s.DB.One(ctx, "SELECT 1 FROM asset_sources WHERE id=?", source)
			if e != nil {
				return e
			}
			if exists == nil {
				path, e := s.path("sources/" + source + "/unused")
				if e != nil {
					return e
				}
				if e = os.RemoveAll(filepath.Dir(path)); e != nil {
					return e
				}
			}
		}
		if e = s.DB.Tx(ctx, func(ctx context.Context) error {
			if _, e := s.DB.Exec(ctx, "DELETE FROM asset_parts WHERE upload_id=?", id); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO asset_upload_cleanup VALUES(?,?)", id, s.now())
			return e
		}); e != nil {
			return e
		}
	}
	return nil
}
func (s *Service) Worker(ctx context.Context, onError func(error)) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	count := 0
	for {
		if !s.DB.Maintenance.Enter() {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				continue
			}
		}
		rescanned, re := s.RunRescan(ctx, "")
		if re != nil && onError != nil {
			onError(re)
		}
		worked, e := s.RunJob(ctx, "")
		worked = worked || rescanned
		if e != nil && onError != nil {
			onError(e)
		}
		count++
		if count%60 == 0 {
			if e := s.CleanupUploads(ctx); e != nil && onError != nil {
				onError(e)
			}
		}
		s.DB.Maintenance.Leave()
		if worked && e == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

package assets

import (
	"context"
	"errors"
)

type BackupFile struct {
	Path   string
	Source string
	SHA256 string
	Size   int64
}

func (s *Service) BackupFiles(ctx context.Context) ([]BackupFile, error) {
	out := []BackupFile{}
	for _, table := range []string{"asset_sources", "asset_files"} {
		rows, e := s.DB.Query(ctx, "SELECT path,sha256,size FROM "+table)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			source, e := s.path(r.String("path"))
			if e != nil {
				return nil, e
			}
			out = append(out, BackupFile{Path: r.String("path"), Source: source, SHA256: r.String("sha256"), Size: r.Int("size")})
		}
	}
	return out, nil
}
func (s *Service) VerifyBackupFiles(ctx context.Context, root string) error {
	files, e := s.BackupFiles(ctx)
	if e != nil {
		return e
	}
	for _, file := range files {
		path, e := FilePath(root, file.Path)
		if e != nil {
			return e
		}
		size, digest, e := DigestFile(path)
		if e != nil {
			return e
		}
		if size != file.Size || digest != file.SHA256 {
			return errors.New("asset backup is incomplete")
		}
	}
	return nil
}
func (s *Service) ResetAfterRestore(ctx context.Context) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		_, e := s.DB.Exec(ctx, `UPDATE asset_jobs SET state='cancelled',lease_owner=NULL,lease_until=NULL,error='备份恢复后已停止，请创建新版本' WHERE state!='ready'; UPDATE asset_versions SET state='cancelled',error='备份恢复后已停止，请创建新版本' WHERE state!='ready'; UPDATE asset_uploads SET state='cancelled',lease_owner=NULL,lease_until=NULL,error='备份恢复后已取消，请重新选择文件' WHERE state!='ready'; UPDATE asset_rescan_jobs SET state='cancelled',lease_owner=NULL,lease_until=NULL,execution_job_id=NULL,error='恢复后请重新创建补扫任务' WHERE state IN ('queued','scanning'); DELETE FROM asset_parts; DELETE FROM asset_part_leases; DELETE FROM asset_lock; UPDATE asset_files SET checkpoint=NULL;`)
		return e
	})
}

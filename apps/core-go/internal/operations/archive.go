package operations

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/analytics"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/notifications"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

type ArchiveManifest struct {
	SchemaVersion   int            `json:"schemaVersion"`
	ID              string         `json:"id"`
	CreatedAt       string         `json:"createdAt"`
	Files           []ManifestFile `json:"files"`
	MediaCount      int            `json:"mediaCount"`
	ReleaseCount    int            `json:"releaseCount"`
	ThemeCount      int            `json:"themeCount"`
	SecretsIncluded bool           `json:"secretsIncluded"`
}

var hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (s *Service) root() (string, error) {
	root := s.Options.DataDir
	if root == "" {
		root = ".local/data"
	}
	return filepath.Abs(root)
}
func writeJSON(path string, value any) error {
	raw, e := json.MarshalIndent(value, "", "  ")
	if e != nil {
		return e
	}
	return writeExclusive(path, strings.NewReader(string(raw)+"\n"))
}
func (s *Service) copyBackupFiles(ctx context.Context, stage, prefix string, files []BackupFile, owns func() bool) error {
	seen := map[string]BackupFile{}
	for _, file := range files {
		if !owns() {
			return errOwnershipLost
		}
		relative := file.Path
		if prefix == "themes" {
			relative = strings.TrimPrefix(relative, "themes/")
		}
		if !safeRelative(relative) {
			return errors.New("unsafe asset or theme backup path")
		}
		target := filepath.Join(stage, prefix, filepath.FromSlash(relative))
		if prior, ok := seen[target]; ok {
			if prior.SHA256 != file.SHA256 || prior.Size != file.Size {
				return errors.New("conflicting backup file metadata")
			}
			continue
		}
		seen[target] = file
		if e := copyChecked(file.Source, target, file.SHA256, file.Size); e != nil {
			return e
		}
	}
	return nil
}
func (s *Service) CreateFullBackup(ctx context.Context, owns func() bool) (result map[string]any, err error) {
	if owns == nil {
		owns = func() bool { return true }
	}
	if !owns() {
		return nil, errOwnershipLost
	}
	root, e := s.root()
	if e != nil {
		return nil, e
	}
	directory := filepath.Join(root, "backups")
	if e = os.MkdirAll(directory, 0700); e != nil {
		return nil, e
	}
	stage, e := os.MkdirTemp(directory, ".backup-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(stage)
	id, e := database.NewID()
	if e != nil {
		return nil, e
	}
	stamp := database.Now()
	destination := filepath.Join(directory, id+".tar.gz")
	committed := false
	defer func() {
		os.Remove(destination + ".partial")
		if !committed {
			os.Remove(destination)
			os.Remove(destination + ".json")
		}
	}()
	if e = snapshotDatabase(ctx, s.DB, filepath.Join(stage, "blog.sqlite"), owns); e != nil {
		return nil, e
	}
	snapshot, e := database.Open(filepath.Join(stage, "blog.sqlite"), database.Options{})
	if e != nil {
		return nil, e
	}
	defer func() {
		if snapshot != nil {
			snapshot.Close()
		}
	}()
	if e = (&analytics.Service{DB: snapshot}).PrepareBackup(ctx, s.DB.Path, true); e != nil {
		return nil, e
	}
	for _, name := range []string{"assets", "media", "releases", "themes", "code"} {
		if e = os.MkdirAll(filepath.Join(stage, name), 0700); e != nil {
			return nil, e
		}
	}
	assetCount, e := snapshot.One(ctx, "SELECT (SELECT count(*) FROM asset_sources)+(SELECT count(*) FROM asset_files) n")
	if e != nil {
		return nil, e
	}
	if assetCount.Int("n") > 0 {
		if s.Options.AssetFiles == nil || s.Options.VerifyAssets == nil {
			return nil, apierr.New(503, "BACKUP_ASSETS_UNAVAILABLE", "素材备份服务尚未配置")
		}
		files, e := s.Options.AssetFiles(ctx, snapshot)
		if e != nil {
			return nil, e
		}
		if e = s.copyBackupFiles(ctx, stage, "assets", files, owns); e != nil {
			return nil, e
		}
		if e = s.Options.VerifyAssets(ctx, snapshot, filepath.Join(stage, "assets")); e != nil {
			return nil, e
		}
	}
	media, e := snapshot.Query(ctx, "SELECT id,object_key,sha256,size FROM media")
	if e != nil {
		return nil, e
	}
	for _, item := range media {
		if !owns() {
			return nil, errOwnershipLost
		}
		if !idPattern.MatchString(item.String("id")) {
			return nil, errors.New("invalid media identity")
		}
		local, e := snapshot.One(ctx, "SELECT path FROM asset_files WHERE object_key=? AND sha256=?", item.String("object_key"), item.String("sha256"))
		if e != nil {
			return nil, e
		}
		target := filepath.Join(stage, "media", item.String("id"))
		if local != nil {
			if !safeRelative(local.String("path")) {
				return nil, errors.New("unsafe media source path")
			}
			e = copyChecked(filepath.Join(stage, "assets", filepath.FromSlash(local.String("path"))), target, item.String("sha256"), item.Int("size"))
		} else {
			if s.Options.GetMedia == nil {
				return nil, apierr.New(503, "BACKUP_MEDIA_UNAVAILABLE", "有图片尚未完成备份，请检查媒体服务后重试")
			}
			reader, e := s.Options.GetMedia(ctx, item.String("object_key"))
			if e != nil {
				return nil, apierr.New(502, "BACKUP_MEDIA_UNAVAILABLE", "有图片尚未完成备份，请检查媒体服务后重试")
			}
			e = writeExclusive(target, io.LimitReader(reader, item.Int("size")+1))
			reader.Close()
			if e != nil {
				return nil, e
			}
			got, e := fileDigest(target)
			if e != nil {
				return nil, e
			}
			if got.Size != item.Int("size") || got.SHA256 != item.String("sha256") {
				return nil, apierr.New(502, "BACKUP_MEDIA_MISMATCH", "图片与保存记录不一致，备份未完成")
			}
		}
		if e != nil {
			return nil, e
		}
	}
	themeRows, e := snapshot.Query(ctx, "SELECT package_digest FROM themes")
	if e != nil {
		return nil, e
	}
	if len(themeRows) > 0 {
		if s.Options.ThemeFiles == nil || s.Options.VerifyThemes == nil {
			return nil, apierr.New(503, "BACKUP_THEMES_UNAVAILABLE", "主题备份服务尚未配置")
		}
		files, e := s.Options.ThemeFiles(ctx, snapshot)
		if e != nil {
			return nil, e
		}
		if e = s.copyBackupFiles(ctx, stage, "themes", files, owns); e != nil {
			return nil, e
		}
		if e = s.Options.VerifyThemes(ctx, snapshot, filepath.Join(stage, "themes")); e != nil {
			return nil, e
		}
	}
	releases, e := snapshot.Query(ctx, "SELECT id,artifact_dir FROM releases WHERE state='built' AND artifact_dir IS NOT NULL ORDER BY generation DESC LIMIT 5")
	if e != nil {
		return nil, e
	}
	for _, release := range releases {
		if !owns() {
			return nil, errOwnershipLost
		}
		if !idPattern.MatchString(release.String("id")) {
			return nil, errors.New("invalid release identity")
		}
		if s.Options.VerifyArtifact == nil {
			return nil, apierr.New(503, "BACKUP_RELEASES_UNAVAILABLE", "发布文件校验服务尚未配置")
		}
		if e = s.Options.VerifyArtifact(ctx, release.String("artifact_dir"), release.String("id")); e != nil {
			return nil, e
		}
		if e = copyTree(release.String("artifact_dir"), filepath.Join(stage, "releases", release.String("id")), nil); e != nil {
			return nil, e
		}
		manifestPath := release.String("artifact_dir") + ".manifest.json"
		f, e := fileDigest(manifestPath)
		if e != nil {
			return nil, e
		}
		if e = copyChecked(manifestPath, filepath.Join(stage, "releases", release.String("id")+".manifest.json"), f.SHA256, f.Size); e != nil {
			return nil, e
		}
	}
	runtimeRecovery, e := s.copyCode(ctx, snapshot, filepath.Join(stage, "code"), len(themeRows) > 0, owns)
	if e != nil {
		return nil, e
	}
	settings, e := snapshot.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	var site any
	if e = json.Unmarshal([]byte(settings.String("value")), &site); e != nil {
		return nil, e
	}
	mediaMetadata, e := snapshot.Query(ctx, "SELECT id,object_key,url,original_url,mime,name FROM media")
	if e != nil {
		return nil, e
	}
	releaseIDs := []string{}
	for _, r := range releases {
		releaseIDs = append(releaseIDs, r.String("id"))
	}
	themeIDs := []string{}
	for _, r := range themeRows {
		themeIDs = append(themeIDs, r.String("package_digest"))
	}
	metadata := map[string]any{"schemaVersion": 1, "siteSettings": site, "media": mediaMetadata, "releases": releaseIDs, "themes": themeIDs, "runtimeRecovery": runtimeRecovery, "externalMediaPolicy": "旧文章外部媒体保持原地址；本包仅包含本系统上传且登记的原件。外部资源迁移清单另行保存。", "requiredSecrets": []string{"OSS_ACCESS_KEY_ID", "OSS_ACCESS_KEY_SECRET", "CLOUDFLARE_API_TOKEN", "EDGEONE_API_TOKEN"}}
	if _, e = snapshot.Exec(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); e != nil {
		return nil, e
	}
	if e = snapshot.Close(); e != nil {
		return nil, e
	}
	snapshot = nil
	if e = writeJSON(filepath.Join(stage, "metadata.json"), metadata); e != nil {
		return nil, e
	}
	files, e := filesAt(stage)
	if e != nil {
		return nil, e
	}
	manifest := ArchiveManifest{SchemaVersion: 1, ID: id, CreatedAt: stamp, Files: files, MediaCount: len(media), ReleaseCount: len(releases), ThemeCount: len(themeRows)}
	if e = writeJSON(filepath.Join(stage, "manifest.json"), manifest); e != nil {
		return nil, e
	}
	if e = packArchive(ctx, stage, destination+".partial", owns); e != nil {
		return nil, e
	}
	if e = os.Rename(destination+".partial", destination); e != nil {
		return nil, e
	}
	f, e := fileDigest(destination)
	if e != nil {
		return nil, e
	}
	if e = writeJSON(destination+".json", map[string]any{"id": id, "createdAt": stamp, "size": f.Size, "sha256": f.SHA256, "format": "tar.gz"}); e != nil {
		return nil, e
	}
	if !owns() {
		return nil, errOwnershipLost
	}
	if e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if !owns() {
			return errOwnershipLost
		}
		if _, e := s.DB.Exec(ctx, "INSERT INTO backups VALUES(?,?,?,?)", id, destination, stamp, f.Size); e != nil {
			return e
		}
		return s.audit(ctx, "backup.full", id)
	}); e != nil {
		return nil, e
	}
	committed = true
	return map[string]any{"id": id, "createdAt": stamp, "size": f.Size, "format": "tar.gz", "mediaCount": len(media), "releaseCount": len(releases), "themeCount": len(themeRows), "runtimeRecovery": runtimeRecovery}, nil
}
func (s *Service) copyCode(ctx context.Context, snapshot *database.Store, destination string, hasThemes bool, owns func() bool) (map[string]any, error) {
	root := s.Options.CodeRoot
	if root == "" {
		var e error
		root, e = os.Getwd()
		if e != nil {
			return nil, e
		}
	}
	names := []string{"package.json", "package-lock.json"}
	if hasThemes {
		names = append(names, "tsconfig.json", "apps/admin/package.json", "apps/server", "apps/site", "apps/core-go", "packages/contracts", "packages/render", "packages/theme-sdk", "packages/theme-tools", "packages/publisher", "themes", "tools/theme-runner-entry.ts", "tools/theme-runner.ts", "tools/executor-entry.ts", "tools/executor-io.ts", "tools/executor-warm.ts", "Dockerfile.theme-builder", "Dockerfile.executor")
	}
	exclude := map[string]bool{"node_modules": true, "dist": true, ".astro": true, ".local": true, ".sedge": true, ".sedge-toolchain": true, "bin": true, ".DS_Store": true}
	for _, name := range names {
		if !owns() {
			return nil, errOwnershipLost
		}
		if e := copyTree(filepath.Join(root, filepath.FromSlash(name)), filepath.Join(destination, filepath.FromSlash(name)), exclude); e != nil {
			return nil, e
		}
	}
	refs := map[string]bool{}
	rows, e := snapshot.Query(ctx, "SELECT bundle value FROM releases UNION ALL SELECT published_snapshot value FROM theme_state WHERE published_snapshot IS NOT NULL")
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		v, e := decode(r.String("value"))
		if e != nil {
			return nil, e
		}
		theme := get(v, "theme")
		if theme == nil {
			theme = v
		}
		digest := str(theme, "runtimeDigest")
		if digest != "" {
			if !hashPattern.MatchString(digest) {
				return nil, errors.New("invalid runtime reference")
			}
			refs[digest] = true
		}
	}
	required := []string{}
	for digest := range refs {
		required = append(required, digest)
	}
	sort.Strings(required)
	preserved := []string{}
	if s.Options.RuntimeStore != "" {
		for _, digest := range required {
			path := filepath.Join(s.Options.RuntimeStore, digest, "descriptor.json")
			raw, e := os.ReadFile(path)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil {
				return nil, e
			}
			v, e := decode(string(raw))
			if e != nil || str(v, "runtimeDigest") != digest {
				return nil, errors.New("runtime descriptor mismatch")
			}
			if e = writeExclusive(filepath.Join(destination, "runtimes", digest+".json"), strings.NewReader(string(raw))); e != nil {
				return nil, e
			}
			preserved = append(preserved, digest)
		}
	}
	recovery := map[string]any{"required": required, "preservedDescriptors": preserved, "imagesIncluded": false}
	if hasThemes {
		if e = writeJSON(filepath.Join(destination, "runtime.json"), map[string]any{"requiredRuntimeDigests": required, "imageStore": "separately-preserved"}); e != nil {
			return nil, e
		}
	}
	return recovery, nil
}
func packArchive(ctx context.Context, root, destination string, owns func() bool) error {
	file, e := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	zip := gzip.NewWriter(file)
	writer := tar.NewWriter(zip)
	walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !owns() {
			return errOwnershipLost
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if path == root {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("backup source symlink")
		}
		info, e := entry.Info()
		if e != nil {
			return e
		}
		header, e := tar.FileInfoHeader(info, "")
		if e != nil {
			return e
		}
		relative, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		header.Name = filepath.ToSlash(relative)
		header.Uid, header.Gid = 0, 0
		header.Uname, header.Gname = "", ""
		if e = writer.WriteHeader(header); e != nil {
			return e
		}
		if entry.IsDir() {
			return nil
		}
		input, e := os.Open(path)
		if e != nil {
			return e
		}
		_, e = io.Copy(writer, input)
		closeErr := input.Close()
		return errors.Join(e, closeErr)
	})
	return errors.Join(walkErr, writer.Close(), zip.Close(), file.Sync(), file.Close())
}
func extractArchive(ctx context.Context, source, stage string) error {
	file, e := os.Open(source)
	if e != nil {
		return e
	}
	defer file.Close()
	zip, e := gzip.NewReader(file)
	if e != nil {
		return e
	}
	defer zip.Close()
	reader := tar.NewReader(zip)
	seen := map[string]bool{}
	var total int64
	for {
		header, e := reader.Next()
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		name := strings.TrimSuffix(header.Name, "/")
		if !safeRelative(name) || (header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeDir) || seen[name] {
			return errors.New("unsafe or duplicate backup archive path")
		}
		seen[name] = true
		if len(seen) > 100000 || header.Size < 0 || header.Size > 1024*1024*1024 {
			return errors.New("backup exceeds restore limits")
		}
		total += header.Size
		if total > 10*1024*1024*1024 {
			return errors.New("backup exceeds restore limits")
		}
		path := filepath.Join(stage, filepath.FromSlash(name))
		if header.Typeflag == tar.TypeDir {
			if e = os.MkdirAll(path, 0700); e != nil {
				return e
			}
			continue
		}
		if e = writeExclusive(path, io.LimitReader(reader, header.Size)); e != nil {
			return e
		}
		info, e := os.Stat(path)
		if e != nil || info.Size() != header.Size {
			return errors.New("truncated backup entry")
		}
	}
}
func verifyManifest(root string) (ArchiveManifest, error) {
	var manifest ArchiveManifest
	raw, e := os.ReadFile(filepath.Join(root, "manifest.json"))
	if e != nil {
		return manifest, e
	}
	if len(raw) > 16*1024*1024 {
		return manifest, errors.New("backup manifest too large")
	}
	if e = json.Unmarshal(raw, &manifest); e != nil {
		return manifest, e
	}
	if manifest.SchemaVersion != 1 || manifest.Files == nil {
		return manifest, errors.New("unsupported backup schema")
	}
	actual, e := filesAt(root)
	if e != nil {
		return manifest, e
	}
	expected := map[string]ManifestFile{}
	for _, file := range manifest.Files {
		if !safeRelative(file.Path) || file.Path == "manifest.json" || !hashPattern.MatchString(file.SHA256) || file.Size < 0 {
			return manifest, errors.New("invalid backup manifest")
		}
		if _, ok := expected[file.Path]; ok {
			return manifest, errors.New("duplicate manifest path")
		}
		expected[file.Path] = file
	}
	count := 0
	for _, file := range actual {
		if file.Path == "manifest.json" {
			continue
		}
		count++
		if want, ok := expected[file.Path]; !ok || want.SHA256 != file.SHA256 || want.Size != file.Size {
			return manifest, errors.New("backup contents do not match manifest")
		}
	}
	if count != len(expected) {
		return manifest, errors.New("backup contents do not match manifest")
	}
	return manifest, nil
}
func (s *Service) RestoreFullBackup(ctx context.Context, source, destination string) (map[string]any, error) {
	source, e := filepath.Abs(source)
	if e != nil {
		return nil, e
	}
	destination, e = filepath.Abs(destination)
	if e != nil {
		return nil, e
	}
	if _, e = os.Lstat(destination); e == nil {
		return nil, errors.New("restore destination already exists; choose a new isolated directory")
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if e = os.MkdirAll(filepath.Dir(destination), 0700); e != nil {
		return nil, e
	}
	stage, e := os.MkdirTemp(filepath.Dir(destination), ".restore-")
	if e != nil {
		return nil, e
	}
	restored := false
	defer func() {
		if !restored {
			os.RemoveAll(stage)
		}
	}()
	if e = extractArchive(ctx, source, stage); e != nil {
		return nil, e
	}
	manifest, e := verifyManifest(stage)
	if e != nil {
		return nil, e
	}
	snapshot, e := database.Open(filepath.Join(stage, "blog.sqlite"), database.Options{})
	if e != nil {
		return nil, e
	}
	closed := false
	defer func() {
		if !closed {
			snapshot.Close()
		}
	}()
	if e = s.restoreState(ctx, snapshot, stage, destination, manifest); e != nil {
		return nil, e
	}
	if _, e = snapshot.Exec(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); e != nil {
		return nil, e
	}
	if e = snapshot.Close(); e != nil {
		return nil, e
	}
	closed = true
	if _, e = os.Lstat(destination); !os.IsNotExist(e) {
		return nil, errors.New("restore destination was created during verification")
	}
	if e = os.Rename(stage, destination); e != nil {
		return nil, e
	}
	restored = true
	return map[string]any{"restored": true, "directory": destination, "mediaCount": manifest.MediaCount, "releaseCount": manifest.ReleaseCount, "themeCount": manifest.ThemeCount}, nil
}
func (s *Service) restoreState(ctx context.Context, db *database.Store, stage, destination string, manifest ArchiveManifest) error {
	integrity, e := db.One(ctx, "PRAGMA integrity_check")
	if e != nil {
		return e
	}
	valid := false
	for _, v := range integrity {
		if v == "ok" {
			valid = true
		}
	}
	foreign, e := db.Query(ctx, "PRAGMA foreign_key_check")
	if e != nil {
		return e
	}
	if !valid || len(foreign) > 0 {
		return errors.New("restored database failed integrity checks")
	}
	assets, e := db.One(ctx, "SELECT (SELECT count(*) FROM asset_sources)+(SELECT count(*) FROM asset_files) n")
	if e != nil {
		return e
	}
	if assets.Int("n") > 0 {
		if s.Options.VerifyAssets == nil || s.Options.ResetAssets == nil {
			return apierr.New(503, "BACKUP_ASSETS_UNAVAILABLE", "素材恢复服务尚未配置")
		}
		if e = s.Options.VerifyAssets(ctx, db, filepath.Join(stage, "assets")); e != nil {
			return e
		}
	}
	themes, e := db.One(ctx, "SELECT count(*) n FROM themes")
	if e != nil {
		return e
	}
	if themes.Int("n") > 0 {
		if s.Options.VerifyThemes == nil {
			return apierr.New(503, "BACKUP_THEMES_UNAVAILABLE", "主题恢复服务尚未配置")
		}
		if e = s.Options.VerifyThemes(ctx, db, filepath.Join(stage, "themes")); e != nil {
			return e
		}
	}
	securityService, e := security.Register(http.NewServeMux(), db, security.Options{})
	if e != nil {
		return e
	}
	return db.Tx(ctx, func(ctx context.Context) error {
		if s.Options.ResetAssets != nil {
			if e := s.Options.ResetAssets(ctx, db); e != nil {
				return e
			}
		}
		if e := (&storage.Service{DB: db}).ResetAfterRestore(ctx); e != nil {
			return e
		}
		if e := (&analytics.Service{DB: db}).ResetAfterRestore(ctx); e != nil {
			return e
		}
		if e := securityService.ResetAfterRestore(ctx); e != nil {
			return e
		}
		if e := (&publishing.Service{DB: db}).ResetReviewsAfterRestore(ctx); e != nil {
			return e
		}
		if e := (&extensions.Service{DB: db}).ResetAfterRestore(ctx); e != nil {
			return e
		}
		if e := (&notifications.Service{DB: db}).ResetAfterRestore(ctx); e != nil {
			return e
		}
		if e := (&Service{DB: db}).ResetAfterRestore(ctx); e != nil {
			return e
		}
		epoch, e := database.NewID()
		if e != nil {
			return e
		}
		now := database.Now()
		if _, e = db.Exec(ctx, "DELETE FROM theme_preview_sessions; DELETE FROM theme_preview_tickets; UPDATE theme_previews SET state='expired',artifact_dir=NULL,error='恢复后请重新生成预览'; DELETE FROM worker_lock; UPDATE jobs SET state='queued',lease_owner=NULL,lease_until=NULL WHERE state='running'; UPDATE deployments SET state='unknown',error='恢复后需要核对远端结果' WHERE state IN ('uploading','verifying'); UPDATE search_submissions SET state='queued',updated_at=? WHERE state='sending'; DELETE FROM backups; DELETE FROM scan_policy_operations; UPDATE asset_rescan_jobs SET state='cancelled',lease_owner=NULL,lease_until=NULL,execution_job_id=NULL,error='恢复后请重新创建补扫任务' WHERE state IN ('queued','scanning'); DELETE FROM asset_executor_jobs; DELETE FROM go_artifact_builds; DELETE FROM go_upload_tasks; DELETE FROM go_render_cache; DELETE FROM go_executor_disposals; UPDATE go_executor_tasks SET state='released',acknowledged=1,error_code='RESTORE_EPOCH_CHANGED',updated_at=?; UPDATE go_execution_state SET epoch=? WHERE id=1;", now, now, epoch); e != nil {
			return e
		}
		rows, e := db.Query(ctx, "SELECT id FROM releases WHERE artifact_dir IS NOT NULL")
		if e != nil {
			return e
		}
		for _, r := range rows {
			releaseID := r.String("id")
			present := false
			for _, file := range manifest.Files {
				if strings.HasPrefix(file.Path, "releases/"+releaseID+"/") {
					present = true
					break
				}
			}
			var path any
			if present {
				path = filepath.Join(destination, "releases", releaseID)
			}
			if _, e = db.Exec(ctx, "UPDATE releases SET artifact_dir=? WHERE id=?", path, releaseID); e != nil {
				return e
			}
			if !present {
				// Mirror Node archive.ts: if a release lost its artifact_dir on restore
				// and still has queued deployments, reset release/job to queued so the
				// worker rebuilds the artifact instead of failing on a missing directory.
				queued, qErr := db.One(ctx, "SELECT 1 FROM deployments WHERE release_id=? AND state='queued' LIMIT 1", releaseID)
				if qErr != nil {
					return qErr
				}
				if queued != nil {
					if _, e = db.Exec(ctx, "UPDATE releases SET state='queued' WHERE id=? AND state='built'", releaseID); e != nil {
						return e
					}
					if _, e = db.Exec(ctx, "UPDATE jobs SET state='queued',lease_owner=NULL,lease_until=NULL WHERE release_id=? AND kind='build' AND state='succeeded'", releaseID); e != nil {
						return e
					}
				}
			}
		}
		if s.Options.RestoreExtra != nil {
			if e = s.Options.RestoreExtra(ctx, db); e != nil {
				return e
			}
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = db.Exec(ctx, "INSERT INTO audit VALUES(?,'backup.restore',?,?)", auditID, manifest.ID, database.Now())
		return e
	})
}

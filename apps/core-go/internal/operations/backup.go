package operations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/analytics"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func (s *Service) CreateBackup(ctx context.Context) (map[string]any, error) {
	root, e := s.root()
	if e != nil {
		return nil, e
	}
	id, e := database.NewID()
	if e != nil {
		return nil, e
	}
	stamp := database.Now()
	path := filepath.Join(root, "backups", id+".sqlite")
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return nil, e
	}
	if e = snapshotDatabase(ctx, s.DB, path, func() bool { return true }); e != nil {
		return nil, e
	}
	complete := false
	defer func() {
		if !complete {
			os.Remove(path)
			os.Remove(path + ".json")
		}
	}()
	snapshot, e := database.Open(path, database.Options{})
	if e != nil {
		return nil, e
	}
	e = (&analytics.Service{DB: snapshot}).PrepareBackup(ctx, s.DB.Path, true)
	closeErr := snapshot.Close()
	if e != nil {
		return nil, e
	}
	if closeErr != nil {
		return nil, closeErr
	}
	digest, e := fileDigest(path)
	if e != nil {
		return nil, e
	}
	if e = writeJSON(path+".json", map[string]any{"schemaVersion": 1, "id": id, "createdAt": stamp, "sha256": digest.SHA256, "size": digest.Size}); e != nil {
		return nil, e
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.DB.Exec(ctx, "INSERT INTO backups VALUES(?,?,?,?)", id, path, stamp, digest.Size); e != nil {
			return e
		}
		return s.audit(ctx, "backup.create", id)
	})
	if e != nil {
		return nil, e
	}
	complete = true
	return map[string]any{"id": id, "createdAt": stamp, "size": digest.Size}, nil
}

// RestoreDatabase restores a database-only backup under a new directory. Any
// asset source must match the snapshot; theme packages must be restored from a
// full archive or reinstalled before theme-dependent work can resume.
func (s *Service) RestoreDatabase(ctx context.Context, source, destination, assetsSource string) (map[string]any, error) {
	metadataBytes, e := os.ReadFile(source + ".json")
	if e != nil {
		return nil, e
	}
	var meta struct {
		ID, SHA256 string
		Size       int64
	}
	if json.Unmarshal(metadataBytes, &meta) != nil || !hashPattern.MatchString(meta.SHA256) {
		return nil, errors.New("invalid backup metadata")
	}
	digest, e := fileDigest(source)
	if e != nil {
		return nil, e
	}
	if digest.SHA256 != meta.SHA256 || digest.Size != meta.Size {
		return nil, errors.New("backup checksum mismatch")
	}
	destination, e = filepath.Abs(destination)
	if e != nil {
		return nil, e
	}
	root := filepath.Dir(destination)
	if _, e = os.Lstat(root); !os.IsNotExist(e) {
		return nil, errors.New("database restore requires a new isolated destination directory")
	}
	if e = os.MkdirAll(filepath.Dir(root), 0700); e != nil {
		return nil, e
	}
	stage, e := os.MkdirTemp(filepath.Dir(root), ".restore-database-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(stage)
	path := filepath.Join(stage, filepath.Base(destination))
	if e = copyChecked(source, path, meta.SHA256, meta.Size); e != nil {
		return nil, e
	}
	db, e := database.Open(path, database.Options{})
	if e != nil {
		return nil, e
	}
	defer db.Close()
	assets, e := db.One(ctx, "SELECT (SELECT count(*) FROM asset_sources)+(SELECT count(*) FROM asset_files) n")
	if e != nil {
		return nil, e
	}
	if assets.Int("n") > 0 {
		if assetsSource == "" || s.Options.VerifyAssets == nil {
			return nil, errors.New("database backup contains assets; use a full archive or provide matching assets source")
		}
		if e = s.Options.VerifyAssets(ctx, db, assetsSource); e != nil {
			return nil, e
		}
		if e = copyTree(assetsSource, filepath.Join(stage, "assets"), map[string]bool{}); e != nil {
			return nil, e
		}
	}
	local := *s
	local.Options.VerifyThemes = func(context.Context, *database.Store, string) error { return nil }
	if e = local.restoreState(ctx, db, stage, root, ArchiveManifest{ID: meta.ID}); e != nil {
		return nil, e
	}
	counts, e := db.One(ctx, "SELECT (SELECT count(*) FROM contents) contents,(SELECT count(*) FROM comments) comments")
	if e != nil {
		return nil, e
	}
	if _, e = db.Exec(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); e != nil {
		return nil, e
	}
	if e = db.Close(); e != nil {
		return nil, e
	}
	if _, e = os.Lstat(root); !os.IsNotExist(e) {
		return nil, errors.New("restore destination was created during verification")
	}
	if e = os.Rename(stage, root); e != nil {
		return nil, e
	}
	return map[string]any{"restored": true, "contents": counts.Int("contents"), "comments": counts.Int("comments")}, nil
}

func (s *Service) ExportData(ctx context.Context) (result map[string]any, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		result = map[string]any{"schemaVersion": 1, "exportedAt": database.Now()}
		settings, e := s.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
		if e != nil {
			return e
		}
		var cfg any
		if e = json.Unmarshal([]byte(settings.String("value")), &cfg); e != nil {
			return e
		}
		result["settings"] = cfg
		for _, q := range []struct{ key, sql string }{{"contents", "SELECT * FROM contents"}, {"revisions", "SELECT * FROM revisions"}, {"comments", "SELECT id,subject_id,parent_id,name,email,website,body,status,is_admin,created_at FROM comments"}, {"media", "SELECT * FROM media"}, {"redirects", "SELECT * FROM redirects"}, {"withdrawals", "SELECT * FROM withdrawals"}, {"plugins", "SELECT * FROM plugins"}, {"pluginRevisions", "SELECT * FROM plugin_revisions"}, {"feedSources", "SELECT * FROM feed_sources"}, {"feedEntries", "SELECT * FROM feed_entries"}, {"subscribers", "SELECT id,email,state,created_at,confirmed_at FROM subscribers"}, {"extensionJobs", "SELECT id,plugin_id,kind,state,attempts,created_at,error,content_id,result FROM extension_jobs"}, {"themes", "SELECT package_digest,theme_id,version,manifest,settings_schema,installed_at,builtin,enabled FROM themes"}, {"themeConfigs", "SELECT * FROM theme_configs"}} {
			rows, e := s.DB.Query(ctx, q.sql)
			if e != nil {
				return e
			}
			if rows == nil {
				rows = []database.Row{}
			}
			result[q.key] = rows
		}
		sources, e := s.DB.Query(ctx, "SELECT * FROM import_sources")
		if e != nil {
			return e
		}
		if sources == nil {
			sources = []database.Row{}
		}
		for _, r := range sources {
			b, ok := r["payload"].([]byte)
			if !ok {
				b = []byte(r.String("payload"))
			}
			r["payload"] = base64.StdEncoding.EncodeToString(b)
			r["encoding"] = "base64"
		}
		result["originalSources"] = sources
		theme, e := s.DB.One(ctx, "SELECT * FROM theme_state")
		if e != nil {
			return e
		}
		if theme == nil {
			result["themeState"] = nil
		} else {
			result["themeState"] = theme
		}
		return nil
	})
	return
}

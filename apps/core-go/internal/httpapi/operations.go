package httpapi

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/operations"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/themes"
	"io"
	"path/filepath"
)

func (a *App) registerOperations(dataDir, themeRoot string, assetOptions assets.Options) {
	o := a.options.Operations
	if o.DataDir == "" {
		o.DataDir = dataDir
	}
	if o.Targets == nil {
		o.Targets = func(context.Context) ([]string, error) { return append([]string{}, a.options.Targets...), nil }
	}
	if o.AssetFiles == nil {
		o.AssetFiles = func(ctx context.Context, db *database.Store) ([]operations.BackupFile, error) {
			s := assets.New(db, a.Security, a.Storage, assetOptions)
			files, e := s.BackupFiles(ctx)
			if e != nil {
				return nil, e
			}
			out := []operations.BackupFile{}
			for _, f := range files {
				out = append(out, operations.BackupFile{Path: f.Path, Source: f.Source, SHA256: f.SHA256, Size: f.Size})
			}
			return out, nil
		}
	}
	if o.VerifyAssets == nil {
		o.VerifyAssets = func(ctx context.Context, db *database.Store, root string) error {
			return assets.New(db, a.Security, a.Storage, assetOptions).VerifyBackupFiles(ctx, root)
		}
	}
	if o.ResetAssets == nil {
		o.ResetAssets = func(ctx context.Context, db *database.Store) error {
			return assets.New(db, a.Security, a.Storage, assetOptions).ResetAfterRestore(ctx)
		}
	}
	if o.ThemeFiles == nil {
		o.ThemeFiles = func(ctx context.Context, db *database.Store) ([]operations.BackupFile, error) {
			files, e := themes.SnapshotFiles(ctx, db, themeRoot)
			if e != nil {
				return nil, e
			}
			out := []operations.BackupFile{}
			for _, f := range files {
				out = append(out, operations.BackupFile{Path: f.Path, Source: f.Source, SHA256: f.SHA256, Size: f.Size})
			}
			return out, nil
		}
	}
	if o.VerifyThemes == nil {
		o.VerifyThemes = func(ctx context.Context, db *database.Store, root string) error {
			return themes.VerifySnapshot(ctx, db, filepath.Dir(root))
		}
	}
	if o.VerifyArtifact == nil {
		o.VerifyArtifact = func(ctx context.Context, directory, releaseID string) error {
			_, e := build.VerifyArtifact(directory, releaseID)
			return e
		}
	}
	if o.GetMedia == nil {
		o.GetMedia = func(ctx context.Context, key string) (io.ReadCloser, error) {
			row, e := a.DB.One(ctx, "SELECT p.driver,r.revision,r.identity FROM storage_policies p JOIN storage_policy_revisions r ON r.policy_id=p.id WHERE p.id='legacy-oss' ORDER BY r.revision DESC LIMIT 1")
			if e != nil {
				return nil, e
			}
			adapter, e := a.Storage.Adapter(ctx, storage.Binding{PolicyID: "legacy-oss", Driver: row.String("driver"), PolicyRevision: row.Int("revision"), Identity: row.String("identity")}, true)
			if e != nil {
				return nil, e
			}
			return adapter.Driver.Get(ctx, key)
		}
	}
	a.Operations = &operations.Service{DB: a.DB, Security: a.Security, Content: a.Content, Publishing: a.Publishing, Analytics: a.Analytics, Extensions: a.Extensions, Notifications: a.Notifications, Options: o}
	a.Operations.RegisterRoutes(a.moduleRoute)
	a.Operations.RegisterDownloads(a.mux)
}

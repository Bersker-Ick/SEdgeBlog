package themes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type SnapshotFile struct {
	Path, Source, SHA256 string
	Size                 int64
}

// SnapshotFiles enumerates only the supplied consistent SQLite snapshot. It
// includes disabled/old packages because saved releases and drafts may use them.
func SnapshotFiles(ctx context.Context, snapshot *database.Store, themeRoot string) ([]SnapshotFile, error) {
	s := &Service{DB: snapshot, Root: themeRoot}
	if e := verifyReferences(ctx, s); e != nil {
		return nil, e
	}
	rows, e := snapshot.Query(ctx, "SELECT package_digest FROM themes ORDER BY package_digest")
	if e != nil {
		return nil, e
	}
	out := []SnapshotFile{}
	for _, row := range rows {
		digest := row.String("package_digest")
		pkg, e := s.ReadPackage(ctx, digest)
		if e != nil {
			return nil, e
		}
		files, e := packageInventory(pkg.Directory, false)
		if e != nil {
			return nil, e
		}
		for _, file := range files {
			out = append(out, SnapshotFile{Path: "themes/" + digest + "/" + file.Path, Source: filepath.Join(pkg.Directory, file.Path), SHA256: file.SHA256, Size: file.Bytes})
		}
		for _, name := range []string{digest + "/theme-files.json", digest + ".sedge-theme.zip"} {
			path := filepath.Join(themeRoot, filepath.FromSlash(name))
			f, e := os.Open(path)
			if os.IsNotExist(e) && filepath.Base(name) == "theme-files.json" {
				continue
			}
			if e != nil {
				return nil, e
			}
			h := sha256.New()
			n, e := io.Copy(h, f)
			f.Close()
			if e != nil {
				return nil, e
			}
			out = append(out, SnapshotFile{Path: "themes/" + name, Source: path, SHA256: hex.EncodeToString(h.Sum(nil)), Size: n})
		}
	}
	return out, nil
}

// VerifySnapshot uses the restored backup tree and its own snapshot database.
// Runtime digests are validated as frozen identities, never rewritten or
// replaced with the currently installed builder's runtime.
func VerifySnapshot(ctx context.Context, snapshot *database.Store, backupRoot string) error {
	return verifyReferences(ctx, &Service{DB: snapshot, Root: filepath.Join(backupRoot, "themes")})
}
func verifyReferences(ctx context.Context, s *Service) error {
	rows, e := s.DB.Query(ctx, "SELECT * FROM themes ORDER BY package_digest")
	if e != nil {
		return e
	}
	packages := map[string]*Package{}
	for _, row := range rows {
		pkg, e := s.ReadPackage(ctx, row.String("package_digest"))
		if e != nil {
			return e
		}
		manifest, e := decode([]byte(row.String("manifest")))
		if e != nil {
			return e
		}
		schema, e := decode([]byte(row.String("settings_schema")))
		if e != nil {
			return e
		}
		if !same(manifest, pkg.Manifest) || !same(schema, pkg.Settings) || row.String("theme_id") != text(pkg.Manifest, "id") || row.String("version") != text(pkg.Manifest, "version") {
			return apierr.New(409, "THEME_SNAPSHOT_MISMATCH", "备份主题登记与冻结包不一致")
		}
		packages[pkg.Digest] = pkg
	}
	configs, e := s.DB.Query(ctx, "SELECT package_digest,options FROM theme_configs")
	if e != nil {
		return e
	}
	for _, r := range configs {
		pkg := packages[r.String("package_digest")]
		if pkg == nil {
			return apierr.New(409, "THEME_PACKAGE_MISSING", "备份配置引用了缺失主题包")
		}
		options, e := decode([]byte(r.String("options")))
		if e != nil {
			return e
		}
		if _, e = ValidateOptions(pkg.Settings, options); e != nil {
			return e
		}
	}
	rows, e = s.DB.Query(ctx, "SELECT published_snapshot snapshot FROM theme_state WHERE published_snapshot IS NOT NULL UNION ALL SELECT json_extract(bundle,'$.theme') snapshot FROM releases WHERE json_type(bundle,'$.theme')='object' UNION ALL SELECT json_extract(bundle,'$.theme') snapshot FROM theme_previews WHERE json_type(bundle,'$.theme')='object'")
	if e != nil {
		return e
	}
	for _, row := range rows {
		value, e := decode([]byte(row.String("snapshot")))
		if e != nil {
			return e
		}
		frozen, e := contracts.ParseObject("ThemeSnapshotSchema", value)
		if e != nil {
			return e
		}
		pkg := packages[text(frozen, "packageDigest")]
		if pkg == nil || text(frozen, "id") != text(pkg.Manifest, "id") || text(frozen, "version") != text(pkg.Manifest, "version") || integer(valueOf(frozen, "settingsSchemaVersion")) != integer(valueOf(pkg.Manifest, "settingsSchemaVersion")) {
			return apierr.New(409, "THEME_SNAPSHOT_MISMATCH", "历史发布引用的主题包缺失或身份不一致")
		}
		if _, e = ValidateOptions(pkg.Settings, valueOf(frozen, "options")); e != nil {
			return e
		}
	}
	return nil
}
func valueOf(o Object, key string) any { return value(o, key) }

func (s *Service) VerifyUpdateSnapshot(ctx context.Context) error { return verifyReferences(ctx, s) }

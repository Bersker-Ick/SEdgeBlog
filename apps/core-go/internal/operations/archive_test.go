package operations

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func fixture(t *testing.T) (*Service, *security.Principal) {
	t.Helper()
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if _, e = db.Exec(context.Background(), "INSERT INTO admins VALUES('owner','synthetic-disabled-password')"); e != nil {
		t.Fatal(e)
	}
	sec, e := security.Register(http.NewServeMux(), db, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	p, e := sec.ResolveActor(context.Background(), "owner")
	if e != nil {
		t.Fatal(e)
	}
	codeRoot := t.TempDir()
	for _, name := range []string{"package.json", "package-lock.json"} {
		if e := os.WriteFile(filepath.Join(codeRoot, name), []byte("{}"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return &Service{DB: db, Security: sec, Content: &content.Service{DB: db}, Options: Options{DataDir: root, CodeRoot: codeRoot, Targets: func(context.Context) ([]string, error) { return []string{"test"}, nil }}}, p
}
func TestFullBackupAndIsolatedRestore(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	state, e := s.DB.One(ctx, "SELECT epoch,secret FROM analytics_state")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO import_sources VALUES('legacy','source.md','hash',X'0001FF',?)", database.Now()); e != nil {
		t.Fatal(e)
	}
	result, e := s.CreateFullBackup(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(s.Options.DataDir, "backups", result["id"].(string)+".tar.gz")
	restored := filepath.Join(t.TempDir(), "restored")
	if _, e = s.RestoreFullBackup(ctx, path, restored); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RestoreFullBackup(ctx, path, restored); e == nil {
		t.Fatal("overwrote existing restore")
	}
	copy, e := database.Open(filepath.Join(restored, "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer copy.Close()
	after, e := copy.One(ctx, "SELECT epoch,secret FROM analytics_state")
	if e != nil {
		t.Fatal(e)
	}
	if state.String("epoch") == after.String("epoch") || state.String("secret") == after.String("secret") {
		t.Fatal("analytics identifiers not rotated")
	}
	locked, e := copy.One(ctx, "SELECT restore_locked FROM security_state")
	if e != nil || !locked.Bool("restore_locked") {
		t.Fatalf("restore not locked: %v %v", locked, e)
	}
	live, _ := s.DB.One(ctx, "SELECT epoch,secret FROM analytics_state")
	if live.String("secret") != state.String("secret") {
		t.Fatal("live state modified")
	}
	out, e := s.ExportData(ctx)
	if e != nil {
		t.Fatal(e)
	}
	sources := out["originalSources"].([]database.Row)
	if sources[0]["payload"] != "AAH/" {
		t.Fatalf("blob export corrupted %v", sources)
	}
}
func TestSimpleBackup(t *testing.T) {
	s, _ := fixture(t)
	if _, e := s.CreateBackup(context.Background()); e != nil {
		t.Fatal(e)
	}
}
func TestArchiveRejectsSpecialPathsAndLinks(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", "a/../../escape", "a\\b"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "evil.tar.gz")
			f, _ := os.Create(path)
			gz := gzip.NewWriter(f)
			tw := tar.NewWriter(gz)
			_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: 1})
			_, _ = tw.Write([]byte("x"))
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			if e := extractArchive(context.Background(), path, t.TempDir()); e == nil {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
	for _, kind := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeFifo} {
		path := filepath.Join(t.TempDir(), "evil.tar.gz")
		f, _ := os.Create(path)
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: "file", Typeflag: kind, Linkname: "outside"})
		_ = tw.Close()
		_ = gz.Close()
		_ = f.Close()
		if e := extractArchive(context.Background(), path, t.TempDir()); e == nil {
			t.Fatal("link accepted")
		}
	}
}

package content

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func fixture(t *testing.T) *Service {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatalf("%#v", e)
	}
	t.Cleanup(func() { db.Close() })
	return &Service{db, contracts.ParseObject}
}
func input(path string) map[string]any {
	return map[string]any{"title": "  测试  ", "path": path, "body": "Markdown"}
}
func errorCode(t *testing.T, e error, want string) {
	t.Helper()
	var ae *apierr.Error
	if !errors.As(e, &ae) || ae.Code != want {
		t.Fatalf("got %v want %s", e, want)
	}
}
func TestRevisionConflictAndPublicPathFreeze(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	first, e := s.Save(ctx, input("/first/"), "", "")
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if string(first.Content) != `{"title":"测试","path":"/first","kind":"post","format":"markdown","body":"Markdown","excerpt":"","tags":[],"categories":[],"cover":"","publishedAt":null,"commentEnabled":true,"license":"CC BY-NC-SA 4.0"}` {
		t.Fatalf("Node normalization differs: %s", first.Content)
	}
	next := input("/first")
	next["baseRevision"] = float64(1)
	second, e := s.Save(ctx, next, first.ID, "")
	if e != nil || second.Revision != 2 {
		t.Fatalf("%v %v", second, e)
	}
	_, e = s.Save(ctx, next, first.ID, "")
	errorCode(t, e, "REVISION_CONFLICT")
	if _, e = s.DB.Exec(ctx, "UPDATE contents SET selected_revision=1 WHERE id=?", first.ID); e != nil {
		t.Fatalf("%#v", e)
	}
	next["baseRevision"] = float64(2)
	next["path"] = "/moved"
	_, e = s.Save(ctx, next, first.ID, "")
	errorCode(t, e, "PUBLISHED_PATH_LOCKED")
	count, e := s.DB.One(ctx, "SELECT count(*) n FROM revisions WHERE content_id=?", first.ID)
	if e != nil || count.Int("n") != 2 {
		t.Fatal("failed writes created a revision")
	}
}
func TestPathAndDisabledPluginFailuresAreAtomic(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	_, e := s.Save(ctx, input("/archives"), "", "")
	errorCode(t, e, "RESERVED_PATH")
	one, e := s.Save(ctx, input("/unique"), "", "")
	if e != nil {
		t.Fatalf("%#v", e)
	}
	_, e = s.Save(ctx, input("/unique"), "", "")
	errorCode(t, e, "PATH_CONFLICT")
	album := input("/album")
	album["kind"] = "album"
	_, e = s.Save(ctx, album, "", "")
	errorCode(t, e, "PLUGIN_DISABLED")
	count, e := s.DB.One(ctx, "SELECT count(*) n FROM contents")
	if e != nil || count.Int("n") != 1 {
		t.Fatal("failed content leaked")
	}
	if _, e = s.PublicSubject(ctx, one.ID); e == nil {
		t.Fatal("draft is public")
	}
}
func TestCallerTransactionRollsBackRevisionAndAudit(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	sentinel := errors.New("cancel business operation")
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Save(ctx, input("/rollback"), "", ""); e != nil {
			return e
		}
		return sentinel
	})
	if !errors.Is(e, sentinel) {
		t.Fatalf("%#v", e)
	}
	for _, table := range []string{"contents", "revisions", "audit"} {
		r, e := s.DB.One(ctx, "SELECT count(*) n FROM "+table)
		if e != nil || r.Int("n") != 0 {
			t.Fatalf("%s retained partial write", table)
		}
	}
}

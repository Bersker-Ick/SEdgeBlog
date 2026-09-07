package publishing

import (
	"context"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T) *Service {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	s := &Service{DB: db, Content: &content.Service{DB: db, Parse: contracts.ParseObject}}
	s.PublishingTheme = func(context.Context) (Object, error) { return Object{{Name: "id", Value: "theme"}}, nil }
	s.FreezeExtensions = func(context.Context) (Object, error) { return Object{{Name: "plugins", Value: []any{}}}, nil }
	s.PublicAnalytics = func(context.Context) (Object, error) { return Object{}, nil }
	s.FreezeMedia = func(_ context.Context, b Object) (Object, error) { return b, nil }
	s.AssertCompatibility = func(context.Context, Object, Object) error { return nil }
	s.ValidatePaths = func(Object) error { return nil }
	return s
}
func saved(t *testing.T, s *Service, path string) *content.AdminContent {
	t.Helper()
	c, e := s.Content.Save(context.Background(), map[string]any{"path": path, "title": "title", "body": "body"}, "", "")
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func code(t *testing.T, e error, want string) {
	t.Helper()
	var ae *apierr.Error
	if !errors.As(e, &ae) || ae.Code != want {
		t.Fatalf("got %v want %s", e, want)
	}
}
func TestAtomicSelectionAndFrozenBundle(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	a := saved(t, s, "/one")
	r, e := s.Queue(ctx, []Selection{{ID: a.ID, Revision: 1}}, []string{"target"})
	if e != nil {
		t.Fatal(e)
	}
	raw, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", str(r, "releaseId"))
	if e != nil {
		t.Fatal(e)
	}
	bundle, e := decode([]byte(raw.String("bundle")))
	if e != nil {
		t.Fatal(e)
	}
	if num(objects(get(bundle, "contents"))[0], "revision") != 1 {
		t.Fatal("wrong frozen revision")
	}
	_, e = s.Content.Save(ctx, map[string]any{"path": "/one", "title": "new", "body": "new", "baseRevision": 1}, a.ID, "")
	if e != nil {
		t.Fatal(e)
	}
	selected, e := s.Selected(ctx, nil)
	if e != nil || str(selected[0], "title") != "title" {
		t.Fatalf("draft leaked: %v %v", selected, e)
	}
	before, _ := s.DB.One(ctx, "SELECT count(*) n FROM releases")
	s.ValidatePaths = func(Object) error { return errors.New("collision") }
	_, e = s.Queue(ctx, []Selection{{ID: a.ID, Revision: 2}}, nil)
	code(t, e, "PATH_CONFLICT")
	after, _ := s.DB.One(ctx, "SELECT count(*) n FROM releases")
	row, _ := s.Content.Row(ctx, a.ID)
	if before.Int("n") != after.Int("n") || row.Int("selected_revision") != 1 {
		t.Fatal("failed queue changed public state")
	}
}
func TestWithdrawalRevokesAndCannotRollback(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	c := saved(t, s, "/withdraw")
	r, e := s.Queue(ctx, []Selection{{ID: c.ID, Revision: 1}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Withdraw(ctx, c.ID, nil); e != nil {
		t.Fatal(e)
	}
	old, _ := s.DB.One(ctx, "SELECT revoked FROM releases WHERE id=?", str(r, "releaseId"))
	if !old.Bool("revoked") {
		t.Fatal("historical release not revoked")
	}
	_, e = s.Rollback(ctx, str(r, "releaseId"), nil)
	code(t, e, "REVOKED_RELEASE")
	_, e = s.Queue(ctx, []Selection{{ID: c.ID, Revision: 1}}, nil)
	code(t, e, "WITHDRAWN")
}
func TestDuplicateAndRollbackRefresh(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	c := saved(t, s, "/restore")
	_, e := s.Queue(ctx, []Selection{{ID: c.ID, Revision: 1}, {ID: c.ID, Revision: 1}}, nil)
	code(t, e, "DUPLICATE_SELECTION")
	r, e := s.Queue(ctx, []Selection{{ID: c.ID, Revision: 1}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.Content.Save(ctx, map[string]any{"path": "/restore", "title": "new", "body": "new", "baseRevision": 1}, c.ID, "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Queue(ctx, []Selection{{ID: c.ID, Revision: 2}}, nil); e != nil {
		t.Fatal(e)
	}
	next, e := s.Rollback(ctx, str(r, "releaseId"), nil)
	if e != nil {
		t.Fatal(e)
	}
	if num(next, "generation") != 3 {
		t.Fatal("rollback reused generation")
	}
	row, _ := s.Content.Row(ctx, c.ID)
	if row.Int("selected_revision") != 1 || row.Int("revision") != 2 {
		t.Fatal("rollback lost draft or wrong selection")
	}
}

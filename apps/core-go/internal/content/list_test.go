package content

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func listFixture(t *testing.T) *Service {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatalf("%#v", e)
	}
	t.Cleanup(func() { db.Close() })
	return &Service{db, contracts.ParseObject}
}

func actor(role, accountID string) *security.Principal {
	return &security.Principal{Username: role, Role: role, AccountID: accountID}
}

func TestListQueryFromValuesClampsAndValidates(t *testing.T) {
	if q := ListQueryFromValues("post", "  needle  ", "nonsense", "", "0", "9999"); q.Status != "all" || q.Search != "needle" || q.Page != 1 || q.PageSize != ContentPageMax {
		t.Fatalf("%#v", q)
	}
	if q := ListQueryFromValues("", "", "draft", "", "3", "10"); q.Page != 3 || q.PageSize != 10 || q.Status != "draft" {
		t.Fatalf("%#v", q)
	}
	if q := ListQueryFromValues("post", "标题", "", "", "x", "y"); q.Kind != "post" || q.Page != 1 || q.PageSize != 24 {
		t.Fatalf("%#v", q)
	}
}

func TestListPagesNarrowsInSQL(t *testing.T) {
	s := listFixture(t)
	ctx := context.Background()
	for _, path := range []string{"/a/", "/b/", "/c/", "/d/", "/e/"} {
		input := map[string]any{"title": "条目 " + path, "path": path, "body": "x", "tags": []any{"随笔"}}
		if _, e := s.Save(ctx, input, "", ""); e != nil {
			t.Fatalf("%#v", e)
		}
	}
	if _, e := s.Save(ctx, map[string]any{"title": "关于", "path": "/about/", "kind": "page", "body": "x"}, "", ""); e != nil {
		t.Fatalf("%#v", e)
	}
	page, e := s.List(ctx, actor("owner", "a1"), ListQueryFromValues("post", "", "", "", "1", "2"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if len(page.Items) != 2 || page.Total != 5 || page.TotalPages != 3 {
		t.Fatalf("%#v", page)
	}
	next, e := s.List(ctx, actor("owner", "a1"), ListQueryFromValues("post", "", "", "", "2", "2"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	seen := map[string]bool{}
	for _, item := range append(page.Items, next.Items...) {
		seen[item.ID] = true
	}
	if len(seen) != 4 {
		t.Fatalf("pages overlap: %#v", seen)
	}
	searched, e := s.List(ctx, actor("owner", "a1"), ListQueryFromValues("post", "随笔", "", "", "1", "50"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if searched.Total != 5 {
		t.Fatalf("tag search: %#v", searched.Total)
	}
	byTitle, e := s.List(ctx, actor("owner", "a1"), ListQueryFromValues("post", "条目 /c/", "", "", "1", "50"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if byTitle.Total != 1 {
		t.Fatalf("title search: %#v", byTitle.Total)
	}
	pages, e := s.List(ctx, actor("owner", "a1"), ListQueryFromValues("page", "", "", "", "1", "50"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if pages.Total != 1 {
		t.Fatalf("kind filter: %#v", pages.Total)
	}
	all, e := s.List(ctx, actor("owner", "a1"), ListQueryFromValues("", "", "", "", "1", "50"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if all.Total != 6 {
		t.Fatalf("unfiltered: %#v", all.Total)
	}
}

func TestListHidesContentOwnedByOtherAccounts(t *testing.T) {
	s := listFixture(t)
	ctx := context.Background()
	mine, e := s.Save(ctx, map[string]any{"title": "我的", "path": "/mine/", "body": "x"}, "", "a1")
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if _, e := s.Save(ctx, map[string]any{"title": "别人的", "path": "/theirs/", "body": "x"}, "", "a2"); e != nil {
		t.Fatalf("%#v", e)
	}
	if _, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO content_ownership VALUES(?,?)", mine.ID, "a1"); e != nil {
		t.Fatalf("%#v", e)
	}
	listed, e := s.List(ctx, actor("author", "a1"), ListQueryFromValues("", "", "", "", "1", "50"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if listed.Total != 1 || listed.Items[0].ID != mine.ID {
		t.Fatalf("ownership not applied: %#v", listed)
	}
	admin, e := s.List(ctx, actor("admin", "a1"), ListQueryFromValues("", "", "", "", "1", "50"))
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if admin.Total != 2 {
		t.Fatalf("admin must see every content: %#v", admin.Total)
	}
}

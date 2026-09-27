package interactions

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func pageActor(t *testing.T, s *Service) *security.Principal {
	t.Helper()
	ctx := context.Background()
	if s.Security == nil {
		if _, e := s.DB.Exec(ctx, "INSERT INTO admins VALUES('owner','disabled-synthetic-password')"); e != nil {
			t.Fatal(e)
		}
		sec, e := security.Register(http.NewServeMux(), s.DB, security.Options{})
		if e != nil {
			t.Fatal(e)
		}
		s.Security = sec
	}
	p, e := s.Security.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	return p
}

func seedPending(t *testing.T, s *Service, id string, count int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < count; i++ {
		stamp := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339Nano)
		if _, e := s.DB.Exec(ctx, "INSERT INTO comments VALUES(?,?,?,?,?,?,?,?,?,?,?)", commentID(i), id, nil, "visitor", "访客", "", "", "留言", "pending", 0, stamp); e != nil {
			t.Fatal(e)
		}
	}
}

func commentID(i int) string {
	return "00000000-0000-4000-8000-" + string(rune('a'+i%26)) + "000000000000"
}

func TestAdminCommentPageWalksTheWholeBacklog(t *testing.T) {
	s, id, _ := fixture(t)
	seedPending(t, s, id, 12)
	ctx := context.Background()
	seen := map[string]bool{}
	cursor := ""
	for guard := 0; guard < 10; guard++ {
		page, e := s.AdminCommentPage(ctx, pageActor(t, s), "pending", "5", cursor)
		if e != nil {
			t.Fatal(e)
		}
		if len(page.Items) > 5 {
			t.Fatalf("page too large: %d", len(page.Items))
		}
		for _, item := range page.Items {
			entry, _ := item.(map[string]any)
			id, _ := entry["id"].(string)
			if seen[id] {
				t.Fatalf("duplicate %s", id)
			}
			seen[id] = true
		}
		if !page.HasMore {
			break
		}
		next, _ := page.NextCursor.(string)
		if next == "" {
			t.Fatal("hasMore without cursor")
		}
		cursor = next
	}
	if len(seen) != 12 {
		t.Fatalf("walked %d of 12", len(seen))
	}
}

func TestAdminCommentPageRejectsUnusableCursor(t *testing.T) {
	s, id, _ := fixture(t)
	seedPending(t, s, id, 2)
	ctx := context.Background()
	if _, e := s.AdminCommentPage(ctx, pageActor(t, s), "pending", "5", "nonsense"); e == nil {
		t.Fatal("expected a rejected cursor")
	} else {
		var ae *apierr.Error
		if !errors.As(e, &ae) || ae.Code != "INVALID_CURSOR" {
			t.Fatalf("%#v", e)
		}
	}
	if _, e := s.AdminCommentPage(ctx, pageActor(t, s), "nope", "5", ""); e == nil {
		t.Fatal("expected a rejected status")
	}
	if list, e := s.ListComments(ctx, pageActor(t, s), "pending"); e != nil || len(list) != 2 {
		t.Fatalf("flat listing must keep working: %d %#v", len(list), e)
	}
}

func TestAdminCommentPageResolvesSubjectAndReasonInBulk(t *testing.T) {
	s, id, _ := fixture(t)
	seedPending(t, s, id, 3)
	ctx := context.Background()
	if _, e := s.DB.Exec(ctx, "INSERT INTO comment_preferences VALUES(?,?,?)", commentID(0), 0, "重复内容"); e != nil {
		t.Fatal(e)
	}
	page, e := s.AdminCommentPage(ctx, pageActor(t, s), "pending", "10", "")
	if e != nil {
		t.Fatal(e)
	}
	if len(page.Items) != 3 {
		t.Fatalf("%d", len(page.Items))
	}
	first, _ := page.Items[0].(map[string]any)
	if first["subjectTitle"] != "Public" {
		t.Fatalf("subject title: %#v", first["subjectTitle"])
	}
	found := false
	for _, item := range page.Items {
		entry, _ := item.(map[string]any)
		if entry["moderationReason"] == "重复内容" {
			found = true
		}
	}
	if !found {
		t.Fatal("moderation reason missing")
	}
}

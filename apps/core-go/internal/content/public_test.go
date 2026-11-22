package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

var commentEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func commentStamp(offset int) string {
	return commentEpoch.Add(time.Duration(offset) * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
}

// subject publishes a content row and seeds its comments with exact sort keys
// so a test can place a page boundary or hide a row deterministically.
func subject(t *testing.T, s *Service, path string, specs []string) string {
	t.Helper()
	ctx := context.Background()
	saved, e := s.Save(ctx, input(path), "", "")
	if e != nil {
		t.Fatalf("%#v", e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE contents SET selected_revision=1 WHERE id=?", saved.ID); e != nil {
		t.Fatalf("%#v", e)
	}
	for i, spec := range specs {
		// spec is "id" for a top level comment or "id>parent" for a reply.
		id, parent := splitSpec(spec)
		e = s.DB.Tx(ctx, func(ctx context.Context) error {
			_, e := s.DB.Exec(ctx, `INSERT INTO comments(id,subject_id,parent_id,actor,name,email,website,body,status,is_admin,created_at)
VALUES(?,?,?,'visitor','name',?,'','body','approved',0,?)`, id, saved.ID, parent, id+"@example.test", commentStamp(i))
			return e
		})
		if e != nil {
			t.Fatalf("%s: %#v", spec, e)
		}
	}
	return saved.ID
}
func splitSpec(spec string) (string, any) {
	if i := strings.IndexByte(spec, '>'); i >= 0 {
		return spec[:i], spec[i+1:]
	}
	return spec, nil
}
func specs(prefix string, n int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("%s%04d", prefix, i))
	}
	return out
}
func page(t *testing.T, s *Service, id, cursor string, limit int) *CommentPage {
	t.Helper()
	p, e := s.CommentPage(context.Background(), id, cursor, limit)
	if e != nil {
		t.Fatalf("%#v", e)
	}
	return p
}
func next(t *testing.T, p *CommentPage) string {
	t.Helper()
	cursor, ok := p.NextCursor.(string)
	if !ok || cursor == "" {
		t.Fatalf("nextCursor missing or not a token: %#v", p.NextCursor)
	}
	return cursor
}
func cursorError(t *testing.T, e error) {
	t.Helper()
	var ae *apierr.Error
	if !errors.As(e, &ae) || ae.Code != "COMMENT_CURSOR_INVALID" || ae.Status != 400 {
		t.Fatalf("got %#v want 400 COMMENT_CURSOR_INVALID", e)
	}
}
func ids(comments []PublicComment) []string {
	out := make([]string, 0, len(comments))
	for _, c := range comments {
		out = append(out, c.ID)
	}
	return out
}

// F04: hiding the comment a cursor names must not send the reader back to the
// first page. The composite cursor compares sort values, so continuation holds
// even when the row it was minted from is gone.
func TestCommentPageContinuesAfterTheCursorCommentIsHidden(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	id := subject(t, s, "/hidden-cursor", specs("c", 120))
	first := page(t, s, id, "", 50)
	if got := ids(first.Comments); got[0] != "c0000" || got[49] != "c0049" {
		t.Fatalf("page 1 is not the oldest slice: %v", got[:2])
	}
	cursor := next(t, first)
	if _, e := s.DB.Exec(ctx, "UPDATE comments SET status='hidden' WHERE id='c0049'"); e != nil {
		t.Fatalf("%#v", e)
	}
	second := page(t, s, id, cursor, 50)
	if got := ids(second.Comments); got[0] != "c0050" || got[49] != "c0099" {
		t.Fatalf("page 2 restarted or skipped: %v %v", got[0], got[49])
	}
	for _, c := range second.Comments {
		for _, seen := range first.Comments {
			if c.ID == seen.ID {
				t.Fatalf("page 2 repeated %s", c.ID)
			}
		}
	}
	// The hidden row leaves the approved set for good, so the walk ends one short.
	seen := map[string]bool{}
	total := 0
	cursor = ""
	for {
		p := page(t, s, id, cursor, 50)
		for _, c := range p.Comments {
			if seen[c.ID] {
				t.Fatalf("walk repeated %s", c.ID)
			}
			seen[c.ID] = true
			total++
		}
		if p.NextCursor == nil {
			break
		}
		cursor = next(t, p)
	}
	if total != 119 {
		t.Fatalf("walk saw %d approved comments, want 119", total)
	}
	if last := page(t, s, id, "", 50); last.Comments[49].ID != "c0050" || len(last.Comments) != 50 {
		t.Fatalf("page 1 after moderation: %d %s", len(last.Comments), last.Comments[49].ID)
	}
}

func TestCommentPageKeepsOrderAcrossEqualTimestamps(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	id := subject(t, s, "/equal", specs("e", 10))
	if _, e := s.DB.Exec(ctx, "UPDATE comments SET created_at=? WHERE subject_id=?", commentStamp(0), id); e != nil {
		t.Fatalf("%#v", e)
	}
	walked := []string{}
	cursor := ""
	for {
		p := page(t, s, id, cursor, 4)
		if len(p.Comments) > 4 {
			t.Fatalf("page exceeded the limit: %d", len(p.Comments))
		}
		walked = append(walked, ids(p.Comments)...)
		if p.NextCursor == nil {
			break
		}
		cursor = next(t, p)
	}
	want := specs("e", 10)
	if fmt.Sprint(walked) != fmt.Sprint(want) {
		t.Fatalf("equal timestamps produced a gap or duplicate:\n got %v\nwant %v", walked, want)
	}
}

func TestCommentPageRejectsForeignAndMalformedCursors(t *testing.T) {
	s := fixture(t)
	a := subject(t, s, "/a", specs("a", 3))
	b := subject(t, s, "/b", specs("b", 3))
	for cursor, reason := range map[string]string{
		EncodeCommentCursor(b, commentStamp(1), "b0001"): "composite cursor minted for another subject",
		"b0001":                                     "bare comment id of another subject",
		commentCursorPrefix + "!!!not base64!!!":    "malformed token",
		commentCursorPrefix + "YWJj":                "token without all three parts",
		commentCursorPrefix + "!!":                  "truncated base64",
		EncodeCommentCursor(a, commentStamp(1), ""): "token without a comment id",
		"missing-comment":                           "unknown comment id",
	} {
		_, e := s.CommentPage(context.Background(), a, cursor, 50)
		if e == nil {
			t.Fatalf("%s was accepted: %q", reason, cursor)
		}
		cursorError(t, e)
	}
	// A refused cursor must never degrade into the first page.
	p := page(t, s, a, "", 50)
	if got := ids(p.Comments); got[0] != "a0000" {
		t.Fatalf("first page changed: %v", got)
	}
}

// A legacy bare comment id still resolves, but only while it names an
// approved comment of this subject; a moderated or foreign one is refused.
func TestCommentPageResolvesLegacyBareCommentIdCursor(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	id := subject(t, s, "/legacy", specs("l", 60))
	first := page(t, s, id, "", 50)
	second := page(t, s, id, first.Comments[49].ID, 50)
	if got := ids(second.Comments); got[0] != "l0050" {
		t.Fatalf("legacy cursor did not continue: %v", got[0])
	}
	if _, e := s.DB.Exec(ctx, "UPDATE comments SET status='hidden' WHERE id='l0049'"); e != nil {
		t.Fatalf("%#v", e)
	}
	_, e := s.CommentPage(ctx, id, "l0049", 50)
	cursorError(t, e)
	if _, e = s.CommentPage(ctx, id, "l0048", 50); e != nil {
		t.Fatalf("live legacy cursor refused: %#v", e)
	}
}

func TestCommentPageHidesParentsThatAreNotPubliclyApproved(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	id := subject(t, s, "/parents", []string{"p0000", "p0001", "p0002>p0000", "p0003>p0001", "p0004>p0002"})
	other := subject(t, s, "/parents-other", []string{"x0000"})
	if _, e := s.DB.Exec(ctx, "UPDATE comments SET parent_id='x0000' WHERE id='p0004'"); e != nil {
		t.Fatalf("%#v", e)
	}
	if _, e := s.DB.Exec(ctx, "UPDATE comments SET status='hidden' WHERE id='p0001'"); e != nil {
		t.Fatalf("%#v", e)
	}
	foreign, e := s.CommentPage(ctx, other, "", 50)
	if e != nil || foreign.Comments[0].ID != "x0000" || foreign.Comments[0].ParentID != nil {
		t.Fatalf("neighbour subject page: %#v %v", foreign, e)
	}
	p := page(t, s, id, "", 50)
	// p0001 is hidden: it is not returned and its reply p0003 loses the link.
	want := map[string]any{"p0000": nil, "p0002": "p0000", "p0003": nil, "p0004": nil}
	if len(p.Comments) != len(want) {
		t.Fatalf("page size changed: %d", len(p.Comments))
	}
	for _, c := range p.Comments {
		if c.ParentID != want[c.ID] {
			t.Fatalf("%s parent = %#v want %#v", c.ID, c.ParentID, want[c.ID])
		}
	}
	// A hidden comment is not returned at all, so its reply reads as top level.
	all, e := s.PublicComments(ctx, id)
	if e != nil || len(all) != 4 {
		t.Fatalf("snapshot read changed: %d %v", len(all), e)
	}
	for _, c := range all {
		if c.ID == "p0001" {
			t.Fatal("hidden comment stayed public")
		}
		if c.ID == "p0003" && c.ParentID != nil {
			t.Fatalf("hidden parent still linked: %#v", c.ParentID)
		}
		if c.ID == "p0002" && c.ParentID != "p0000" {
			t.Fatalf("approved parent lost: %#v", c.ParentID)
		}
	}
}

func TestCommentPageWalksALargeSubjectInBoundedPages(t *testing.T) {
	s := fixture(t)
	id := subject(t, s, "/large", specs("g", 500))
	first := page(t, s, id, "", CommentPageLimit)
	if len(first.Comments) != CommentPageLimit {
		t.Fatalf("page size is not bounded: %d", len(first.Comments))
	}
	if first.Comments[0].ID != "g0000" {
		t.Fatalf("first page is not the oldest: %s", first.Comments[0].ID)
	}
	seen := map[string]bool{}
	pages, total := 0, 0
	cursor := ""
	for {
		p := page(t, s, id, cursor, CommentPageLimit)
		pages++
		if len(p.Comments) > CommentPageLimit {
			t.Fatalf("page exceeded the limit: %d", len(p.Comments))
		}
		for _, c := range p.Comments {
			if seen[c.ID] {
				t.Fatalf("walk repeated %s", c.ID)
			}
			seen[c.ID] = true
			total++
		}
		if p.NextCursor == nil {
			break
		}
		cursor = next(t, p)
	}
	if pages != 10 || total != 500 {
		t.Fatalf("walked %d comments in %d pages, want 500 in 10", total, pages)
	}
	// The static snapshot is still a full read and must not be truncated.
	snapshot, e := s.Snapshot(context.Background(), id)
	if e != nil || len(snapshot.Comments) != 500 {
		t.Fatalf("snapshot read is not complete: %d %v", len(snapshot.Comments), e)
	}
}

// provider/subject are reserved for third-party sign-in. Until that exists they
// must not appear at all: an anonymous comment that suddenly carried
// "provider":"github" would be a spoofed identity in every built page.
func TestPublicCommentOmitsReservedIdentity(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	id := subject(t, s, "/identity", []string{"c1"})
	comments, e := s.PublicComments(ctx, id)
	if e != nil {
		t.Fatalf("%#v", e)
	}
	encoded, e := json.Marshal(comments)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(encoded), "provider") || strings.Contains(string(encoded), "subject\":") {
		t.Fatalf("reserved identity leaked into the public payload: %s", encoded)
	}
}

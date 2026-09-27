package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type commentPageBody struct {
	Data struct {
		Comments []struct {
			ID        string `json:"id"`
			ParentID  any    `json:"parentId"`
			CreatedAt string `json:"createdAt"`
		} `json:"comments"`
		NextCursor *string `json:"nextCursor"`
	} `json:"data"`
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

func publicCommentFixture(t *testing.T) (*App, string) {
	t.Helper()
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	app, e := New(db, Options{Security: security.Options{Origins: []string{"http://localhost"}, RPID: "localhost"}})
	if e != nil {
		t.Fatal(e)
	}
	saved, e := app.Content.Save(ctx, map[string]any{"title": "游标", "path": "/cursor", "body": "Markdown"}, "", "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "UPDATE contents SET selected_revision=1 WHERE id=?", saved.ID); e != nil {
		t.Fatal(e)
	}
	return app, saved.ID
}

func seedComments(t *testing.T, db *database.Store, subject, prefix string, n int) {
	t.Helper()
	ctx := context.Background()
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		e := db.Tx(ctx, func(ctx context.Context) error {
			_, e := db.Exec(ctx, `INSERT INTO comments(id,subject_id,parent_id,actor,name,email,website,body,status,is_admin,created_at)
VALUES(?,?,NULL,'visitor','name',?,'','body','approved',0,?)`, fmt.Sprintf("%s%04d", prefix, i), subject, fmt.Sprintf("%s@example.test", prefix), epoch.Add(time.Duration(i)*time.Second).UTC().Format("2006-01-02T15:04:05.000Z"))
			return e
		})
		if e != nil {
			t.Fatal(e)
		}
	}
}

func publicComments(t *testing.T, app *App, subject, cursor string) commentPageBody {
	t.Helper()
	path := "/api/public/subjects/" + subject + "/comments"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost"+path, nil))
	var body commentPageBody
	if e := json.Unmarshal(w.Body.Bytes(), &body); e != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body.String(), e)
	}
	if w.Code >= 400 && body.Error.Code != "COMMENT_CURSOR_INVALID" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	return body
}

func commentIDs(body commentPageBody) []string {
	out := make([]string, 0, len(body.Data.Comments))
	for _, c := range body.Data.Comments {
		out = append(out, c.ID)
	}
	return out
}

// F04 end to end: the endpoint hands out an opaque cursor, and hiding the
// comment that cursor names still continues after it instead of replaying
// page one.
func TestPublicCommentCursorKeepsReadingPositionAfterModeration(t *testing.T) {
	app, subject := publicCommentFixture(t)
	seedComments(t, app.DB, subject, "c", 60)
	first := publicComments(t, app, subject, "")
	if len(first.Data.Comments) != 50 || first.Data.NextCursor == nil {
		t.Fatalf("page 1: %d %v", len(first.Data.Comments), first.Data.NextCursor)
	}
	if first.Data.Comments[0].ID != "c0000" || first.Data.Comments[49].ID != "c0049" {
		t.Fatalf("page 1 order: %v", commentIDs(first)[:2])
	}
	cursor := *first.Data.NextCursor
	if _, e := app.DB.Exec(context.Background(), "UPDATE comments SET status='hidden' WHERE id='c0049'"); e != nil {
		t.Fatal(e)
	}
	second := publicComments(t, app, subject, cursor)
	got := commentIDs(second)
	if len(got) != 10 || got[0] != "c0050" {
		t.Fatalf("page 2 restarted or truncated: %d %v", len(got), got)
	}
	if second.Data.NextCursor != nil {
		t.Fatalf("tail page advertised another cursor: %q", *second.Data.NextCursor)
	}
	seen := map[string]bool{}
	for _, id := range commentIDs(first) {
		seen[id] = true
	}
	for _, id := range got {
		if seen[id] {
			t.Fatalf("page 2 repeated %s", id)
		}
	}
}

func TestPublicCommentCursorRejectsForeignAndMalformedValues(t *testing.T) {
	app, subject := publicCommentFixture(t)
	other, e := app.Content.Save(context.Background(), map[string]any{"title": "其他", "path": "/cursor-other", "body": "Markdown"}, "", "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = app.DB.Exec(context.Background(), "UPDATE contents SET selected_revision=1 WHERE id=?", other.ID); e != nil {
		t.Fatal(e)
	}
	seedComments(t, app.DB, subject, "c", 3)
	seedComments(t, app.DB, other.ID, "x", 60)
	// A cursor the endpoint itself minted for the other article.
	page := publicComments(t, app, other.ID, "")
	if page.Data.NextCursor == nil {
		t.Fatal("foreign subject produced no cursor")
	}
	for name, cursor := range map[string]string{
		"foreign subject cursor": *page.Data.NextCursor,
		"foreign comment id":     "x0000",
		"malformed token":        "c1.@@@",
		"unknown comment":        "nope",
	} {
		body := publicComments(t, app, subject, cursor)
		if body.Error.Code != "COMMENT_CURSOR_INVALID" {
			t.Fatalf("%s was accepted: %+v", name, body.Data)
		}
		if len(body.Data.Comments) != 0 || body.Data.NextCursor != nil {
			t.Fatalf("%s leaked a page: %+v", name, body.Data)
		}
	}
	if body := publicComments(t, app, subject, ""); len(body.Data.Comments) != 3 {
		t.Fatalf("first page changed: %+v", commentIDs(body))
	}
}

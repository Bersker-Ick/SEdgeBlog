package interactions

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func fixture(t *testing.T) (*Service, string, string) {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	c := &content.Service{DB: db, Parse: contracts.ParseObject}
	item, e := c.Save(context.Background(), map[string]any{"title": "Public", "path": "/public", "body": "test"}, "", "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(context.Background(), "UPDATE contents SET selected_revision=1 WHERE id=?", item.ID); e != nil {
		t.Fatal(e)
	}
	s := &Service{DB: db, Content: c}
	token, e := s.NewVisitor(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	actor, e := s.Actor(context.Background(), token)
	if e != nil {
		t.Fatal(e)
	}
	return s, item.ID, actor
}
func TestCommentReplayAndLegacyHash(t *testing.T) {
	s, id, actor := fixture(t)
	ctx := context.Background()
	op := "20000000-0000-4000-8000-000000000001"
	raw := map[string]any{"operationId": op, "name": "  Reader  ", "email": "reader@example.com", "body": "  Hello  "}
	first, repeated, e := s.AddComment(ctx, id, actor, raw)
	if e != nil || repeated {
		t.Fatalf("%s %v %v", first, repeated, e)
	}
	second, repeated, e := s.AddComment(ctx, id, actor, raw)
	if e != nil || !repeated || string(first) != string(second) {
		t.Fatal("replay did not preserve receipt")
	}
	row, e := s.DB.One(ctx, "SELECT request_hash FROM operations WHERE actor=? AND operation_id=?", actor, op)
	if e != nil {
		t.Fatal(e)
	}
	// The exact original Node normalized property order omits false notifyReplies.
	js := `{"kind":"comment","subjectId":"` + id + `","operationId":"` + op + `","name":"Reader","email":"reader@example.com","website":"","body":"Hello","parentId":null,"honeypot":""}`
	if row.String("request_hash") != cryptox.SHA256(js) {
		t.Fatal("legacy request digest changed")
	}
	raw["body"] = "Changed"
	_, _, e = s.AddComment(ctx, id, actor, raw)
	var ae *apierr.Error
	if !errors.As(e, &ae) || ae.Code != "OPERATION_CONFLICT" {
		t.Fatalf("%v", e)
	}
	count, e := s.DB.One(ctx, "SELECT count(*) n FROM comments")
	if e != nil || count.Int("n") != 1 {
		t.Fatal("duplicate comments persisted")
	}
}
func TestConcurrentLikeSequencesNeverRegress(t *testing.T) {
	s, id, actor := fixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 1; i <= 20; i++ {
		wg.Go(func() {
			_, e := s.Like(ctx, id, actor, map[string]any{"operationId": database.MustID(), "liked": i%2 == 0, "sequence": float64(i)})
			errs <- e
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	row, e := s.DB.One(ctx, "SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?", id, actor)
	if e != nil || row.Int("sequence") != 20 || !row.Bool("liked") {
		t.Fatalf("%v %v", row, e)
	}
	_, e = s.Like(ctx, id, actor, map[string]any{"operationId": database.MustID(), "liked": false, "sequence": float64(20)})
	var ae *apierr.Error
	if !errors.As(e, &ae) || ae.Code != "SEQUENCE_CONFLICT" {
		t.Fatalf("%v", e)
	}
}
func TestSpamIsHiddenButSubmissionReceiptDoesNotExposeRule(t *testing.T) {
	s, id, actor := fixture(t)
	ctx := context.Background()
	settings, e := contracts.ParseObject("ModerationSettingsSchema", map[string]any{"enabled": true, "blockedTerms": []any{"blocked"}})
	if e != nil {
		t.Fatal(e)
	}
	bytes, e := cryptox.EncodeLegacyJSON(settings)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE moderation_settings SET value=? WHERE id=1", string(bytes)); e != nil {
		t.Fatal(e)
	}
	result, _, e := s.AddComment(ctx, id, actor, map[string]any{"operationId": database.MustID(), "name": "Reader", "email": "reader@example.com", "body": "blocked"})
	if e != nil {
		t.Fatal(e)
	}
	var receipt map[string]any
	json.Unmarshal(result, &receipt)
	if receipt["status"] != "pending" {
		t.Fatal("submission exposes moderation rule")
	}
	row, e := s.DB.One(ctx, "SELECT status FROM comments WHERE id=?", receipt["commentId"])
	if e != nil || row.String("status") != "hidden" {
		t.Fatal("spam was not hidden")
	}
}

// The reserved (provider, subject) pair must come from a server-side OAuth
// exchange, never from the request body. Either the contract rejects the extra
// keys or it drops them; both are acceptable, silently storing them is not.
func TestCommentCannotClaimThirdPartyIdentity(t *testing.T) {
	s, id, actor := fixture(t)
	ctx := context.Background()
	raw := map[string]any{
		"operationId": database.MustID(),
		"name":        "Reader",
		"email":       "reader@example.com",
		"body":        "hello",
		"provider":    "github",
		"subject":     "42",
	}
	_, _, e := s.AddComment(ctx, id, actor, raw)
	comments, readErr := s.Content.PublicComments(ctx, id)
	if readErr != nil {
		t.Fatal(readErr)
	}
	encoded, _ := json.Marshal(comments)
	if strings.Contains(string(encoded), "github") {
		t.Fatalf("client supplied identity reached the public payload: %s", encoded)
	}
	if e != nil {
		var failure *apierr.Error
		if !errors.As(e, &failure) {
			t.Fatalf("unexpected error shape: %v", e)
		}
		t.Logf("rejected by the contract: %v", e)
	} else {
		t.Logf("accepted and dropped the extra keys")
	}
}

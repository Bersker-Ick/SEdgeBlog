package publishing

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func reviewFixture(t *testing.T) (*Service, *security.Principal, *security.Principal, *security.Principal) {
	t.Helper()
	s := fixture(t)
	ctx := context.Background()
	if _, e := s.DB.Exec(ctx, "INSERT INTO admins VALUES('owner','disabled-synthetic-password')"); e != nil {
		t.Fatal(e)
	}
	sec, e := security.Register(http.NewServeMux(), s.DB, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	s.Security = sec
	owner, e := sec.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	actors := []*security.Principal{}
	for _, role := range []string{"editor", "author"} {
		id := database.MustID()
		if _, e = s.DB.Exec(ctx, "INSERT INTO admins VALUES(?,'disabled-synthetic-password')", role); e != nil {
			t.Fatal(e)
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO account_ids VALUES(?,?)", role, id); e != nil {
			t.Fatal(e)
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO account_profiles(account_id,role,created_at) VALUES(?,?,?)", id, role, database.Now()); e != nil {
			t.Fatal(e)
		}
		actor, e := sec.ResolveActor(ctx, role)
		if e != nil {
			t.Fatal(e)
		}
		actors = append(actors, actor)
	}
	return s, owner, actors[0], actors[1]
}
func reviewCode(t *testing.T, e error, want string) {
	t.Helper()
	var v interface{ ErrorCode() string }
	if !errors.As(e, &v) || v.ErrorCode() != want {
		t.Fatalf("want %s got %#v", want, e)
	}
}
func TestReviewReplayVersionAndReviewerRevocation(t *testing.T) {
	s, owner, editor, author := reviewFixture(t)
	ctx := context.Background()
	c, e := s.Content.Save(ctx, map[string]any{"title": "Article", "path": "/review", "body": "First"}, "", author.AccountID)
	if e != nil {
		t.Fatal(e)
	}
	input := map[string]any{"operationId": database.MustID(), "revision": c.Revision}
	review, e := s.SubmitReview(ctx, author, c.ID, input)
	if e != nil {
		t.Fatal(e)
	}
	replayed, e := s.SubmitReview(ctx, author, c.ID, input)
	if e != nil || str(review, "id") != str(replayed, "id") {
		t.Fatal(replayed, e)
	}
	input["revision"] = 2
	if _, e = s.SubmitReview(ctx, author, c.ID, input); e == nil {
		t.Fatal("changed operation accepted")
	} else {
		reviewCode(t, e, "OPERATION_CONFLICT")
	}
	_, e = s.DecideReview(ctx, author, str(review, "id"), map[string]any{"operationId": database.MustID(), "baseVersion": 1, "decision": "approved", "note": ""})
	reviewCode(t, e, "FORBIDDEN")
	comment, e := s.CommentReview(ctx, editor, str(review, "id"), map[string]any{"operationId": database.MustID(), "baseVersion": 1, "body": " 请补充说明 "})
	if e != nil || str(comment, "id") == "" {
		t.Fatal(comment, e)
	}
	_, e = s.DecideReview(ctx, editor, str(review, "id"), map[string]any{"operationId": database.MustID(), "baseVersion": 1, "decision": "approved", "note": ""})
	reviewCode(t, e, "REVIEW_CHANGED")
	review, e = s.DecideReview(ctx, editor, str(review, "id"), map[string]any{"operationId": database.MustID(), "baseVersion": 2, "decision": "approved", "note": " 通过 "})
	if e != nil || str(review, "state") != "approved" || str(review, "decisionNote") != "通过" {
		t.Fatal(review, e)
	}
	grant, e := s.CreatePublicationGrant(ctx, editor, []Selection{{ID: c.ID, Revision: c.Revision}}, []string{"target"}, "", nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.ValidateGrant(ctx, grant); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?", editor.AccountID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ValidateGrant(ctx, grant); e == nil {
		t.Fatal("revoked grant accepted")
	} else {
		reviewCode(t, e, "PUBLISH_RECONFIRM")
	}
	_, e = s.CreatePublicationGrant(ctx, owner, []Selection{{ID: c.ID, Revision: c.Revision}}, nil, "", nil)
	reviewCode(t, e, "OVERRIDE_REASON_REQUIRED")
	grant, e = s.CreatePublicationGrant(ctx, owner, []Selection{{ID: c.ID, Revision: c.Revision}}, nil, "紧急发布，稍后复核", nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.ValidateGrant(ctx, grant); e != nil {
		t.Fatal(e)
	}
}
func TestSelfReviewAndConcurrentIdempotency(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c, e := s.Content.Save(ctx, map[string]any{"title": "Owned", "path": "/self", "body": "Body"}, "", owner.AccountID)
	if e != nil {
		t.Fatal(e)
	}
	input := map[string]any{"operationId": database.MustID(), "revision": c.Revision}
	var wg sync.WaitGroup
	results := make(chan string, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			r, e := s.SubmitReview(ctx, owner, c.ID, input)
			if e != nil {
				errs <- e
			} else {
				results <- str(r, "id")
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	close(results)
	id := ""
	for next := range results {
		if id != "" && next != id {
			t.Fatal("duplicate review IDs")
		}
		id = next
	}
	_, e = s.DecideReview(ctx, owner, id, map[string]any{"operationId": database.MustID(), "baseVersion": 1, "decision": "approved", "note": ""})
	reviewCode(t, e, "SELF_REVIEW")
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM review_requests")
	if e != nil || row.Int("n") != 1 {
		t.Fatal(row, e)
	}
}
func TestAuthorizedReleaseGrantRollbackAndPrepareOutsideWriter(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/authorized")
	prepared := 0
	s.Prepare = func(ctx context.Context, selections []Selection) (context.Context, error) {
		prepared++
		if e := s.DB.TryTx(ctx, func(context.Context) error { return nil }); e != nil {
			t.Fatal("prepare held writer", e)
		}
		return ctx, nil
	}
	result, e := s.QueueAuthorizedRelease(ctx, owner, []Selection{{ID: c.ID, Revision: 1}}, []string{"target"}, "")
	if e != nil || prepared != 1 {
		t.Fatal(result, e, prepared)
	}
	if e = s.ValidateReleaseGrant(ctx, str(result, "releaseId")); e != nil {
		t.Fatal(e)
	}
	s.ValidatePaths = func(Object) error { return errors.New("conflict") }
	_, e = s.QueueAuthorizedRelease(ctx, owner, []Selection{{ID: c.ID, Revision: 1}}, []string{"target"}, "")
	reviewCode(t, e, "PATH_CONFLICT")
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM publication_grants")
	if e != nil || row.Int("n") != 1 {
		t.Fatal(row, e)
	}
	row, e = s.DB.One(ctx, "SELECT count(*) n FROM release_review_links")
	if e != nil || row.Int("n") != 1 {
		t.Fatal(row, e)
	}
}
func TestInheritedTargetsAndServiceRefreshDoNotPublishDrafts(t *testing.T) {
	s, owner, editor, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/inherited")
	release, e := s.QueueAuthorizedRelease(ctx, owner, []Selection{{ID: c.ID, Revision: 1}}, []string{"one", "two"}, "")
	if e != nil {
		t.Fatal(e)
	}
	releaseID := str(release, "releaseId")
	for _, target := range []string{"one", "two"} {
		if _, e = s.DB.Exec(ctx, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,1,'succeeded')", database.MustID(), releaseID, target); e != nil {
			t.Fatal(e)
		}
	}
	grant, e := s.CreatePublicationGrant(ctx, editor, []Selection{{ID: c.ID, Revision: 1}}, []string{"one", "two"}, "", map[string]bool{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.ValidateGrant(ctx, grant); e != nil {
		t.Fatal(e)
	}
	if _, e = s.CreatePublicationGrant(ctx, editor, []Selection{{ID: c.ID, Revision: 1}}, []string{"one", "missing"}, "", map[string]bool{}); e == nil {
		t.Fatal("missing target inherited")
	}
	if _, e = s.Content.Save(ctx, map[string]any{"title": "Draft", "path": "/inherited", "body": "Unpublished", "baseRevision": 1}, c.ID, owner.AccountID); e != nil {
		t.Fatal(e)
	}
	results, e := s.QueueServiceRefresh(ctx, []string{"one", "two"})
	if e != nil || len(results) != 1 {
		t.Fatal(results, e)
	}
	id := str(results[0], "releaseId")
	if e = s.ValidateReleaseGrant(ctx, id); e != nil {
		t.Fatal(e)
	}
	row, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", id)
	if e != nil {
		t.Fatal(e)
	}
	bundle, e := decode([]byte(row.String("bundle")))
	if e != nil {
		t.Fatal(e)
	}
	if num(objects(get(bundle, "contents"))[0], "revision") != 1 {
		t.Fatal("draft leaked")
	}
	if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='failed' WHERE release_id=? AND target='two'", releaseID); e != nil {
		t.Fatal(e)
	}
	if e = s.ValidateReleaseGrant(ctx, id); e == nil {
		t.Fatal("missing source accepted")
	}
	if _, e = s.ValidateGrant(ctx, grant); e == nil {
		t.Fatal("invalid inherited grant accepted")
	}
}
func TestRestoreRevokesReviewsAndQueuedWork(t *testing.T) {
	s, owner, _, author := reviewFixture(t)
	ctx := context.Background()
	c, e := s.Content.Save(ctx, map[string]any{"title": "Restore", "path": "/restore-review", "body": "Body"}, "", author.AccountID)
	if e != nil {
		t.Fatal(e)
	}
	review, e := s.SubmitReview(ctx, author, c.ID, map[string]any{"operationId": database.MustID(), "revision": c.Revision})
	if e != nil {
		t.Fatal(e)
	}
	review, e = s.DecideReview(ctx, owner, str(review, "id"), map[string]any{"operationId": database.MustID(), "baseVersion": 1, "decision": "approved", "note": ""})
	if e != nil {
		t.Fatal(e)
	}
	release, e := s.QueueAuthorizedRelease(ctx, owner, []Selection{{ID: c.ID, Revision: 1}}, []string{"target"}, "")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.ResetReviewsAfterRestore(ctx); e != nil {
		t.Fatal(e)
	}
	row, e := s.DB.One(ctx, "SELECT * FROM review_requests WHERE id=?", str(review, "id"))
	if e != nil || row.String("state") != "changes_requested" {
		t.Fatal(row, e)
	}
	if e = s.ValidateReleaseGrant(ctx, str(release, "releaseId")); e == nil {
		t.Fatal("restored grant accepted")
	}
	row, e = s.DB.One(ctx, "SELECT count(*) n FROM review_operations")
	if e != nil || row.Int("n") != 0 {
		t.Fatal(row, e)
	}
}
func TestLegacyRevisionHashUsesJavaScriptOrdering(t *testing.T) {
	input, e := contracts.ParseObject("ReviewDecisionInputSchema", map[string]any{"note": " note ", "decision": "approved", "baseVersion": 1, "operationId": "20000000-0000-4000-8000-000000000001"})
	if e != nil {
		t.Fatal(e)
	}
	input = set(input, "id", "10000000-0000-4000-8000-000000000001")
	raw, e := cryptox.EncodeLegacyJSON(input)
	if e != nil {
		t.Fatal(e)
	}
	want := `{"operationId":"20000000-0000-4000-8000-000000000001","baseVersion":1,"decision":"approved","note":"note","id":"10000000-0000-4000-8000-000000000001"}`
	if string(raw) != want {
		t.Fatalf("want %s got %s", want, raw)
	}
}

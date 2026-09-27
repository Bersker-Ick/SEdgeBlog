package publishing

import (
	"context"
	"fmt"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func publicationInput(operationID, id string, revision int64, reason string) map[string]any {
	return map[string]any{"operationId": operationID, "selections": []any{map[string]any{"id": id, "revision": revision}}, "targets": []any{"target"}, "reason": reason}
}

func TestPublicationOperationRetryQueuesOneRelease(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/retry-once")
	prepared := 0
	s.Prepare = func(ctx context.Context, selections []Selection) (context.Context, error) {
		prepared++
		return ctx, nil
	}
	operation := database.MustID()
	first, e := s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(operation, c.ID, 1, ""))
	if e != nil {
		t.Fatal(e)
	}
	// A lost response makes the browser repeat the same operation ten times.
	for i := 0; i < 10; i++ {
		again, e := s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(operation, c.ID, 1, ""))
		if e != nil {
			t.Fatal(e)
		}
		if str(again, "releaseId") != str(first, "releaseId") {
			t.Fatal("retry produced a second release", str(again, "releaseId"), str(first, "releaseId"))
		}
	}
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM releases")
	if e != nil || row.Int("n") != 1 {
		t.Fatal(row, e)
	}
	row, e = s.DB.One(ctx, "SELECT count(*) n FROM jobs")
	if e != nil || row.Int("n") != 1 {
		t.Fatal(row, e)
	}
	row, e = s.DB.One(ctx, "SELECT max(generation) n FROM releases")
	if e != nil || row.Int("n") != 1 {
		t.Fatal("retry advanced the generation", row, e)
	}
	// Executor-dependent parsing runs once: a repeat must not pay for it again.
	if prepared != 1 {
		t.Fatal("prepared", prepared)
	}
}

func TestPublicationOperationRejectsChangedRequest(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/changed-request")
	other := saved(t, s, "/changed-request-2")
	operation := database.MustID()
	if _, e := s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(operation, c.ID, 1, "")); e != nil {
		t.Fatal(e)
	}
	_, e := s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(operation, c.ID, 1, "改了理由"))
	reviewCode(t, e, "OPERATION_CONFLICT")
	_, e = s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(operation, other.ID, 1, ""))
	reviewCode(t, e, "OPERATION_CONFLICT")
	// A reordered retry of the same request is still the same operation.
	if _, e = s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(operation, c.ID, 1, "")); e != nil {
		t.Fatal(e)
	}
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM releases")
	if e != nil || row.Int("n") != 1 {
		t.Fatal(row, e)
	}
}

func TestPublicationReceiptIsOwnerScopedAndReauthorized(t *testing.T) {
	s, owner, _, author := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/owner-scoped")
	operation := database.MustID()
	queued, e := s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(operation, c.ID, 1, ""))
	if e != nil {
		t.Fatal(e)
	}
	// Another account may not read the receipt, so it cannot learn whether the
	// operation committed.
	if _, e = s.PublicationOperation(ctx, author, operation); e == nil {
		t.Fatal("author read another account's receipt")
	} else {
		reviewCode(t, e, "FORBIDDEN")
	}
	found, e := s.PublicationOperation(ctx, owner, operation)
	if e != nil {
		t.Fatal(e)
	}
	if str(found, "releaseId") != str(queued, "releaseId") || get(found, "resolved") != true {
		t.Fatal(found)
	}
	// Reading re-authorizes, so a session that lost its account cannot use an
	// operation id it already learned.
	if _, e = s.DB.Exec(ctx, "UPDATE account_profiles SET role='author',status='disabled' WHERE account_id=?", owner.AccountID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.PublicationOperation(ctx, owner, operation); e == nil {
		t.Fatal("disabled account read a receipt")
	}
}

func TestPublicationReceiptRollsBackWithTheRelease(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/receipt-rollback")
	s.DB.Exec(ctx, "DROP TABLE release_operations")
	if _, e := s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(database.MustID(), c.ID, 1, "")); e == nil {
		t.Fatal("publish succeeded without a receipt table")
	}
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM releases")
	if e != nil || row.Int("n") != 0 {
		t.Fatal("release survived a failed receipt write", row, e)
	}
}

func TestReleasePageBatchesReadsAndFindsUnfinishedWork(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/paged")
	ids := []string{}
	for i := 0; i < 30; i++ {
		queued, e := s.QueueAuthorizedPublication(ctx, owner, []string{"target"}, publicationInput(database.MustID(), c.ID, 1, ""))
		if e != nil {
			t.Fatal(e)
		}
		ids = append(ids, str(queued, "releaseId"))
	}
	for _, id := range ids[1:] {
		if _, e := s.DB.Exec(ctx, "UPDATE releases SET state='built' WHERE id=?", id); e != nil {
			t.Fatal(e)
		}
	}
	// The oldest release is the one an unfinished result would hide behind a long
	// history, so it is the one that must stay reachable.
	stale := ids[0]
	if _, e := s.DB.Exec(ctx, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,'target',1,'unknown')", database.MustID(), stale); e != nil {
		t.Fatal(e)
	}
	page, e := s.ReleasePageResult(ctx, owner, "25", "", false)
	if e != nil {
		t.Fatal(e)
	}
	if len(page.Items) != 25 || !page.HasMore || page.NextCursor == nil {
		t.Fatal(len(page.Items), page.HasMore, page.NextCursor)
	}
	// The list reads summaries only; a frozen bundle is never loaded here.
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM release_summaries")
	if e != nil || row.Int("n") != int64(len(ids)) {
		t.Fatal("missing release summary", row, e)
	}
	older, e := s.ReleasePageResult(ctx, owner, "25", fmt.Sprint(page.NextCursor), false)
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, item := range older.Items {
		if item.(map[string]any)["id"] == stale {
			found = true
		}
	}
	if !found {
		t.Fatal("the 31st release is unreachable")
	}
	attention, e := s.ReleasePageResult(ctx, owner, "25", "", true)
	if e != nil {
		t.Fatal(e)
	}
	if len(attention.Items) != 1 || attention.Items[0].(map[string]any)["id"] != stale {
		t.Fatal("attention view did not isolate the unfinished release", attention.Items)
	}
	detail, e := s.ReleaseDetail(ctx, owner, stale)
	if e != nil {
		t.Fatal(e)
	}
	if detail.(map[string]any)["id"] != stale {
		t.Fatal(detail)
	}
	if _, e = s.ReleaseDetail(ctx, owner, database.MustID()); e == nil {
		t.Fatal("missing release detail was accepted")
	}
	// An unusable cursor is rejected rather than silently restarting.
	if _, e = s.ReleasePageResult(ctx, owner, "0", "", false); e == nil {
		t.Fatal("zero page size was accepted")
	} else {
		reviewCode(t, e, "PAGE_INVALID")
	}
	if _, e = s.ReleasePageResult(ctx, owner, "25", "-1", false); e == nil {
		t.Fatal("negative cursor was accepted")
	}
}

func TestWithdrawalUsesTheReferenceIndex(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/indexed-withdrawal")
	if _, e := s.QueueAuthorizedRelease(ctx, owner, []Selection{{ID: c.ID, Revision: 1}}, []string{"target"}, ""); e != nil {
		t.Fatal(e)
	}
	unrelated := saved(t, s, "/unrelated")
	if _, e := s.QueueAuthorizedRelease(ctx, owner, []Selection{{ID: unrelated.ID, Revision: 1}}, []string{"target"}, ""); e != nil {
		t.Fatal(e)
	}
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM release_content_refs WHERE content_id=?", unrelated.ID)
	if e != nil || row.Int("n") != 1 {
		t.Fatal("unrelated content is not indexed exactly once", row, e)
	}
	// A release that predates the index is still located, by bundle fallback.
	row, e = s.DB.One(ctx, "SELECT id FROM releases ORDER BY generation DESC LIMIT 1")
	if e != nil {
		t.Fatal(e)
	}
	legacy := row.String("id")
	if _, e = s.DB.Exec(ctx, "DELETE FROM release_content_refs WHERE release_id=?", legacy); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "DELETE FROM release_comment_refs WHERE release_id=?", legacy); e != nil {
		t.Fatal(e)
	}
	if e = s.Invalidate(ctx, "content", unrelated.ID); e != nil {
		t.Fatal(e)
	}
	row, e = s.DB.One(ctx, "SELECT revoked FROM releases WHERE id=?", legacy)
	if e != nil || !row.Bool("revoked") {
		t.Fatal("legacy release was not revoked", row, e)
	}
	row, e = s.DB.One(ctx, "SELECT count(*) n FROM withdrawals WHERE kind='content' AND entity_id=?", unrelated.ID)
	if e != nil || row.Int("n") != 1 {
		t.Fatal(row, e)
	}
}

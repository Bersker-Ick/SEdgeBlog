package publishing

import (
	"context"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"testing"
)

func TestRetryReleaseRetainsUnknownAndRollsBackRejectedReset(t *testing.T) {
	s, owner, _, _ := reviewFixture(t)
	ctx := context.Background()
	c := saved(t, s, "/retry")
	result, e := s.QueueAuthorizedRelease(ctx, owner, []Selection{{ID: c.ID, Revision: 1}}, []string{"target"}, "")
	if e != nil {
		t.Fatal(e)
	}
	id := str(result, "releaseId")
	original, _ := s.DB.One(ctx, "SELECT grant_id FROM release_review_links WHERE release_id=?", id)
	d := database.MustID()
	if _, e = s.DB.Exec(ctx, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,1,'unknown')", d, id, "target"); e != nil {
		t.Fatal(e)
	}
	e = s.RetryRelease(ctx, owner, id, []string{"target"}, "", nil)
	reviewCode(t, e, "DEPLOYMENT_UNKNOWN")
	if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='failed' WHERE id=?", d); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE releases SET state='failed' WHERE id=?", id); e != nil {
		t.Fatal(e)
	}
	e = s.RetryRelease(ctx, owner, id, []string{"target"}, "", func(context.Context, string) error { return errors.New("build still running") })
	if e == nil {
		t.Fatal("pending build reset accepted")
	}
	after, _ := s.DB.One(ctx, "SELECT grant_id FROM release_review_links WHERE release_id=?", id)
	if after.String("grant_id") != original.String("grant_id") {
		t.Fatal("rejected retry replaced grant")
	}
	if e = s.RetryRelease(ctx, owner, id, []string{"target"}, "", func(context.Context, string) error { return nil }); e != nil {
		t.Fatal(e)
	}
	row, _ := s.DB.One(ctx, "SELECT state FROM releases WHERE id=?", id)
	if row.String("state") != "queued" {
		t.Fatal(row)
	}
	row, _ = s.DB.One(ctx, "SELECT state FROM deployments WHERE id=?", d)
	if row.String("state") != "queued" {
		t.Fatal(row)
	}
	if e = s.ValidateReleaseGrant(ctx, id); e != nil {
		t.Fatal(e)
	}
}

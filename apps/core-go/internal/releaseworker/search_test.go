package releaseworker

import (
	"context"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
)

// seedReleaseWithDeployments creates one release and its deployment rows so the
// "all targets succeeded" check can be exercised without a real upload.
func seedReleaseWithDeployments(t *testing.T, db *database.Store, releaseID string, generation int, states ...string) {
	t.Helper()
	exec(t, db, "INSERT INTO releases(id,generation,bundle,created_at,state,targets) VALUES(?,?,?,?,'built','[]')",
		releaseID, generation, `{"settings":{"siteUrl":"https://blog.example.com"}}`, database.Now())
	for i, state := range states {
		exec(t, db, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,?)",
			releaseID+"-d"+string(rune('a'+i)), releaseID, "target-"+string(rune('a'+i)), 1, state)
	}
}

func TestAfterReleaseSucceededFiresOnlyWhenEveryTargetLanded(t *testing.T) {
	s, _, _ := fixture(t)
	calls := 0
	s.AfterReleaseSucceeded = func(context.Context, string) error {
		calls++
		return nil
	}
	ctx := context.Background()
	seedReleaseWithDeployments(t, s.DB, "r1", 1, "uploading", "uploading")

	s.recordDeploymentResult(ctx, "r1-da", "r1", providers.Result{State: "succeeded"})
	if calls != 0 {
		t.Fatalf("must wait for every target, fired %d times", calls)
	}
	s.recordDeploymentResult(ctx, "r1-db", "r1", providers.Result{State: "succeeded"})
	if calls != 1 {
		t.Fatalf("want one notification, got %d", calls)
	}
}

func TestAfterReleaseSucceededIgnoresFailedOrSuperseded(t *testing.T) {
	s, _, _ := fixture(t)
	calls := 0
	s.AfterReleaseSucceeded = func(context.Context, string) error {
		calls++
		return nil
	}
	ctx := context.Background()
	seedReleaseWithDeployments(t, s.DB, "r2", 2, "uploading", "uploading")
	s.recordDeploymentResult(ctx, "r2-da", "r2", providers.Result{State: "succeeded"})
	s.recordDeploymentResult(ctx, "r2-db", "r2", providers.Result{State: "failed"})
	if calls != 0 {
		t.Fatalf("a failed target must not notify, fired %d times", calls)
	}

	seedReleaseWithDeployments(t, s.DB, "r3", 3, "uploading", "superseded")
	s.recordDeploymentResult(ctx, "r3-da", "r3", providers.Result{State: "succeeded"})
	if calls != 0 {
		t.Fatalf("superseded is not success, fired %d times", calls)
	}
}

func TestAfterReleaseSucceededSwallowsHookErrors(t *testing.T) {
	s, _, _ := fixture(t)
	s.AfterReleaseSucceeded = func(context.Context, string) error {
		return context.DeadlineExceeded
	}
	ctx := context.Background()
	seedReleaseWithDeployments(t, s.DB, "r4", 4, "uploading")
	if err := s.recordDeploymentResult(ctx, "r4-da", "r4", providers.Result{State: "succeeded"}); err != nil {
		t.Fatalf("push errors must not fail the deployment: %v", err)
	}
	row, err := s.DB.One(ctx, "SELECT state FROM deployments WHERE id='r4-da'")
	if err != nil || row.String("state") != "succeeded" {
		t.Fatalf("deployment should stay succeeded: %+v %v", row, err)
	}
}

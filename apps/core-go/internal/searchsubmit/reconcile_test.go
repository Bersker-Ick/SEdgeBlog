package searchsubmit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func seedDeployment(t *testing.T, store *database.Store, releaseID, target, state string, generation int64) {
	t.Helper()
	if _, err := store.Exec(context.Background(),
		"INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,?)",
		releaseID+"-"+target, releaseID, target, generation, state); err != nil {
		t.Fatal(err)
	}
}

func seedReleaseAt(t *testing.T, store *database.Store, id string, generation int64, createdAt, bundle string) {
	t.Helper()
	if _, err := store.Exec(context.Background(),
		"INSERT INTO releases(id,generation,bundle,created_at,state,targets) VALUES(?,?,?,?,'built','[]')",
		id, generation, bundle, createdAt); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, store *database.Store, releaseID string) int {
	t.Helper()
	row, err := store.One(context.Background(), "SELECT count(*) n FROM search_submissions WHERE release_id=?", releaseID)
	if err != nil {
		t.Fatal(err)
	}
	return int(row.Int("n"))
}

func newService(t *testing.T) (*Service, *database.Store) {
	t.Helper()
	svc, store, _ := testService(t)
	return svc, store
}

// The enqueue hook runs after the deployment transaction commits. If the
// process dies in between, this sweep is the only thing that notices.
func TestReconcileEnqueuesDeployedReleaseWithoutRows(t *testing.T) {
	svc, store := newService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	seedDeployment(t, store, "r1", "primary", "succeeded", 1)

	worked, err := svc.Reconcile(context.Background())
	if err != nil || !worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	if n := countRows(t, store, "r1"); n != 1 {
		t.Fatalf("rows=%d want 1", n)
	}
	row, _ := store.One(context.Background(), "SELECT state,urls FROM search_submissions WHERE release_id='r1'")
	if row.String("state") != "queued" || row.String("urls") == "[]" {
		t.Fatalf("row=%v", row)
	}
}

// A failed or superseded target keeps blocking: the site never carried that
// release in full, so there is nothing to announce.
func TestReconcileSkipsReleasesThatDidNotFullyDeploy(t *testing.T) {
	svc, store := newService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	bundle := releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1})
	seedRelease(t, store, "failed", 1, bundle)
	seedDeployment(t, store, "failed", "primary", "succeeded", 1)
	seedDeployment(t, store, "failed", "backup", "failed", 1)
	seedRelease(t, store, "superseded", 2, bundle)
	seedDeployment(t, store, "superseded", "primary", "superseded", 2)
	seedRelease(t, store, "blocked", 3, bundle)
	seedDeployment(t, store, "blocked", "primary", "blocked", 3)
	// A built-but-never-deployed release has no deployment rows at all.
	seedRelease(t, store, "queued-only", 4, bundle)

	worked, err := svc.Reconcile(context.Background())
	if err != nil || worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	for _, id := range []string{"failed", "superseded", "blocked", "queued-only"} {
		if n := countRows(t, store, id); n != 0 {
			t.Fatalf("%s got %d rows", id, n)
		}
	}
}

func TestReconcileSkipsReleasesThatAlreadyHaveRows(t *testing.T) {
	svc, store := newService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	seedDeployment(t, store, "r1", "primary", "succeeded", 1)
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	before := countRows(t, store, "r1")

	worked, err := svc.Reconcile(context.Background())
	if err != nil || worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	if after := countRows(t, store, "r1"); after != before {
		t.Fatalf("rows went %d -> %d", before, after)
	}
}

// Old history must not be replayed when someone flips the switch on. Only the
// recent window is considered.
func TestReconcileIgnoresReleasesOutsideTheWindow(t *testing.T) {
	svc, store := newService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	old := time.Now().Add(-reconcileWindow - 24*time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	seedReleaseAt(t, store, "old", 1, old, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	seedDeployment(t, store, "old", "primary", "succeeded", 1)

	worked, err := svc.Reconcile(context.Background())
	if err != nil || worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	if n := countRows(t, store, "old"); n != 0 {
		t.Fatalf("old release got %d rows", n)
	}
}

func TestReconcileHonoursInterval(t *testing.T) {
	svc, store := newService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	seedDeployment(t, store, "r1", "primary", "succeeded", 1)

	if worked, err := svc.Reconcile(context.Background()); err != nil || !worked {
		t.Fatalf("first pass worked=%v err=%v", worked, err)
	}
	seedRelease(t, store, "r2", 2, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}, bundleContent{ID: "b", Path: "/b", Revision: 1}))
	seedDeployment(t, store, "r2", "primary", "succeeded", 2)

	if worked, err := svc.Reconcile(context.Background()); err != nil || worked {
		t.Fatalf("second pass must wait: worked=%v err=%v", worked, err)
	}
	if n := countRows(t, store, "r2"); n != 0 {
		t.Fatalf("r2 got %d rows inside the interval", n)
	}
}

func TestReconcileStopsWhenPushingIsOff(t *testing.T) {
	svc, store := newService(t)
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	seedDeployment(t, store, "r1", "primary", "succeeded", 1)

	worked, err := svc.Reconcile(context.Background())
	if err != nil || worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	if n := countRows(t, store, "r1"); n != 0 {
		t.Fatalf("rows=%d with the feature off", n)
	}
}

// A rebuild with no content delta produces no row by design. Remembering it
// keeps an idle daemon from re-parsing both bundles every five minutes.
func TestReconcileDoesNotReparseEmptyDeltas(t *testing.T) {
	svc, store := newService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	same := bundleContent{ID: "a", Path: "/a", Revision: 1}
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", same))
	seedDeployment(t, store, "r1", "primary", "succeeded", 1)
	seedRelease(t, store, "r2", 2, releaseBundle("https://blog.example.com", same))
	seedDeployment(t, store, "r2", "primary", "succeeded", 2)

	// r1 is the first release, so its delta is the whole site; r2 is identical.
	if worked, err := svc.Reconcile(context.Background()); err != nil || !worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	if n := countRows(t, store, "r2"); n != 0 {
		t.Fatalf("r2 should have no delta, got %d rows", n)
	}
	if !svc.seen("r2") {
		t.Fatal("r2 must be remembered, otherwise every pass re-parses two bundles")
	}
	svc.reconcileMu.Lock()
	svc.lastReconcile = time.Time{}
	svc.reconcileMu.Unlock()
	if worked, err := svc.Reconcile(context.Background()); err != nil || worked {
		t.Fatalf("second pass re-inspected r2: worked=%v err=%v", worked, err)
	}
}

func TestRememberIsBounded(t *testing.T) {
	svc := &Service{}
	for i := 0; i < reconcileMemory+10; i++ {
		svc.remember(fmt.Sprintf("release-%d", i))
	}
	if len(svc.reconciled) > reconcileMemory {
		t.Fatalf("memory grew to %d", len(svc.reconciled))
	}
}

// A second sweep after the interval is how the crash window gets closed in
// practice: the row only appears on the next pass.
func TestReconcileRecoversAfterTheInterval(t *testing.T) {
	svc, store := newService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	seedDeployment(t, store, "r1", "primary", "succeeded", 1)

	if _, err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	seedRelease(t, store, "r2", 2, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}, bundleContent{ID: "b", Path: "/b", Revision: 1}))
	seedDeployment(t, store, "r2", "primary", "succeeded", 2)
	svc.reconcileMu.Lock()
	svc.lastReconcile = time.Now().Add(-reconcileInterval - time.Second)
	svc.reconcileMu.Unlock()

	if worked, err := svc.Reconcile(context.Background()); err != nil || !worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	if n := countRows(t, store, "r2"); n != 1 {
		t.Fatalf("r2 rows=%d want 1", n)
	}
}

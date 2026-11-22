package content

import (
	"context"
	"testing"
)

// The old site only exported totals. They are added on top of the counted rows
// rather than turned into fake view records, so a rebuild never double counts
// and --clear restores the pre-migration numbers exactly.
func TestSnapshotAddsLegacyBaseline(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	id := subject(t, s, "/baseline", nil)

	before, e := s.Snapshot(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	if before.Views != 0 || before.Likes != 0 {
		t.Fatalf("fresh snapshot = %d/%d", before.Views, before.Likes)
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO legacy_stats(subject_id,views,likes,updated_at) VALUES(?,?,?,?)",
		id, 1190, 12, "2026-11-23T00:00:00.000Z"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO views(subject_id,actor,day) VALUES(?,'a','2026-11-23'),(?,'b','2026-11-23')", id, id); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO reactions(subject_id,actor,liked,sequence) VALUES(?,'a',1,1),(?,'b',0,1)", id, id); e != nil {
		t.Fatal(e)
	}
	after, e := s.Snapshot(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	if after.Views != 1192 || after.Likes != 13 {
		t.Fatalf("views=%d likes=%d want 1192/13", after.Views, after.Likes)
	}
}

// A subject without a baseline row must not gain a phantom zero row or change
// behaviour: the left join is optional.
func TestSnapshotWithoutBaselineRow(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	id := subject(t, s, "/no-baseline", nil)
	snapshot, e := s.Snapshot(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	if snapshot.Views != 0 || snapshot.Likes != 0 {
		t.Fatalf("views=%d likes=%d", snapshot.Views, snapshot.Likes)
	}
}

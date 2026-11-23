package operations

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func statsFixture(t *testing.T) (StatsOptions, []string, string) {
	t.Helper()
	s, _ := fixture(t)
	ids := make([]string, 0, 2)
	for _, path := range []string{"/a", "/b"} {
		id, e := database.NewID()
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.DB.Exec(context.Background(), `INSERT INTO contents(id,path,revision,selected_revision,withdrawn,updated_at)
VALUES(?,?,1,1,0,?)`, id, path, database.Now()); e != nil {
			t.Fatal(e)
		}
		ids = append(ids, id)
	}
	root := t.TempDir()
	return StatsOptions{DB: s.DB, ReportPath: filepath.Join(root, "stats-report.json")}, ids, root
}

func writeStats(t *testing.T, path string, subjects ...map[string]any) {
	t.Helper()
	payload := map[string]any{"source": "synthetic", "subjects": subjects}
	encoded, e := json.Marshal(payload)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, encoded, 0o600); e != nil {
		t.Fatal(e)
	}
}

func statsRows(t *testing.T, db *database.Store) (int, int64, int64) {
	t.Helper()
	row, e := db.One(context.Background(), "SELECT count(*) n, COALESCE(SUM(views),0) v, COALESCE(SUM(likes),0) l FROM legacy_stats")
	if e != nil {
		t.Fatal(e)
	}
	return int(row.Int("n")), row.Int("v"), row.Int("l")
}

func TestImportStatsDryRunWritesNothing(t *testing.T) {
	options, ids, root := statsFixture(t)
	file := filepath.Join(root, "stats.json")
	unknown := "00000000-0000-4000-8000-000000000000"
	writeStats(t, file,
		map[string]any{"id": ids[0], "views": 1190, "likes": 12},
		map[string]any{"id": unknown, "views": 3, "likes": 0},
	)
	options.FilePath = file
	report, err := ImportStats(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if report.Mode != "dry-run" || report.Totals.Subjects != 2 || report.Totals.Written != 0 {
		t.Fatalf("report=%+v", report)
	}
	if report.Records[0].Status != "ready" || report.Records[1].Status != "unknown-subject" {
		t.Fatalf("records=%+v", report.Records)
	}
	if n, _, _ := statsRows(t, options.DB); n != 0 {
		t.Fatalf("dry run wrote %d rows", n)
	}
	if _, e := os.Stat(options.ReportPath); e != nil {
		t.Fatalf("report file: %v", e)
	}
}

func TestImportStatsApplyIsIdempotentAndClearRemoves(t *testing.T) {
	options, ids, root := statsFixture(t)
	file := filepath.Join(root, "stats.json")
	writeStats(t, file,
		map[string]any{"id": ids[0], "views": 1190, "likes": 12},
		map[string]any{"id": ids[1], "views": 42, "likes": 1},
	)
	options.FilePath = file
	options.Apply = true
	for i := 0; i < 2; i++ {
		report, err := ImportStats(context.Background(), options)
		if err != nil {
			t.Fatal(err)
		}
		if report.Totals.Written != 2 {
			t.Fatalf("pass %d wrote %d", i, report.Totals.Written)
		}
	}
	n, views, likes := statsRows(t, options.DB)
	if n != 2 || views != 1232 || likes != 13 {
		t.Fatalf("rows=%d views=%d likes=%d", n, views, likes)
	}

	// The undo path is explicit and also dry-runs first.
	clearOnly := options
	clearOnly.FilePath = ""
	clearOnly.Apply = false
	clearOnly.Clear = true
	report, err := ImportStats(context.Background(), clearOnly)
	if err != nil || report.Cleared != 2 {
		t.Fatalf("dry clear=%+v %v", report, err)
	}
	if n, _, _ := statsRows(t, options.DB); n != 2 {
		t.Fatal("dry clear removed rows")
	}
	clearOnly.Apply = true
	report, err = ImportStats(context.Background(), clearOnly)
	if err != nil || report.Cleared != 2 {
		t.Fatalf("clear=%+v %v", report, err)
	}
	if n, _, _ := statsRows(t, options.DB); n != 0 {
		t.Fatalf("rows after clear=%d", n)
	}
}

// --clear together with --file replaces the baseline in one transaction.
func TestImportStatsClearAndImportReplaces(t *testing.T) {
	options, ids, root := statsFixture(t)
	file := filepath.Join(root, "stats.json")
	writeStats(t, file, map[string]any{"id": ids[0], "views": 5, "likes": 0})
	options.FilePath = file
	options.Apply = true
	if _, err := ImportStats(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	writeStats(t, file, map[string]any{"id": ids[1], "views": 7, "likes": 2})
	options.Clear = true
	report, err := ImportStats(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if report.Cleared != 1 {
		t.Fatalf("cleared=%d want 1", report.Cleared)
	}
	if n, views, _ := statsRows(t, options.DB); n != 1 || views != 7 {
		t.Fatalf("rows=%d views=%d", n, views)
	}
}

func TestImportStatsRejectsMalformedFiles(t *testing.T) {
	options, ids, root := statsFixture(t)
	file := filepath.Join(root, "bad.json")
	write := func(text string) {
		t.Helper()
		if e := os.WriteFile(file, []byte(text), 0o600); e != nil {
			t.Fatal(e)
		}
	}
	// A misspelled field would otherwise write zero and erase a real number.
	write(`{"source":"x","subjects":[{"id":"` + ids[0] + `","view":10}]}`)
	if _, err := ImportStats(context.Background(), StatsOptions{DB: options.DB, FilePath: file, ReportPath: options.ReportPath}); err == nil {
		t.Fatal("unknown field accepted")
	}
	write(`{"subjects":[{"id":"` + ids[0] + `","views":-1}]}`)
	if _, err := ImportStats(context.Background(), StatsOptions{DB: options.DB, FilePath: file, ReportPath: options.ReportPath}); err == nil {
		t.Fatal("negative count accepted")
	}
	write(`{"subjects":[{"id":"` + ids[0] + `","views":1},{"id":"` + ids[0] + `","views":2}]}`)
	if _, err := ImportStats(context.Background(), StatsOptions{DB: options.DB, FilePath: file, ReportPath: options.ReportPath}); err == nil {
		t.Fatal("duplicate id accepted")
	}
	write(`{"subjects":[{"id":"not-a-uuid","views":1}]}`)
	if _, err := ImportStats(context.Background(), StatsOptions{DB: options.DB, FilePath: file, ReportPath: options.ReportPath}); err == nil {
		t.Fatal("bad id accepted")
	}
	write(`{"subjects":[]}`)
	report, err := ImportStats(context.Background(), StatsOptions{DB: options.DB, FilePath: file, ReportPath: options.ReportPath})
	if err != nil || report.Totals.Subjects != 0 {
		t.Fatalf("empty file=%+v %v", report, err)
	}
	if n, _, _ := statsRows(t, options.DB); n != 0 {
		t.Fatal("malformed input wrote rows")
	}
}

func TestImportStatsRequiresSomethingToDo(t *testing.T) {
	options, _, _ := statsFixture(t)
	options.ReportPath = filepath.Join(t.TempDir(), "r.json")
	if _, err := ImportStats(context.Background(), options); err == nil {
		t.Fatal("missing --file and --clear accepted")
	}
}

// Dry run must not create a database: that is the one guarantee operators rely
// on when they point it at a path that does not exist yet.
// A wrong --db must fail loudly in both modes: creating an empty database and
// reporting "written 0" would look like the counts were imported.
func TestImportStatsApplyNeedsAnExistingDatabase(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "stats.json")
	writeStats(t, file, map[string]any{"id": "00000000-0000-4000-8000-000000000000", "views": 1})
	path := filepath.Join(root, "absent.sqlite")
	_, err := ImportStats(context.Background(), StatsOptions{FilePath: file, DBPath: path, ReportPath: filepath.Join(root, "r.json"), Apply: true})
	if err == nil {
		t.Fatal("apply accepted a missing database")
	}
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("apply created the database")
	}
}

func TestImportStatsDryRunNeedsAnExistingDatabase(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "stats.json")
	writeStats(t, file, map[string]any{"id": "00000000-0000-4000-8000-000000000000", "views": 1})
	path := filepath.Join(root, "absent.sqlite")
	_, err := ImportStats(context.Background(), StatsOptions{FilePath: file, DBPath: path, ReportPath: filepath.Join(root, "r.json")})
	if err == nil {
		t.Fatal("dry run accepted a missing database")
	}
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("dry run created the database")
	}
}

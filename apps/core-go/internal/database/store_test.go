package database

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, e := Open(filepath.Join(t.TempDir(), "blog.sqlite"), Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func TestBootstrapAndReopen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "blog.sqlite")
	s, e := Open(p, Options{})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	row, e := s.One(ctx, "SELECT count(*) AS n FROM sqlite_master WHERE type='table'")
	if e != nil || row.Int("n") < 100 {
		t.Fatalf("schema incomplete %v %v", row, e)
	}
	row, e = s.One(ctx, "SELECT count(*) AS n FROM storage_policies")
	if e != nil || row.Int("n") != 0 {
		t.Fatal("new install seeded another account's storage")
	}
	if _, e = s.Exec(ctx, "INSERT INTO admins VALUES(?,?)", "synthetic", "test-only"); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(p, Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	row, e = s.One(ctx, "SELECT username FROM admins")
	if e != nil || row.String("username") != "synthetic" {
		t.Fatalf("reopen lost writes %v %v", row, e)
	}
}
func TestNestedSavepointDoesNotDeadlockOrLoseOuterWrite(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	e := s.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Exec(ctx, "INSERT INTO admins VALUES('outer','hash')"); e != nil {
			return e
		}
		err := s.Tx(ctx, func(ctx context.Context) error {
			if _, e := s.Exec(ctx, "INSERT INTO admins VALUES('inner','hash')"); e != nil {
				return e
			}
			return errors.New("rollback inner")
		})
		if err == nil {
			return errors.New("expected inner failure")
		}
		row, e := s.One(ctx, "SELECT count(*) n FROM admins")
		if e != nil {
			return e
		}
		if row.Int("n") != 1 {
			return errors.New("savepoint leaked inner write")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	row, e := s.One(ctx, "SELECT username FROM admins")
	if e != nil || row.String("username") != "outer" {
		t.Fatal(row, e)
	}
}
func TestOuterRollbackIncludesNestedSuccess(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	e := s.Tx(ctx, func(ctx context.Context) error {
		if e := s.Tx(ctx, func(ctx context.Context) error {
			_, e := s.Exec(ctx, "INSERT INTO admins VALUES('nested','hash')")
			return e
		}); e != nil {
			return e
		}
		return errors.New("rollback outer")
	})
	if e == nil {
		t.Fatal("expected failure")
	}
	r, e := s.One(ctx, "SELECT count(*) n FROM admins")
	if e != nil || r.Int("n") != 0 {
		t.Fatal(r, e)
	}
}
func TestEveryConnectionPragmasAndReadOnly(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	c1, e := s.Read.Conn(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer c1.Close()
	c2, e := s.Read.Conn(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer c2.Close()
	for _, c := range []interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}{c1, c2} {
		for key, want := range map[string]int{"foreign_keys": 1, "synchronous": 2, "busy_timeout": 5000, "query_only": 1} {
			var n int
			if e := c.QueryRowContext(ctx, "PRAGMA "+key).Scan(&n); e != nil || n != want {
				t.Fatalf("%s=%d: %v", key, n, e)
			}
		}
	}
	if _, e := c1.ExecContext(ctx, "INSERT INTO admins VALUES('bad','hash')"); e == nil {
		t.Fatal("read pool accepted write")
	}
}

func TestIndependentInstancesNeverReuseSeedSecrets(t *testing.T) {
	a, b := testStore(t), testStore(t)
	ctx := context.Background()
	for _, spec := range []struct {
		table   string
		columns []string
	}{
		{"analytics_state", []string{"site_id", "epoch", "secret"}},
		{"ops_settings", []string{"instance_id"}},
	} {
		ar, e := a.One(ctx, "SELECT * FROM "+spec.table)
		if e != nil {
			t.Fatal(e)
		}
		br, e := b.One(ctx, "SELECT * FROM "+spec.table)
		if e != nil {
			t.Fatal(e)
		}
		for _, column := range spec.columns {
			if ar.String(column) == "" || ar.String(column) == br.String(column) {
				t.Fatalf("reused %s.%s", spec.table, column)
			}
		}
	}
}
func TestRejectDriftedExistingSchema(t *testing.T) {
	p := filepath.Join(t.TempDir(), "blog.sqlite")
	s, e := Open(p, Options{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Exec(context.Background(), "ALTER TABLE revisions RENAME COLUMN value TO wrong_value"); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(p, Options{})
	if e == nil {
		s.Close()
		t.Fatal("accepted incompatible revisions table")
	}
}

func TestScanPolicyFreshOffExistingOnAndPersistedChoiceWins(t *testing.T) {
	ctx := context.Background()
	fresh := testStore(t)
	row, e := fresh.One(ctx, "SELECT enabled FROM scan_policy_revisions WHERE revision=(SELECT revision FROM scan_policy_state WHERE id=1)")
	if e != nil || row.Bool("enabled") {
		t.Fatal("new instance scanning is not off")
	}
	p := filepath.Join(t.TempDir(), "node.sqlite")
	raw, e := sql.Open("sqlite3", p)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = raw.Exec(schemaSQL); e != nil {
		t.Fatal(e)
	}
	raw.Close()
	migrated, e := Open(p, Options{})
	if e != nil {
		t.Fatal(e)
	}
	row, e = migrated.One(ctx, "SELECT enabled FROM scan_policy_revisions WHERE revision=1")
	if e != nil || !row.Bool("enabled") {
		t.Fatal("existing Node scanning silently disabled")
	}
	if e = migrated.Tx(ctx, func(ctx context.Context) error {
		if _, e := migrated.Exec(ctx, "INSERT INTO scan_policy_revisions VALUES(2,0,NULL,?)", Now()); e != nil {
			return e
		}
		_, e := migrated.Exec(ctx, "UPDATE scan_policy_state SET revision=2 WHERE id=1")
		return e
	}); e != nil {
		t.Fatal(e)
	}
	migrated.Close()
	migrated, e = Open(p, Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer migrated.Close()
	row, e = migrated.One(ctx, "SELECT enabled FROM scan_policy_revisions WHERE revision=(SELECT revision FROM scan_policy_state WHERE id=1)")
	if e != nil || row.Bool("enabled") {
		t.Fatal("restart reset explicit policy")
	}
}

func TestOptionalTelemetryDoesNotWaitBehindBusinessWriter(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- s.Tx(ctx, func(context.Context) error { close(held); <-release; return nil }) }()
	<-held
	called := false
	start := time.Now()
	e := s.TryTx(ctx, func(context.Context) error { called = true; return nil })
	elapsed := time.Since(start)
	close(release)
	if !errors.Is(e, ErrWriterBusy) || called || elapsed > 100*time.Millisecond {
		t.Fatalf("telemetry waited or ran: %v %v %s", e, called, elapsed)
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if e = s.TryTx(ctx, func(ctx context.Context) error {
		r, e := s.One(ctx, "PRAGMA busy_timeout")
		if e != nil {
			return e
		}
		if r.Int("timeout") != 0 {
			return errors.New("telemetry waited on SQLite")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	var timeout int
	if e = s.Write.QueryRow("PRAGMA busy_timeout").Scan(&timeout); e != nil || timeout != 5000 {
		t.Fatalf("writer timeout not restored %d %v", timeout, e)
	}
}

func TestNewIDIsRandomAndMustIDMatches(t *testing.T) {
	id, e := NewID()
	if e != nil {
		t.Fatal(e)
	}
	other, e := NewID()
	if e != nil {
		t.Fatal(e)
	}
	if id == other || len(id) != 36 || id[14] != '4' || (id[19] != '8' && id[19] != '9' && id[19] != 'a' && id[19] != 'b') {
		t.Fatal("unexpected identifier", id, other)
	}
	first, second := MustID(), MustID()
	if first == second {
		t.Fatal("identifiers repeated")
	}
}

package database

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestMaintenanceDrainsWholeOperationBeforeFreezingEveryWriter(t *testing.T) {
	db, e := Open(filepath.Join(t.TempDir(), "blog.sqlite"), Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if !db.Maintenance.Enter() {
		t.Fatal("initially closed")
	}
	db.Maintenance.Close()
	if db.Maintenance.Enter() {
		t.Fatal("admitted after close")
	}
	short, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if db.Maintenance.Wait(short) == nil {
		t.Fatal("drain ignored admitted work")
	}
	if _, e = db.Exec(context.Background(), "INSERT INTO audit VALUES('inflight','test',NULL,?)", Now()); e != nil {
		t.Fatal(e)
	}
	db.Maintenance.Leave()
	if e = db.Maintenance.Wait(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e = db.FreezeWrites(context.Background()); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(context.Background(), "DELETE FROM audit"); !errors.Is(e, ErrMaintenance) {
		t.Fatalf("unguarded Exec %v", e)
	}
	if e = db.Tx(context.Background(), func(context.Context) error { return nil }); !errors.Is(e, ErrMaintenance) {
		t.Fatalf("unguarded Tx %v", e)
	}
	if e = db.TryTx(context.Background(), func(context.Context) error { return nil }); !errors.Is(e, ErrMaintenance) {
		t.Fatalf("unguarded telemetry %v", e)
	}
	if r, e := db.One(context.Background(), "SELECT count(*) n FROM audit WHERE id='inflight'"); e != nil || r.Int("n") != 1 {
		t.Fatal("reads or in-flight commit lost", e)
	}
	db.Maintenance.Open()
	if _, e = db.Exec(context.Background(), "DELETE FROM audit WHERE id='inflight'"); e != nil {
		t.Fatal(e)
	}
}
func TestManagedOpenNeverInitializesOrMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blog.sqlite")
	if db, e := Open(path, Options{ExistingOnly: true, NoMigrate: true}); e == nil {
		db.Close()
		t.Fatal("initialized missing managed database")
	}
	db, e := Open(path, Options{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(context.Background(), "DELETE FROM go_schema_migrations WHERE version=?", LatestGoSchema); e != nil {
		t.Fatal(e)
	}
	db.Close()
	if db, e = Open(path, Options{ExistingOnly: true, NoMigrate: true}); e == nil {
		db.Close()
		t.Fatal("silently migrated managed database")
	}
}

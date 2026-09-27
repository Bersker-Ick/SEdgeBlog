package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
)

func TestUpdateCandidateMigratesOnlyExistingGenerationAndPreservesPrivateData(t *testing.T) {
	t.Setenv("SEDGE_UPDATE_WRITER_LOCK", "")
	path := filepath.Join(t.TempDir(), "candidate.sqlite")
	ctx := context.Background()
	db, e := database.Open(path, database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	if e = (&extensions.Service{DB: db}).Ensure(ctx); e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{
		"INSERT INTO admins VALUES('owner','private-password-hash')",
		"INSERT INTO sessions VALUES('private-session','owner','private-csrf','2030-01-01T00:00:00Z')",
		"INSERT INTO audit VALUES('audit-before','existing',NULL,'2026-01-01T00:00:00Z')",
		"DROP TABLE update_audit_links", "DROP TABLE theme_update_plans", "DROP TABLE theme_update_operations", "DROP TABLE theme_package_origins", "DROP TABLE update_grant_budget", "DELETE FROM go_schema_migrations WHERE version=12",
	} {
		if _, e = db.Exec(ctx, q); e != nil {
			t.Fatal(e)
		}
	}
	before, e := db.One(ctx, "SELECT * FROM sessions")
	if e != nil {
		t.Fatal(e)
	}
	db.Close()
	original, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var inspect bytes.Buffer
	if e = updateCandidateCommand("update-inspect", []string{"--db", path}, &inspect); e != nil {
		t.Fatal(e)
	}
	afterInspect, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(original, afterInspect) {
		t.Fatal("inspect changed database")
	}
	if _, e = os.Stat(path + ".core.lock"); !os.IsNotExist(e) {
		t.Fatal("read-only inspector created writer lock")
	}
	var output bytes.Buffer
	if e = updateCandidateCommand("update-candidate", []string{"--db", path}, &output); e != nil {
		t.Fatal(e)
	}
	var result map[string]any
	if e = json.Unmarshal(output.Bytes(), &result); e != nil {
		t.Fatal(e)
	}
	if result["schema"] != float64(database.LatestGoSchema) || result["valid"] != true {
		t.Fatal(result)
	}
	db, e = database.Open(path, database.Options{ExistingOnly: true, NoMigrate: true})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	after, e := db.One(ctx, "SELECT * FROM sessions")
	if e != nil {
		t.Fatal(e)
	}
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if !bytes.Equal(a, b) {
		t.Fatal("migration altered authentication")
	}
	row, e := db.One(ctx, "SELECT * FROM admins")
	if e != nil || row.String("password_hash") != "private-password-hash" {
		t.Fatal("owner changed")
	}
	row, e = db.One(ctx, "SELECT count(*) n FROM audit WHERE id='audit-before'")
	if e != nil || row.Int("n") != 1 {
		t.Fatal("audit lost")
	}
}

func TestRestoredUpdateAuthRevocationIsSeparateFromNormalUpgrade(t *testing.T) {
	t.Setenv("SEDGE_UPDATE_WRITER_LOCK", "")
	path := filepath.Join(t.TempDir(), "restored.sqlite")
	db, e := database.Open(path, database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{"INSERT INTO admins VALUES('owner','retained-password-hash')", "INSERT INTO sessions VALUES('session-before','owner','csrf-before','2030-01-01T00:00:00Z')"} {
		if _, e = db.Exec(t.Context(), q); e != nil {
			t.Fatal(e)
		}
	}
	db.Close()
	var output bytes.Buffer
	if e = updateCandidateCommand("update-revoke-restored-auth", []string{"--db", path}, &output); e != nil {
		t.Fatal(e)
	}
	db, e = database.Open(path, database.Options{ExistingOnly: true, NoMigrate: true})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	state, e := db.One(t.Context(), "SELECT restore_locked FROM security_state WHERE id=1")
	if e != nil || !state.Bool("restore_locked") {
		t.Fatal("restore not locked", e)
	}
	rows, e := db.Query(t.Context(), "SELECT * FROM sessions")
	if e != nil || len(rows) != 0 {
		t.Fatal("old sessions retained", e)
	}
	owner, e := db.One(t.Context(), "SELECT password_hash FROM admins WHERE username='owner'")
	if e != nil || owner.String("password_hash") != "retained-password-hash" {
		t.Fatal("password changed", e)
	}
}

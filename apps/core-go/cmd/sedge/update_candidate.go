package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
)

// A separate command deliberately avoids config.Load, security initialization,
// worker startup and every external transport. Only an existing candidate is migrated.
func updateCandidateCommand(command string, args []string, out io.Writer) error {
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	dbPath := f.String("db", "", "existing isolated candidate database")
	if e := f.Parse(args); e != nil {
		return e
	}
	if *dbPath == "" || f.NArg() != 0 {
		return errors.New("existing candidate database required")
	}
	absolute, e := filepath.Abs(*dbPath)
	if e != nil {
		return e
	}
	info, e := os.Lstat(absolute)
	if e != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("candidate database missing or unsafe")
	}
	if command == "update-candidate" || command == "update-revoke-restored-auth" {
		lock, e := instanceWriterLease()
		if e != nil {
			return e
		}
		if lock != nil {
			defer lock.Close()
		}
		perDB, e := os.OpenFile(absolute+".core.lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if e != nil {
			return e
		}
		defer perDB.Close()
		if syscall.Flock(int(perDB.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return errors.New("candidate has an active writer")
		}
	}
	u := url.URL{Scheme: "file", Path: absolute}
	q := u.Query()
	q.Set("mode", "ro")
	q.Set("_query_only", "true")
	u.RawQuery = q.Encode()
	r, e := sql.Open("sqlite3", u.String())
	if e != nil {
		return e
	}
	defer r.Close()
	r.SetMaxOpenConns(1)
	ctx := context.Background()
	var n int
	if e = r.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='go_schema_migrations'").Scan(&n); e != nil || n != 1 {
		return errors.New("candidate is not a versioned SEdgeBlog database")
	}
	if command == "update-revoke-restored-auth" {
		db, e := database.Open(absolute, database.Options{ExistingOnly: true, NoMigrate: true})
		if e != nil {
			return e
		}
		defer db.Close()
		auth, e := security.Register(http.NewServeMux(), db, security.Options{SkipInitialization: true})
		if e != nil {
			return e
		}
		if e = auth.ResetAfterRestore(ctx); e != nil {
			return e
		}
		if e = db.CheckSchema(ctx); e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(map[string]any{"revoked": true, "restoreLocked": true})
	}
	if command == "update-candidate" {
		db, e := database.Open(absolute, database.Options{ExistingOnly: true})
		if e != nil {
			return e
		}
		if e = (&extensions.Service{DB: db}).Ensure(ctx); e != nil {
			db.Close()
			return e
		}
		if e = db.CheckSchema(ctx); e != nil {
			db.Close()
			return e
		}
		if e = db.Close(); e != nil {
			return e
		}
	}
	if _, e = r.ExecContext(ctx, "BEGIN"); e != nil {
		return e
	}
	defer r.ExecContext(ctx, "ROLLBACK")
	db := &database.Store{Read: r, Write: r, Path: absolute}
	if e = db.CheckSchema(ctx); e != nil {
		return e
	}
	if e = db.ValidateUpdateData(ctx); e != nil {
		return e
	}
	rows, e := db.Query(ctx, "SELECT name,sql FROM sqlite_master WHERE type IN ('table','index','trigger') AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if e != nil {
		return e
	}
	encoded, _ := json.Marshal(rows)
	hash := sha256.Sum256(encoded)
	schema, e := db.One(ctx, "SELECT max(version) version FROM go_schema_migrations")
	if e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(map[string]any{"valid": true, "schema": schema.Int("version"), "version": version.Version, "releaseVersion": version.Version, "commit": version.Commit, "schemaFingerprint": hex.EncodeToString(hash[:]), "generation": os.Getenv("SEDGE_UPDATE_GENERATION")})
}
func instanceWriterLease() (*os.File, error) {
	path := os.Getenv("SEDGE_UPDATE_WRITER_LOCK")
	if path == "" {
		return nil, nil
	}
	f, e := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, errors.New("instance writer lease unavailable")
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, errors.New("another database generation owns the instance writer lease")
	}
	return f, nil
}

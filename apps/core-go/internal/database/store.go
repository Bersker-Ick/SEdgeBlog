// Package database owns the single writable SQLite connection and transaction
// context. Network work and executor waits must happen outside Tx callbacks.
package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mattn/go-sqlite3"
)

// These files are generated from the existing Node application in an isolated
// synthetic database by tools/migration. Never generate them from a live DB.
//
//go:embed schema.sql
var schemaSQL string

//go:embed seeds.json
var seedJSON []byte

//go:embed schema-model.json
var schemaModelJSON []byte

type Row map[string]any
type Options struct {
	ExistingOnly    bool
	NoMigrate       bool
	ReadConnections int
	CacheKiB        int
	BusyTimeout     time.Duration
}
type Store struct {
	Read, Write          *sql.DB
	Maintenance          WorkGate
	ExecutionMaintenance WorkGate
	Path                 string
	savepoint            atomic.Uint64
	writeGate            chan struct{}
	busyTimeout          time.Duration
}
type txKey struct{}
type txState struct {
	store *Store
	tx    *sql.Tx
}

// CheckSchema validates an existing database without creating tables or seeds.
// Offline installation inspection uses the same schema contract as normal open.
func (s *Store) CheckSchema(ctx context.Context) error { return s.checkSchema(ctx) }

func Now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// NewID returns a random v4 identifier. Request paths must propagate the error:
// a failed system randomness source must never continue as if an identity had
// been issued.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], nil
}

// MustID is reserved for start-up, seeding and tests, where an unavailable
// randomness source ends the process instead of serving a request.
func MustID() string {
	id, err := NewID()
	if err != nil {
		panic("database: system randomness unavailable: " + err.Error())
	}
	return id
}

func Open(path string, options Options) (*Store, error) {
	if options.ReadConnections == 0 {
		options.ReadConnections = 2
	}
	if options.ReadConnections < 1 || options.ReadConnections > 64 {
		return nil, errors.New("invalid SQLite read pool")
	}
	if options.CacheKiB == 0 {
		options.CacheKiB = 4096
	}
	if options.CacheKiB < 64 || options.CacheKiB > 262144 {
		return nil, errors.New("invalid SQLite cache budget")
	}
	if options.BusyTimeout == 0 {
		options.BusyTimeout = 5 * time.Second
	}
	if options.BusyTimeout < time.Millisecond || options.BusyTimeout > time.Minute {
		return nil, errors.New("invalid SQLite busy timeout")
	}
	if path == "" {
		return nil, errors.New("database path required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, err
	}
	if info, e := os.Lstat(abs); e == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return nil, errors.New("database must be a regular file")
	}
	u := FileURL(abs)
	q := u.Query()
	q.Set("_journal_mode", "WAL")
	q.Set("_synchronous", "FULL")
	q.Set("_foreign_keys", "on")
	q.Set("_busy_timeout", fmt.Sprint(options.BusyTimeout.Milliseconds()))
	q.Set("_cache_size", fmt.Sprint(-options.CacheKiB))
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	w, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	s := &Store{Write: w, Path: abs, writeGate: make(chan struct{}, 1), busyTimeout: options.BusyTimeout}
	failed := true
	defer func() {
		if failed {
			s.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err = w.PingContext(ctx); err != nil {
		return nil, err
	}
	var version string
	if err = w.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version); err != nil {
		return nil, err
	}
	var major, minor, patch int
	fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch)
	if major < 3 || (major == 3 && (minor < 51 || (minor == 51 && patch < 3))) {
		return nil, fmt.Errorf("SQLite 3.51.3+ required, got %s", version)
	}
	var tables int
	if err = w.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
		return nil, err
	}
	if tables == 0 {
		if options.ExistingOnly {
			return nil, errors.New("existing managed database required")
		}
		if err = s.initialize(ctx); err != nil {
			return nil, err
		}
	}
	if err = s.checkSchema(ctx); err != nil {
		return nil, err
	}
	if options.NoMigrate {
		var version int
		if err = w.QueryRowContext(ctx, "SELECT COALESCE(max(version),0) FROM go_schema_migrations").Scan(&version); err != nil || version != LatestGoSchema {
			return nil, errors.New("managed database requires explicit candidate migration")
		}
	} else if err = s.migrateGo(ctx, tables == 0); err != nil {
		return nil, err
	}
	q.Set("_query_only", "true")
	u.RawQuery = q.Encode()
	r, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	r.SetMaxOpenConns(options.ReadConnections)
	r.SetMaxIdleConns(options.ReadConnections)
	s.Read = r
	if err = r.PingContext(ctx); err != nil {
		return nil, err
	}
	if err = os.Chmod(abs, 0600); err != nil {
		return nil, err
	}
	failed = false
	return s, nil
}

func (s *Store) initialize(ctx context.Context) error {
	return s.Tx(ctx, func(ctx context.Context) error {
		if _, err := s.Exec(ctx, schemaSQL); err != nil {
			return err
		}
		var seeds map[string][]Row
		if err := json.Unmarshal(seedJSON, &seeds); err != nil {
			return err
		}
		// Seeds have no foreign-key references to private data; insert in the
		// generated order is unnecessary for the default singleton records.
		for table, records := range seeds {
			for _, r := range records {
				for k := range r {
					if k == "created_at" || k == "updated_at" || k == "applied_at" {
						r[k] = Now()
					}
				}
				if table == "analytics_state" {
					site, e := NewID()
					if e != nil {
						return e
					}
					epoch, e := NewID()
					if e != nil {
						return e
					}
					r["site_id"], r["epoch"] = site, epoch
					var secret [32]byte
					if _, err := rand.Read(secret[:]); err != nil {
						return err
					}
					r["secret"] = hex.EncodeToString(secret[:])
				}
				if table == "ops_settings" {
					instance, e := NewID()
					if e != nil {
						return e
					}
					r["instance_id"] = instance
				}
				columns := make([]string, 0, len(r))
				values := make([]any, 0, len(r))
				marks := make([]string, 0, len(r))
				for k, v := range r {
					columns = append(columns, quote(k))
					values = append(values, v)
					marks = append(marks, "?")
				}
				if _, err := s.Exec(ctx, "INSERT INTO "+quote(table)+" ("+strings.Join(columns, ",")+") VALUES ("+strings.Join(marks, ",")+")", values...); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// FileURL 把本地路径编成 sqlite 驱动认可的 file: URI，所有打开数据库的入口都要
// 走这里。路径必须以 "/" 起头：Windows 下 `url.URL{Path:"C:\\a\\b"}` 会输出
// `file://C:%5Ca%5Cb`，驱动把 `C:` 当成 URI 的 authority 直接报
// invalid uri authority；补成 `file:///C:/a/b` 后 authority 为空、路径是
// `/C:/a/b`，驱动和 SQLite 在 Windows 与 POSIX 上都能正确打开。
func FileURL(path string) url.URL {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return url.URL{Scheme: "file", Path: p}
}

// checkSchema refuses unknown partial/old structures instead of running an
// incomplete CREATE IF NOT EXISTS migration over user data. Explicit supported
// upgrades are added here after their data transformations have been verified.
func (s *Store) checkSchema(ctx context.Context) error {
	var model struct {
		Tables []struct {
			Name        string
			Columns     []Row
			ForeignKeys []Row
			Indexes     []Row
		}
	}
	if err := json.Unmarshal(schemaModelJSON, &model); err != nil {
		return err
	}
	for _, table := range model.Tables {
		for _, spec := range []struct {
			pragma   string
			expected []Row
			keys     []string
		}{
			{"table_info", table.Columns, []string{"name", "type", "notnull", "dflt_value", "pk"}},
			{"foreign_key_list", table.ForeignKeys, []string{"id", "seq", "table", "from", "to", "on_update", "on_delete", "match"}},
			{"index_list", table.Indexes, []string{"name", "unique", "origin", "partial"}},
		} {
			actual, err := s.Query(ctx, "PRAGMA "+spec.pragma+"("+quote(table.Name)+")")
			if err != nil {
				return err
			}
			if len(actual) != len(spec.expected) {
				return fmt.Errorf("unsupported database schema: %s %s count", table.Name, spec.pragma)
			}
			for i, want := range spec.expected {
				got := actual[i]
				if spec.pragma == "index_list" {
					for _, candidate := range actual {
						if candidate.String("name") == want.String("name") {
							got = candidate
							break
						}
					}
				}
				for _, key := range spec.keys {
					// JSON golden numbers are float64; SQLite returns int64.
					if fmt.Sprint(got[key]) != fmt.Sprint(want[key]) {
						return fmt.Errorf("unsupported database schema: %s %s %s", table.Name, spec.pragma, key)
					}
				}
			}
		}
	}
	var check string
	if err := s.Write.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return errors.New("SQLite integrity check failed")
	}
	rows, err := s.Write.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("SQLite foreign key check failed")
	}
	return rows.Err()
}

func (s *Store) Close() error {
	var out error
	if s.Read != nil {
		out = s.Read.Close()
	}
	if s.Write != nil {
		out = errors.Join(out, s.Write.Close())
	}
	return out
}

func (s *Store) InTransaction(ctx context.Context) bool {
	st, ok := ctx.Value(txKey{}).(*txState)
	return ok && st.store == s
}
func (s *Store) Tx(ctx context.Context, fn func(context.Context) error) (err error) {
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		if st.store != s {
			return errors.New("cross-database nested transaction")
		}
		name := fmt.Sprintf("sedge_%d", s.savepoint.Add(1))
		if _, err = st.tx.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
			return err
		}
		defer func() {
			if p := recover(); p != nil {
				st.tx.ExecContext(context.WithoutCancel(ctx), "ROLLBACK TO "+name)
				st.tx.ExecContext(context.WithoutCancel(ctx), "RELEASE "+name)
				panic(p)
			}
		}()
		err = fn(ctx)
		if err != nil {
			_, rerr := st.tx.ExecContext(context.WithoutCancel(ctx), "ROLLBACK TO "+name)
			_, rel := st.tx.ExecContext(context.WithoutCancel(ctx), "RELEASE "+name)
			return errors.Join(err, rerr, rel)
		}
		_, err = st.tx.ExecContext(ctx, "RELEASE "+name)
		return err
	}
	if err = s.acquireWriter(ctx); err != nil {
		return err
	}
	defer s.releaseWriter()
	tx, err := s.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(context.WithValue(ctx, txKey{}, &txState{s, tx})); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		if st.store != s {
			return nil, errors.New("cross-database transaction")
		}
		return st.tx.ExecContext(ctx, q, args...)
	}
	if err := s.acquireWriter(ctx); err != nil {
		return nil, err
	}
	defer s.releaseWriter()
	return s.Write.ExecContext(ctx, q, args...)
}
func (s *Store) Query(ctx context.Context, q string, args ...any) ([]Row, error) {
	var rows *sql.Rows
	var err error
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		if st.store != s {
			return nil, errors.New("cross-database transaction")
		}
		rows, err = st.tx.QueryContext(ctx, q, args...)
	} else {
		db := s.Read
		if db == nil {
			db = s.Write
		}
		rows, err = db.QueryContext(ctx, q, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0)
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		r := Row{}
		for i, k := range cols {
			r[k] = values[i]
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s *Store) One(ctx context.Context, q string, args ...any) (Row, error) {
	rows, err := s.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}
func (r Row) String(k string) string {
	if v, ok := r[k].(string); ok {
		return v
	}
	if v, ok := r[k].([]byte); ok {
		return string(v)
	}
	return ""
}
func (r Row) Int(k string) int64 {
	switch v := r[k].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case int:
		return int64(v)
	}
	return 0
}
func (r Row) Bool(k string) bool { return r.Int(k) != 0 }

var ErrWriterBusy = errors.New("SQLite writer busy")

func (s *Store) acquireWriter(ctx context.Context) error {
	select {
	case s.writeGate <- struct{}{}:
		if s.Maintenance.frozen.Load() {
			s.releaseWriter()
			return ErrMaintenance
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Store) releaseWriter() { <-s.writeGate }

// TryTx is reserved for optional telemetry: it never waits behind business
// writes and temporarily uses SQLite's immediate busy failure on the same
// writer connection. The original timeout is restored before releasing it.
func (s *Store) TryTx(ctx context.Context, fn func(context.Context) error) (err error) {
	if _, ok := ctx.Value(txKey{}).(*txState); ok {
		return s.Tx(ctx, fn)
	}
	select {
	case s.writeGate <- struct{}{}:
	default:
		return ErrWriterBusy
	}
	defer s.releaseWriter()
	if s.Maintenance.frozen.Load() {
		return ErrMaintenance
	}
	conn, err := s.Write.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		return err
	}
	defer func() {
		_, restore := conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA busy_timeout=%d", s.busyTimeout.Milliseconds()))
		if restore != nil {
			// Discard the pooled connection so the sole writer is never returned with busy_timeout=0.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = errors.Join(err, restore)
		}
	}()
	mapBusy := func(e error) error {
		var sqlErr sqlite3.Error
		if errors.As(e, &sqlErr) && (sqlErr.Code == sqlite3.ErrBusy || sqlErr.Code == sqlite3.ErrLocked) {
			return ErrWriterBusy
		}
		return e
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return mapBusy(err)
	}
	defer tx.Rollback()
	if err = fn(context.WithValue(ctx, txKey{}, &txState{s, tx})); err != nil {
		return mapBusy(err)
	}
	return mapBusy(tx.Commit())
}

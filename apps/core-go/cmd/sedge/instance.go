package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/installation"
	"golang.org/x/sys/unix"
)

const instanceMaxInput = 1 << 20

type instanceInfo struct {
	Exists       bool            `json:"exists"`
	InstanceID   string          `json:"instanceId,omitempty"`
	AdminCount   int             `json:"adminCount"`
	Username     string          `json:"username,omitempty"`
	Prepared     bool            `json:"prepared"`
	SiteSettings json.RawMessage `json:"siteSettings,omitempty"`
}
type instanceMarker struct {
	Version    int    `json:"version"`
	InstanceID string `json:"instanceId"`
	AdminCount int    `json:"adminCount"`
}
type instanceConfigureInput struct {
	Settings        installation.Settings `json:"settings"`
	ExpectedTitle   *string               `json:"expectedTitle,omitempty"`
	ExpectedSiteURL *string               `json:"expectedSiteUrl,omitempty"`
}

// instanceCommand is an offline operation: it shares the core's exclusive lock
// and never starts executors, binds a network port, or adopts an existing DB.
func instanceCommand(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("instance requires init, inspect, configure or restore-settings")
	}
	action := args[0]
	if action != "init" && action != "inspect" && action != "configure" && action != "restore-settings" {
		return errors.New("unknown instance operation")
	}
	flags := flag.NewFlagSet("instance "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "SQLite database")
	inputPath := flags.String("input-file", "", "private JSON input file or /dev/stdin")
	if err := flags.Parse(args[1:]); err != nil {
		return errors.New("invalid instance arguments")
	}
	if flags.NArg() != 0 || *dbPath == "" {
		return errors.New("instance requires --db and no positional arguments")
	}
	if (action == "init" || action == "inspect") && *inputPath != "" {
		return errors.New("this instance operation does not accept input")
	}
	if (action == "configure" || action == "restore-settings") && *inputPath == "" {
		return errors.New("instance settings operation requires --input-file")
	}
	path, err := filepath.Abs(*dbPath)
	if err != nil {
		return errors.New("invalid database path")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && action == "inspect" {
		return json.NewEncoder(stdout).Encode(map[string]any{"exists": false})
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("database status unavailable")
	}
	if err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return errors.New("database must be a regular file")
	}
	if action == "init" && err == nil {
		return errors.New("database already exists; inspect it before continuing")
	}
	if action != "init" && err != nil {
		return errors.New("database does not exist")
	}
	if action == "init" {
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return errors.New("database directory unavailable")
		}
	}
	instanceLease, err := instanceWriterLease()
	if err != nil {
		return err
	}
	if instanceLease != nil {
		defer instanceLease.Close()
	}
	lock, err := instanceLock(path + ".core.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if action == "init" {
		result, err := instanceInitialize(ctx, path)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	}
	rawDB, err := instanceOpen(ctx, path, action == "inspect")
	if err != nil {
		return err
	}
	defer rawDB.Close()
	result, err := instanceInspect(ctx, rawDB, path)
	if err != nil {
		return err
	}
	if action == "inspect" {
		return json.NewEncoder(stdout).Encode(result)
	}
	input, err := instanceReadInput(*inputPath)
	if err != nil {
		return err
	}
	previous, err := instanceSettings(ctx, rawDB, action, input)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(map[string]any{"previous": previous})
}
func instanceLock(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, errors.New("cannot open core process lock")
	}
	f := os.NewFile(uintptr(fd), path)
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 {
		f.Close()
		return nil, errors.New("invalid core lock file")
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another core or CLI owns this database")
	}
	return f, nil
}
func instanceInitialize(ctx context.Context, path string) (instanceInfo, error) {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal", ".installation.json"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return instanceInfo{}, errors.New("database or installation files already exist")
		}
	}
	// Reserve the exact name with O_EXCL before database.Open can create/migrate.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return instanceInfo{}, errors.New("cannot reserve a new database")
	}
	if err = f.Close(); err != nil {
		return instanceInfo{}, errors.New("cannot reserve a new database")
	}
	db, err := database.Open(path, database.Options{ReadConnections: 1})
	if err != nil {
		return instanceInfo{}, errors.New("new database initialization failed; existing files were retained")
	}
	result, err := instanceInspect(ctx, db.Read, path)
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		return instanceInfo{}, errors.New("new database verification failed; existing files were retained")
	}
	if result.AdminCount != 0 {
		return instanceInfo{}, errors.New("new database unexpectedly contains administrators")
	}
	marker := instanceMarker{Version: 1, InstanceID: result.InstanceID, AdminCount: 0}
	raw, _ := json.Marshal(marker)
	target := path + ".installation.json"
	f, err = os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return instanceInfo{}, errors.New("cannot create installation marker")
	}
	_, writeErr := f.Write(raw)
	syncErr := f.Sync()
	closeErr = f.Close()
	if errors.Join(writeErr, syncErr, closeErr) != nil {
		return instanceInfo{}, errors.New("cannot persist installation marker")
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return instanceInfo{}, errors.New("cannot sync installation directory")
	}
	syncErr = dir.Sync()
	dir.Close()
	if syncErr != nil {
		return instanceInfo{}, errors.New("cannot sync installation directory")
	}
	result.Prepared = true
	return result, nil
}
func instanceOpen(ctx context.Context, path string, readOnly bool) (*sql.DB, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("database must be an existing regular file")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		side, err := os.Lstat(path + suffix)
		if err == nil && (!side.Mode().IsRegular() || side.Mode()&os.ModeSymlink != 0) {
			return nil, errors.New("invalid database sidecar")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("database sidecar unavailable")
		}
	}
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Set("mode", "rw")
	q.Set("_foreign_keys", "on")
	q.Set("_busy_timeout", "2000")
	if readOnly {
		q.Set("mode", "ro")
		q.Set("_query_only", "true")
	} else {
		q.Set("_synchronous", "FULL")
		q.Set("_txlock", "immediate")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, errors.New("database cannot be opened safely")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, errors.New("database is unavailable or corrupt")
	}
	// Reuse the authoritative schema checker without Open's initialization or
	// migrations. All statements in CheckSchema are read-only SQLite queries.
	if err = (&database.Store{Read: db, Write: db}).CheckSchema(ctx); err != nil {
		db.Close()
		return nil, errors.New("database schema or integrity check failed")
	}
	return db, nil
}
func instanceInspect(ctx context.Context, db *sql.DB, path string) (instanceInfo, error) {
	result := instanceInfo{Exists: true}
	if err := db.QueryRowContext(ctx, "SELECT instance_id FROM ops_settings WHERE id=1").Scan(&result.InstanceID); err != nil || result.InstanceID == "" || len(result.InstanceID) > 200 {
		return instanceInfo{}, errors.New("database instance identity is unavailable")
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM admins").Scan(&result.AdminCount); err != nil {
		return instanceInfo{}, errors.New("database administrator state is unavailable")
	}
	if result.AdminCount > 0 {
		if err := db.QueryRowContext(ctx, "SELECT username FROM admins ORDER BY username LIMIT 1").Scan(&result.Username); err != nil {
			return instanceInfo{}, errors.New("database administrator state is unavailable")
		}
	}
	var settingsRaw string
	if err := db.QueryRowContext(ctx, "SELECT value FROM settings WHERE id=1").Scan(&settingsRaw); err != nil || len(settingsRaw) > instanceMaxInput {
		return instanceInfo{}, errors.New("database settings are unavailable")
	}
	result.SiteSettings = json.RawMessage(settingsRaw)
	var settings map[string]any
	if instanceDecode([]byte(settingsRaw), &settings) != nil || settings == nil {
		return instanceInfo{}, errors.New("database settings are invalid")
	}
	if _, err := contracts.ParseObject("SiteSettingsSchema", settings); err != nil {
		return instanceInfo{}, errors.New("database settings are invalid")
	}
	path += ".installation.json"
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return result, nil
	} else if err != nil {
		return instanceInfo{}, errors.New("installation marker unavailable")
	}
	raw, err := instanceReadPrivate(path, 4096)
	if err != nil {
		return instanceInfo{}, errors.New("installation marker is not a safe private file")
	}
	var marker instanceMarker
	if instanceDecode(raw, &marker) != nil || marker.Version != 1 || marker.AdminCount != 0 || marker.InstanceID != result.InstanceID {
		return instanceInfo{}, errors.New("installation marker does not match this database")
	}
	result.Prepared = true
	return result, nil
}
func instanceReadInput(path string) ([]byte, error) {
	if path == "/dev/stdin" || path == "-" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, instanceMaxInput+1))
		if err != nil || len(b) > instanceMaxInput {
			return nil, errors.New("settings input is unavailable or too large")
		}
		return b, nil
	}
	b, err := instanceReadPrivate(path, instanceMaxInput)
	if err != nil {
		return nil, errors.New("settings input must be a private regular file")
	}
	return b, nil
}
func instanceReadPrivate(path string, limit int64) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() > limit {
		return nil, errors.New("invalid private file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("invalid private file")
	}
	return b, nil
}
func instanceDecode(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}
func instanceSettings(ctx context.Context, db *sql.DB, action string, input []byte) (map[string]any, error) {
	var request instanceConfigureInput
	var restored map[string]any
	if action == "configure" {
		if instanceDecode(input, &request) != nil {
			return nil, errors.New("invalid configuration input")
		}
		raw, _ := json.Marshal(request.Settings)
		var settings map[string]any
		_ = json.Unmarshal(raw, &settings)
		if _, err := contracts.ParseObject("InstallationSettingsSchema", settings); err != nil {
			return nil, errors.New("invalid installation settings")
		}
	} else {
		if instanceDecode(input, &restored) != nil || restored == nil {
			return nil, errors.New("invalid settings restore input")
		}
		// Restore accepts a complete snapshot, never a partial/default object
		// that would silently erase fields from the current settings row.
		for _, key := range []string{"title", "description", "author", "siteUrl", "apiUrl", "accent", "avatar", "navigation", "footer", "pageSize"} {
			if _, ok := restored[key]; !ok {
				return nil, errors.New("settings restore requires a complete snapshot")
			}
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("cannot begin settings update")
	}
	defer tx.Rollback()
	var owners int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM admins a JOIN account_ids i ON i.username=a.username JOIN account_profiles p ON p.account_id=i.id WHERE p.role='owner' AND p.status='active'`).Scan(&owners); err != nil || owners == 0 {
		return nil, errors.New("settings changes require an initialized owner account")
	}
	var raw string
	if err = tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE id=1").Scan(&raw); err != nil || len(raw) > instanceMaxInput {
		return nil, errors.New("current settings are unavailable")
	}
	var previous map[string]any
	if instanceDecode([]byte(raw), &previous) != nil || previous == nil {
		return nil, errors.New("current settings are invalid")
	}
	next := restored
	if action == "configure" {
		if request.ExpectedTitle != nil && previous["title"] != *request.ExpectedTitle {
			return nil, errors.New("site title changed since the configuration was read")
		}
		if request.ExpectedSiteURL != nil && previous["siteUrl"] != *request.ExpectedSiteURL {
			return nil, errors.New("site URL changed since the configuration was read")
		}
		next = make(map[string]any, len(previous))
		for k, v := range previous {
			next[k] = v
		}
		next["title"] = strings.TrimSpace(request.Settings.SiteTitle)
		if request.Settings.SiteURL != "" {
			next["siteUrl"] = request.Settings.SiteURL
		}
		next["apiUrl"] = request.Settings.AdminOrigin
	}
	if _, err = contracts.ParseObject("SiteSettingsSchema", next); err != nil {
		return nil, errors.New("site settings validation failed")
	}
	value, err := json.Marshal(next)
	if err != nil || len(value) > instanceMaxInput {
		return nil, errors.New("site settings are too large")
	}
	result, err := tx.ExecContext(ctx, "UPDATE settings SET value=? WHERE id=1", string(value))
	if err != nil {
		return nil, errors.New("site settings update failed")
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return nil, errors.New("site settings row is missing")
	}
	if err = tx.Commit(); err != nil {
		return nil, errors.New("site settings commit failed")
	}
	return previous, nil
}

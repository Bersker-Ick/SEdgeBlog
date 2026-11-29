package operations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/mattn/go-sqlite3"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

type ManifestFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func fileDigest(path string) (ManifestFile, error) {
	info, e := os.Lstat(path)
	if e != nil {
		return ManifestFile{}, e
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return ManifestFile{}, errors.New("backup input is not a regular file")
	}
	f, e := os.Open(path)
	if e != nil {
		return ManifestFile{}, e
	}
	defer f.Close()
	opened, e := f.Stat()
	if e != nil {
		return ManifestFile{}, e
	}
	if !os.SameFile(info, opened) {
		return ManifestFile{}, errors.New("backup input changed")
	}
	h := sha256.New()
	size, e := io.Copy(h, f)
	if e != nil {
		return ManifestFile{}, e
	}
	if size != info.Size() {
		return ManifestFile{}, errors.New("backup input size changed")
	}
	return ManifestFile{SHA256: hex.EncodeToString(h.Sum(nil)), Size: size}, nil
}
func safeRelative(path string) bool {
	if path == "" || strings.ContainsAny(path, "\\\x00") || strings.HasPrefix(path, "/") || filepath.IsAbs(path) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}
func filesAt(root string) ([]ManifestFile, error) {
	out := []ManifestFile{}
	e := filepath.WalkDir(root, func(path string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("backup source contains symbolic link")
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return errors.New("backup source contains special file")
		}
		f, e := fileDigest(path)
		if e != nil {
			return e
		}
		relative, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		f.Path = filepath.ToSlash(relative)
		if !safeRelative(f.Path) {
			return errors.New("unsafe backup path")
		}
		out = append(out, f)
		return nil
	})
	order := collate.New(language.English)
	sort.Slice(out, func(i, j int) bool { return order.CompareString(out[i].Path, out[j].Path) < 0 })
	return out, e
}
func writeExclusive(path string, reader io.Reader) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	_, copyErr := io.Copy(f, reader)
	syncErr := f.Sync()
	closeErr := f.Close()
	return errors.Join(copyErr, syncErr, closeErr)
}
func copyChecked(source, destination, sha string, size int64) error {
	before, e := fileDigest(source)
	if e != nil {
		return e
	}
	if before.SHA256 != sha || before.Size != size {
		return errors.New("backup source mismatch")
	}
	f, e := os.Open(source)
	if e != nil {
		return e
	}
	e = writeExclusive(destination, f)
	f.Close()
	if e != nil {
		return e
	}
	after, e := fileDigest(destination)
	if e != nil {
		return e
	}
	if after.SHA256 != sha || after.Size != size {
		return errors.New("backup copy mismatch")
	}
	return nil
}
func copyTree(source, destination string, exclude map[string]bool) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if exclude[entry.Name()] {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("backup source contains symbolic link")
		}
		relative, e := filepath.Rel(source, path)
		if e != nil {
			return e
		}
		target := destination
		if relative != "." {
			target = filepath.Join(destination, relative)
		}
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !entry.Type().IsRegular() {
			return errors.New("backup source contains special file")
		}
		f, e := fileDigest(path)
		if e != nil {
			return e
		}
		return copyChecked(path, target, f.SHA256, f.Size)
	})
}
func snapshotDatabase(ctx context.Context, source *database.Store, destination string, owns func() bool) error {
	if e := writeExclusive(destination, strings.NewReader("")); e != nil {
		return e
	}
	u := database.FileURL(destination)
	q := u.Query()
	q.Set("_busy_timeout", "100")
	u.RawQuery = q.Encode()
	dest, e := sql.Open("sqlite3", u.String())
	if e != nil {
		return e
	}
	defer dest.Close()
	dest.SetMaxOpenConns(1)
	dc, e := dest.Conn(ctx)
	if e != nil {
		return e
	}
	defer dc.Close()
	// A backup holds this reader for its whole lifetime. Use a bounded temporary
	// read-only handle so a configured one-connection read pool remains available
	// to authorization/ownership callbacks; there is still only one writer.
	sourceURL := database.FileURL(source.Path)
	sourceQuery := sourceURL.Query()
	sourceQuery.Set("mode", "ro")
	sourceQuery.Set("_query_only", "1")
	sourceQuery.Set("_cache_size", "-64")
	sourceQuery.Set("_busy_timeout", "100")
	sourceURL.RawQuery = sourceQuery.Encode()
	reader, e := sql.Open("sqlite3", sourceURL.String())
	if e != nil {
		return e
	}
	defer reader.Close()
	reader.SetMaxOpenConns(1)
	sc, e := reader.Conn(ctx)
	if e != nil {
		return e
	}
	defer sc.Close()
	return dc.Raw(func(d any) error {
		return sc.Raw(func(s any) error {
			backup, e := d.(*sqlite3.SQLiteConn).Backup("main", s.(*sqlite3.SQLiteConn), "main")
			if e != nil {
				return e
			}
			defer backup.Close()
			busyRetries := 0
			for {
				if owns != nil && !owns() {
					return errOwnershipLost
				}
				if e := ctx.Err(); e != nil {
					return e
				}
				done, e := backup.Step(128)
				if e != nil {
					var sqlErr sqlite3.Error
					if errors.As(e, &sqlErr) && (sqlErr.Code == sqlite3.ErrBusy || sqlErr.Code == sqlite3.ErrLocked) && busyRetries < 200 {
						busyRetries++
						timer := time.NewTimer(25 * time.Millisecond)
						select {
						case <-ctx.Done():
							timer.Stop()
							return ctx.Err()
						case <-timer.C:
						}
						continue
					}
					return e
				}
				busyRetries = 0
				if done {
					return nil
				}
				timer := time.NewTimer(2 * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
		})
	})
}

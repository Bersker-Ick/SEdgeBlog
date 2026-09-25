package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Store keeps updater authority outside the business database. Every replacement
// is durable before an external action may start.
type Store struct {
	root     string
	GateFile string
	mu       sync.Mutex
}

func OpenStore(root string) (*Store, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("state root must be absolute")
	}
	clean := filepath.Clean(root)
	for p := clean; p != "/"; p = filepath.Dir(p) {
		i, e := os.Lstat(p)
		if e == nil && i.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("symlink state root")
		}
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
	}
	if e := os.MkdirAll(clean, 0700); e != nil {
		return nil, e
	}
	return &Store{root: clean}, nil
}
func (s *Store) path(name string) (string, error) {
	if name == "maintenance.json" && s.GateFile != "" {
		return s.GateFile, nil
	}
	if filepath.IsAbs(name) || name == "" || strings.Contains(name, "\\") {
		return "", errors.New("invalid state name")
	}
	for _, p := range strings.Split(name, "/") {
		if p == ".." || p == "." || p == "" {
			return "", errors.New("invalid state component")
		}
	}
	p := filepath.Join(s.root, name)
	for q := p; q != s.root; q = filepath.Dir(q) {
		i, e := os.Lstat(q)
		if e == nil && i.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("symlink state entry")
		}
		if e != nil && !os.IsNotExist(e) {
			return "", e
		}
	}
	return p, nil
}
func (s *Store) Read(name string, v any) error {
	p, e := s.path(name)
	if e != nil {
		return e
	}
	b, e := os.ReadFile(p)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}
func (s *Store) Bytes(name string) ([]byte, error) {
	p, e := s.path(name)
	if e != nil {
		return nil, e
	}
	return os.ReadFile(p)
}
func (s *Store) Put(name string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return s.PutBytes(name, b)
}
func (s *Store) PutBytes(name string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, e := s.path(name)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(p), ".pending-")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	mode := os.FileMode(0600)
	if name == "maintenance.json" && s.GateFile != "" {
		mode = 0640
		if e = f.Chown(0, 1000); e != nil {
			return e
		}
	}
	if e = f.Chmod(mode); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(tmp, p); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(p))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type diskLock struct{ f *os.File }

func (s *Store) Lock() (*diskLock, error) {
	p, e := s.path("install.lock")
	if e != nil {
		return nil, e
	}
	f, e := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, fmt.Errorf("installation busy: %w", e)
	}
	return &diskLock{f}, nil
}
func (l *diskLock) Close() { syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN); l.f.Close() }

type Event struct {
	Sequence uint64 `json:"sequence"`
	Previous string `json:"previous"`
	Digest   string `json:"digest"`
	Phase    string `json:"phase"`
	At       string `json:"at"`
}

func (s *Store) Event(id, phase, at string) (Event, error) {
	var old []Event
	e := s.Read("operations/"+id+"/events.json", &old)
	if e != nil && !os.IsNotExist(e) {
		return Event{}, e
	}
	var prev string
	for i, ev := range old {
		want := ev.Digest
		ev.Digest = ""
		b, _ := json.Marshal(ev)
		if ev.Sequence != uint64(i+1) || ev.Previous != prev || digest(b) != want {
			return Event{}, errors.New("operation journal corrupt")
		}
		prev = want
	}
	ev := Event{Sequence: uint64(len(old) + 1), Previous: prev, Phase: phase, At: at}
	b, _ := json.Marshal(ev)
	ev.Digest = digest(b)
	old = append(old, ev)
	return ev, s.Put("operations/"+id+"/events.json", old)
}
func (s *Store) VerifyJournal(id string) error {
	var events []Event
	if e := s.Read("operations/"+id+"/events.json", &events); e != nil {
		return e
	}
	prev := ""
	for i, ev := range events {
		d := ev.Digest
		ev.Digest = ""
		b, _ := json.Marshal(ev)
		if ev.Sequence != uint64(i+1) || ev.Previous != prev || digest(b) != d {
			return errors.New("operation journal corrupt")
		}
		prev = d
	}
	return nil
}

// WritePrivateJSON is also used by the local registration CLI, so a failed
// marshal can never truncate the sole host configuration.
func WritePrivateJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	store, err := OpenStore(filepath.Dir(path))
	if err != nil {
		return err
	}
	return store.PutBytes(filepath.Base(path), raw)
}
func (s *Store) PruneExpired(directory string, now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	directoryPath, err := s.path(directory)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(directoryPath)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	removed := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(directoryPath, entry.Name())
		info, err := entry.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, err
		}
		expires, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
		if err == nil && expires.After(now) {
			count++
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return 0, err
		}
		removed = true
	}
	if removed {
		dir, err := os.Open(directoryPath)
		if err != nil {
			return 0, err
		}
		defer dir.Close()
		if err := dir.Sync(); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func (s *Store) Once(name string, raw []byte) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(p))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

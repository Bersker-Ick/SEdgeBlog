package updatefeed

import (
	"encoding/json"
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"time"
)

// The trust store lives outside business checkpoints. Every service using the
// publisher shares this lock, so changing a source cannot race or reset TUF.
func (s *Service) lockTrust() (func(), error) {
	dir := filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { unix.Flock(int(f.Fd()), unix.LOCK_UN); f.Close() }, nil
}
func (s *Service) pinIdentity() error {
	p := filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "publisher.json")
	value := struct{ Publisher, Repository, Root string }{s.cfg.PublisherID, s.cfg.RepositoryID, SHA256(s.cfg.Root)}
	b, _ := json.Marshal(value)
	old, err := os.ReadFile(p)
	if err == nil {
		if string(old) != string(b) {
			return errors.New("publisher trust anchor differs from installed identity")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	return atomicWrite(p, b)
}
func (s *Service) checkClock() error {
	p := filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "clock.json")
	var last time.Time
	if b, e := os.ReadFile(p); e == nil {
		if json.Unmarshal(b, &last) != nil {
			return errors.New("invalid persistent update clock")
		}
		if time.Now().Add(time.Minute).Before(last) {
			return errors.New("system clock moved backwards; update trust cannot be refreshed")
		}
	}
	b, _ := json.Marshal(time.Now().UTC())
	return atomicWrite(p, b)
}
func (s *Service) pinReleases(cat Catalog) error {
	p := filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "releases.json")
	seen := map[string]string{}
	if b, e := os.ReadFile(p); e == nil {
		if json.Unmarshal(b, &seen) != nil {
			return errors.New("invalid persistent release identities")
		}
	}
	for _, r := range cat.Releases {
		key := "version:" + r.Kind + ":" + r.ThemeID + ":" + r.Version
		if old, ok := seen[key]; ok && old != r.ManifestDigest {
			return errors.New("immutable release digest changed")
		}
		seen[key] = r.ManifestDigest
	}
	b, _ := json.Marshal(seen)
	return atomicWrite(p, b)
}

func (s *Service) syncTrustedMetadata() error {
	dir := filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "metadata")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return errors.New("cannot persist update trust high-water")
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return errors.New("unsafe update trust cache")
		}
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			return errors.New("cannot sync update trust metadata")
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return errors.New("cannot sync update trust metadata")
		}
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

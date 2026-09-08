// Package installation owns the private, revisioned configuration of the console.
package installation

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"golang.org/x/sys/unix"
)

var (
	ErrConflict        = errors.New("installation configuration revision conflict")
	ErrAlreadyPrepared = errors.New("installation configuration already exists")
	ErrNotInitialized  = errors.New("installation is not initialized")
	revisionPattern    = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

const maxStoreFile = 1 << 20

type Settings struct {
	AdminOrigin   string `json:"adminOrigin"`
	SiteTitle     string `json:"siteTitle"`
	SiteURL       string `json:"siteUrl"`
	PreviewOrigin string `json:"previewOrigin"`
	Profile       string `json:"profile"`
}
type State struct {
	Version          int      `json:"version"`
	Revision         string   `json:"revision"`
	PreviousRevision string   `json:"previousRevision"`
	Initialized      bool     `json:"initialized"`
	Username         string   `json:"username"`
	Settings         Settings `json:"settings"`
}
type Store struct {
	Root string
	// Tests can interrupt only at durable preparation checkpoints. Production
	// callers leave this nil; it never changes the transaction's stored inputs.
	prepareCheckpoint func(string) error
}
type preparationReceipt struct {
	Version int               `json:"version"`
	State   State             `json:"state"`
	Keyring json.RawMessage   `json:"keyring"`
	Files   map[string]string `json:"files"`
}

// OpenStore refuses symbolic roots. Managed descendants are checked again on
// every access, including after a console restart. Credentials live outside
// revision directories, so rollback never rewinds or replaces encryption keys.
func OpenStore(root string) (*Store, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	if err = privateDirectory(root); err != nil {
		return nil, err
	}
	return &Store{Root: root}, nil
}
func privateDirectory(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("managed directory is not a regular directory")
	}
	if st.Mode().Perm() != 0700 {
		return errors.New("managed directory must have mode 0700")
	}
	return nil
}

// flock on the directory avoids a persistent lock file and serializes distinct
// Store values and processes, not just goroutines in one console instance.
func (s *Store) lock() (*os.File, error) {
	if err := privateDirectory(s.Root); err != nil {
		return nil, err
	}
	fd, err := unix.Open(s.Root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), s.Root)
	if err = unix.Flock(fd, unix.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func unlock(f *os.File) { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN); _ = f.Close() }
func (s *Store) read(relative string) ([]byte, error) {
	path := filepath.Join(s.Root, relative)
	if relative == "." || filepath.IsAbs(relative) || strings.HasPrefix(relative, "..") {
		return nil, errors.New("invalid managed path")
	}
	for parent := filepath.Dir(path); parent != s.Root; parent = filepath.Dir(parent) {
		if parent == filepath.Dir(parent) {
			return nil, errors.New("invalid managed path")
		}
		if err := privateDirectory(parent); err != nil {
			return nil, err
		}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() > maxStoreFile {
		return nil, errors.New("invalid managed file type, permissions or size")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStoreFile+1))
	if len(raw) > maxStoreFile {
		return nil, errors.New("managed file too large")
	}
	return raw, err
}
func decode(raw []byte, value any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid trailing configuration data")
	}
	return nil
}

// Load finishes an interrupted preparation only when its durable receipt and
// every existing file match. It never creates an instance without that receipt.
func (s *Store) Load() (State, error) {
	f, err := s.lock()
	if err != nil {
		return State{}, err
	}
	defer unlock(f)
	return s.load()
}

// ReadRevision inspects immutable historical configuration without switching
// active.json. Identity and initialization state always come from the current
// instance; only settings and their content revision are historical.
func (s *Store) ReadRevision(revision string) (State, error) {
	f, err := s.lock()
	if err != nil {
		return State{}, err
	}
	defer unlock(f)
	current, err := s.load()
	if err != nil {
		return State{}, err
	}
	settings, err := s.readRevision(revision)
	if err != nil {
		return State{}, err
	}
	current.Revision, current.PreviousRevision, current.Settings = revision, "", settings
	return current, nil
}
func validUsername(value string) bool {
	if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 100 || !utf8.ValidString(value) {
		return false
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return false
		}
	}
	return true
}
func (s *Store) load() (State, error) {
	var st State
	raw, err := s.read("active.json")
	if errors.Is(err, os.ErrNotExist) {
		receipt, receiptErr := s.readPreparation()
		if receiptErr != nil {
			return State{}, receiptErr
		}
		return s.resumePreparation(receipt)
	}
	if err != nil {
		return st, err
	}
	if err = decode(raw, &st); err != nil {
		return State{}, err
	}
	if st.Version != 1 || !revisionPattern.MatchString(st.Revision) || (st.PreviousRevision != "" && !revisionPattern.MatchString(st.PreviousRevision)) || !validUsername(st.Username) {
		return State{}, errors.New("invalid installation state")
	}
	settings, err := s.readRevision(st.Revision)
	if err != nil {
		return State{}, err
	}
	if settings != st.Settings {
		return State{}, errors.New("active settings do not match revision")
	}
	keyring, err := s.read("keys/security-keyring.json")
	if err != nil {
		return State{}, err
	}
	var ring struct {
		Active string            `json:"active"`
		Keys   map[string]string `json:"keys"`
	}
	if decode(keyring, &ring) != nil || ring.Active == "" || len(ring.Keys) == 0 {
		return State{}, errors.New("invalid managed keyring")
	}
	for name, value := range ring.Keys {
		key, e := base64.StdEncoding.DecodeString(value)
		if e != nil || name == "" || len(key) != 32 {
			return State{}, errors.New("invalid managed keyring")
		}
	}
	if _, ok := ring.Keys[ring.Active]; !ok {
		return State{}, errors.New("invalid managed keyring")
	}
	if receipt, e := s.readPreparation(); e == nil {
		if receipt.State != st {
			return State{}, errors.New("preparation receipt does not match active state")
		}
		if _, e = s.validatePreparationTree(receipt); e != nil {
			return State{}, e
		}
		if e = s.finishPreparation(); e != nil {
			return State{}, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return State{}, e
	}
	return st, nil
}
func (s *Store) readRevision(revision string) (Settings, error) {
	var settings Settings
	if !revisionPattern.MatchString(revision) {
		return settings, errors.New("invalid revision")
	}
	dir := filepath.Join("revisions", revision)
	raw, err := s.read(filepath.Join(dir, "settings.json"))
	if err != nil {
		return settings, err
	}
	if err = decode(raw, &settings); err != nil {
		return settings, err
	}
	resourceRaw, err := s.read(filepath.Join(dir, "resources.yaml"))
	if err != nil {
		return settings, err
	}
	if _, err = validateSettings(settings); err != nil {
		return settings, err
	}
	config, err := resources.Resolve(resourceRaw, nil, false)
	if err != nil {
		return settings, err
	}
	compose, err := s.read(filepath.Join(dir, "compose.resources.yml"))
	if err != nil {
		return settings, err
	}
	expectedCompose, err := resources.ComposeOverride(config)
	if err != nil || !bytes.Equal(compose, expectedCompose) {
		return settings, errors.New("invalid revision resource override")
	}
	targets, err := s.read(filepath.Join(dir, "targets.json"))
	if err != nil {
		return settings, err
	}
	var targetList []json.RawMessage
	if decode(targets, &targetList) != nil || targetList == nil {
		return settings, errors.New("invalid revision targets")
	}
	if revisionFor(settings, resourceRaw) != revision {
		return settings, errors.New("revision contents have changed")
	}
	return settings, nil
}

// Prepare records identity, configuration bytes and the one random key before
// creating any key/revision files. A retry may finish only this exact receipt;
// it cannot rotate a key, adopt unknown files or silently change setup inputs.
func (s *Store) Prepare(settings Settings, username string) (State, error) {
	if !validUsername(username) {
		return State{}, errors.New("invalid administrator username")
	}
	config, err := validateSettings(settings)
	if err != nil {
		return State{}, err
	}
	f, err := s.lock()
	if err != nil {
		return State{}, err
	}
	defer unlock(f)
	if _, err = os.Lstat(filepath.Join(s.Root, "active.json")); err == nil {
		existing, e := s.load()
		if e != nil {
			return State{}, e
		}
		if existing.Initialized {
			return State{}, ErrAlreadyPrepared
		}
		if existing.Username != username || existing.Settings != settings {
			return State{}, ErrConflict
		}
		return existing, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return State{}, err
	}
	if receipt, e := s.readPreparation(); e == nil {
		if receipt.State.Username != username || receipt.State.Settings != settings {
			return State{}, ErrConflict
		}
		return s.resumePreparation(receipt)
	} else if !errors.Is(e, os.ErrNotExist) {
		return State{}, e
	}
	entries, err := os.ReadDir(s.Root)
	if err != nil {
		return State{}, err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "setup-token.json", "recovery-token.json", ".console.lock":
			if _, err = s.read(entry.Name()); err != nil {
				return State{}, err
			}
		default:
			return State{}, errors.New("installation directory contains existing data")
		}
	}
	resourceRaw, err := resources.RuntimeYAML(config)
	if err != nil {
		return State{}, err
	}
	compose, err := resources.ComposeOverride(config)
	if err != nil {
		return State{}, err
	}
	settingsRaw, _ := json.MarshalIndent(settings, "", "  ")
	key := make([]byte, 32)
	if _, err = rand.Read(key); err != nil {
		return State{}, err
	}
	keyring, _ := json.Marshal(map[string]any{"active": "installation-v1", "keys": map[string]string{"installation-v1": base64.StdEncoding.EncodeToString(key)}})
	receipt := preparationReceipt{
		Version: 1,
		State:   State{Version: 1, Revision: revisionFor(settings, resourceRaw), Username: username, Settings: settings},
		Keyring: keyring,
		Files:   map[string]string{"settings.json": string(settingsRaw), "resources.yaml": string(resourceRaw), "compose.resources.yml": string(compose), "targets.json": "[]\n"},
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return State{}, err
	}
	// No managed data exists before this receipt is durable. A torn/corrupt
	// receipt is retained and rejected instead of guessing its identity or key.
	if err = writeNew(filepath.Join(s.Root, "pending.json"), raw); err != nil {
		return State{}, err
	}
	if err = syncDirectory(s.Root); err != nil {
		return State{}, err
	}
	if err = s.preparationPoint("receipt"); err != nil {
		return State{}, err
	}
	return s.resumePreparation(receipt)
}
func (s *Store) preparationPoint(stage string) error {
	if s.prepareCheckpoint != nil {
		return s.prepareCheckpoint(stage)
	}
	return nil
}
func (s *Store) readPreparation() (preparationReceipt, error) {
	var receipt preparationReceipt
	raw, err := s.read("pending.json")
	if err != nil {
		return receipt, err
	}
	if decode(raw, &receipt) != nil {
		return preparationReceipt{}, errors.New("invalid preparation receipt")
	}
	if _, err = preparationFiles(receipt); err != nil {
		return preparationReceipt{}, err
	}
	return receipt, nil
}

// preparationFiles validates the complete durable transaction without writing.
func preparationFiles(receipt preparationReceipt) (map[string][]byte, error) {
	fail := func() (map[string][]byte, error) { return nil, errors.New("invalid preparation receipt") }
	st := receipt.State
	if receipt.Version != 1 || st.Version != 1 || st.Initialized || st.PreviousRevision != "" || !validUsername(st.Username) || !revisionPattern.MatchString(st.Revision) || len(receipt.Files) != 4 {
		return fail()
	}
	if _, err := validateSettings(st.Settings); err != nil {
		return fail()
	}
	var settings Settings
	if decode([]byte(receipt.Files["settings.json"]), &settings) != nil || settings != st.Settings {
		return fail()
	}
	resourceRaw := []byte(receipt.Files["resources.yaml"])
	config, err := resources.Resolve(resourceRaw, nil, false)
	if err != nil || config.Profile != settings.Profile || revisionFor(settings, resourceRaw) != st.Revision {
		return fail()
	}
	compose, err := resources.ComposeOverride(config)
	if err != nil || string(compose) != receipt.Files["compose.resources.yml"] || receipt.Files["targets.json"] != "[]\n" {
		return fail()
	}
	var ring struct {
		Active string            `json:"active"`
		Keys   map[string]string `json:"keys"`
	}
	if decode(receipt.Keyring, &ring) != nil || ring.Active != "installation-v1" || len(ring.Keys) != 1 {
		return fail()
	}
	key, err := base64.StdEncoding.DecodeString(ring.Keys[ring.Active])
	if err != nil || len(key) != 32 {
		return fail()
	}
	files := map[string][]byte{"keys/security-keyring.json": receipt.Keyring}
	for name, value := range receipt.Files {
		switch name {
		case "settings.json", "resources.yaml", "compose.resources.yml", "targets.json":
		default:
			return fail()
		}
		files[filepath.Join("revisions", st.Revision, name)] = []byte(value)
	}
	active, _ := json.MarshalIndent(st, "", "  ")
	files["active.json"] = active
	return files, nil
}

// Only receipt-owned paths may be resumed. Final files must match byte for
// byte; a temporary file may contain a verified prefix from an interrupted
// write. Unknown paths or different bytes are never removed or overwritten.
func (s *Store) validatePreparationTree(receipt preparationReceipt) (map[string][]byte, error) {
	files, err := preparationFiles(receipt)
	if err != nil {
		return nil, err
	}
	dirs := map[string]bool{".": true, "keys": true, "revisions": true, filepath.Join("revisions", receipt.State.Revision): true}
	err = filepath.Walk(s.Root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, e := filepath.Rel(s.Root, path)
		if e != nil {
			return e
		}
		if dirs[relative] {
			return privateDirectory(path)
		}
		switch relative {
		case "pending.json", "setup-token.json", "recovery-token.json", ".console.lock":
			_, e = s.read(relative)
			return e
		}
		expected, known := files[relative]
		temporary := false
		if !known && strings.HasSuffix(relative, ".pending") {
			expected, known = files[strings.TrimSuffix(relative, ".pending")]
			temporary = known
		}
		if !known {
			return errors.New("preparation directory contains unknown data")
		}
		actual, e := s.read(relative)
		if e != nil {
			return e
		}
		if (!temporary && !bytes.Equal(actual, expected)) || (temporary && !bytes.HasPrefix(expected, actual)) {
			return errors.New("preparation file does not match its receipt")
		}
		return nil
	})
	return files, err
}
func (s *Store) resumePreparation(receipt preparationReceipt) (State, error) {
	files, err := s.validatePreparationTree(receipt)
	if err != nil {
		return State{}, err
	}
	for _, relative := range []string{"keys", "revisions", filepath.Join("revisions", receipt.State.Revision)} {
		path := filepath.Join(s.Root, relative)
		if _, err = os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err = os.Mkdir(path, 0700); err != nil {
				return State{}, err
			}
			if err = syncDirectory(filepath.Dir(path)); err != nil {
				return State{}, err
			}
		} else if err != nil {
			return State{}, err
		}
	}
	if err = s.resumePreparationFile("keys/security-keyring.json", files["keys/security-keyring.json"]); err != nil {
		return State{}, err
	}
	if err = s.preparationPoint("keys"); err != nil {
		return State{}, err
	}
	for _, name := range []string{"settings.json", "resources.yaml", "compose.resources.yml", "targets.json"} {
		relative := filepath.Join("revisions", receipt.State.Revision, name)
		if err = s.resumePreparationFile(relative, files[relative]); err != nil {
			return State{}, err
		}
	}
	if _, err = s.readRevision(receipt.State.Revision); err != nil {
		return State{}, err
	}
	if err = s.preparationPoint("revision"); err != nil {
		return State{}, err
	}
	if err = s.resumePreparationFile("active.json", files["active.json"]); err != nil {
		return State{}, err
	}
	if err = s.preparationPoint("active"); err != nil {
		return State{}, err
	}
	if err = s.finishPreparation(); err != nil {
		return State{}, err
	}
	return receipt.State, nil
}
func (s *Store) resumePreparationFile(relative string, expected []byte) error {
	if actual, err := s.read(relative); err == nil {
		if !bytes.Equal(actual, expected) {
			return errors.New("prepared file differs from receipt")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary := relative + ".pending"
	prefix, err := s.read(temporary)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !bytes.HasPrefix(expected, prefix) {
		return errors.New("prepared temporary file differs from receipt")
	}
	flags := unix.O_WRONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if errors.Is(err, os.ErrNotExist) {
		flags |= unix.O_CREAT | unix.O_EXCL
	}
	fd, err := unix.Open(filepath.Join(s.Root, temporary), flags, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), temporary)
	if _, err = f.Seek(int64(len(prefix)), io.SeekStart); err == nil {
		_, err = f.Write(expected[len(prefix):])
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(filepath.Join(s.Root, temporary), filepath.Join(s.Root, relative)); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(filepath.Join(s.Root, relative)))
}
func (s *Store) finishPreparation() error {
	if err := os.Remove(filepath.Join(s.Root, "pending.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(s.Root)
}
func (s *Store) Complete() (State, error) {
	f, err := s.lock()
	if err != nil {
		return State{}, err
	}
	defer unlock(f)
	st, err := s.load()
	if err != nil {
		return State{}, err
	}
	if st.Initialized {
		return st, nil
	}
	st.Initialized = true
	return st, s.save(st)
}
func (s *Store) Update(baseRevision string, settings Settings) (State, error) {
	config, err := validateSettings(settings)
	if err != nil {
		return State{}, err
	}
	f, err := s.lock()
	if err != nil {
		return State{}, err
	}
	defer unlock(f)
	st, err := s.load()
	if err != nil {
		return State{}, err
	}
	if st.Revision != baseRevision {
		return State{}, ErrConflict
	}
	if !st.Initialized {
		return State{}, ErrNotInitialized
	}
	revision, err := s.writeRevision(settings, config)
	if err != nil {
		return State{}, err
	}
	if revision == st.Revision {
		return st, nil
	}
	st.PreviousRevision, st.Revision, st.Settings = st.Revision, revision, settings
	return st, s.save(st)
}
func (s *Store) Rollback(baseRevision string) (State, error) {
	f, err := s.lock()
	if err != nil {
		return State{}, err
	}
	defer unlock(f)
	st, err := s.load()
	if err != nil {
		return State{}, err
	}
	if st.Revision != baseRevision {
		return State{}, ErrConflict
	}
	if !st.Initialized {
		return State{}, ErrNotInitialized
	}
	if st.PreviousRevision == "" {
		return State{}, errors.New("no previous configuration revision")
	}
	settings, err := s.readRevision(st.PreviousRevision)
	if err != nil {
		return State{}, err
	}
	st.Revision, st.PreviousRevision, st.Settings = st.PreviousRevision, st.Revision, settings
	return st, s.save(st)
}
func revisionFor(settings Settings, raw []byte) string {
	b, _ := json.Marshal(settings)
	h := sha256.New()
	h.Write(b)
	h.Write([]byte{0})
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}
func (s *Store) writeRevision(settings Settings, config resources.Config) (string, error) {
	raw, err := resources.RuntimeYAML(config)
	if err != nil {
		return "", err
	}
	if _, err = resources.Resolve(raw, nil, false); err != nil {
		return "", err
	}
	revision := revisionFor(settings, raw)
	parent := filepath.Join(s.Root, "revisions")
	if err = privateDirectory(parent); err != nil {
		return "", err
	}
	target := filepath.Join(parent, revision)
	if _, err = os.Lstat(target); err == nil {
		existing, e := s.readRevision(revision)
		if e != nil {
			return "", e
		}
		if existing != settings {
			return "", errors.New("revision conflict")
		}
		return revision, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	dir, err := os.MkdirTemp(parent, ".candidate-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	settingsRaw, _ := json.MarshalIndent(settings, "", "  ")
	compose, err := resources.ComposeOverride(config)
	if err != nil {
		return "", err
	}
	for name, value := range map[string][]byte{"settings.json": settingsRaw, "resources.yaml": raw, "targets.json": []byte("[]\n"), "compose.resources.yml": compose} {
		if err = writeNew(filepath.Join(dir, name), value); err != nil {
			return "", err
		}
	}
	if err = syncDirectory(dir); err != nil {
		return "", err
	}
	if err = os.Rename(dir, target); err != nil {
		return "", err
	}
	return revision, syncDirectory(parent)
}
func writeNew(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func (s *Store) save(st State) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if old, err := os.Lstat(filepath.Join(s.Root, "active.json")); err == nil {
		if !old.Mode().IsRegular() || old.Mode().Perm() != 0600 {
			return errors.New("invalid active file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(s.Root, ".active-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(temp, filepath.Join(s.Root, "active.json")); err != nil {
		return err
	}
	return syncDirectory(s.Root)
}

// Environment contains only settings owned by the console. Container hard
// limits must be applied separately using compose.resources.yml on the host.
func (s *Store) Environment(st State) map[string]string {
	config, err := validateSettings(st.Settings)
	if err != nil || !revisionPattern.MatchString(st.Revision) {
		return nil
	}
	admin, _ := url.Parse(st.Settings.AdminOrigin)
	environment := resources.FrozenEnvironment(config)
	environment["NODE_ENV"] = "production"
	if admin.Scheme == "http" {
		environment["NODE_ENV"] = "development"
	}
	environment["SEDGE_AUTH_ORIGINS"] = st.Settings.AdminOrigin
	environment["SEDGE_AUTH_RP_ID"] = admin.Hostname()
	environment["ALLOWED_ORIGINS"] = st.Settings.AdminOrigin
	if st.Settings.SiteURL != "" {
		site, _ := url.Parse(st.Settings.SiteURL)
		siteOrigin := site.Scheme + "://" + site.Host
		if siteOrigin != st.Settings.AdminOrigin {
			environment["ALLOWED_ORIGINS"] += "," + siteOrigin
		}
	}
	environment["SEDGE_ADMIN_ORIGIN"] = st.Settings.AdminOrigin
	environment["SEDGE_THEME_PREVIEW_ORIGIN"] = st.Settings.PreviewOrigin
	environment["SEDGE_RESOURCES_FILE"] = filepath.Join(s.Root, "revisions", st.Revision, "resources.yaml")
	environment["SEDGE_TARGETS_FILE"] = filepath.Join(s.Root, "revisions", st.Revision, "targets.json")
	environment["SEDGE_SECURITY_KEYRING_FILE"] = filepath.Join(s.Root, "keys", "security-keyring.json")
	return environment
}
func validateSettings(settings Settings) (resources.Config, error) {
	fail := func() (resources.Config, error) {
		return resources.Config{}, errors.New("invalid installation settings")
	}
	admin, err := validateURL(settings.AdminOrigin, true, false)
	if err != nil {
		return fail()
	}
	if strings.TrimSpace(settings.SiteTitle) == "" || utf8.RuneCountInString(settings.SiteTitle) > 200 || strings.ContainsAny(settings.SiteTitle, "\x00\r\n") {
		return fail()
	}
	if settings.SiteURL != "" {
		if _, err = validateURL(settings.SiteURL, false, false); err != nil {
			return fail()
		}
	}
	if settings.PreviewOrigin != "" {
		if strings.Count(settings.PreviewOrigin, "{id}") != 1 {
			return fail()
		}
		preview, err := validateURL(strings.Replace(settings.PreviewOrigin, "{id}", "example", 1), true, true)
		if err != nil || !strings.HasPrefix(preview.Hostname(), "example.") || !strings.Contains(settings.PreviewOrigin, "://{id}.") || strings.EqualFold(preview.Hostname(), admin.Hostname()) || strings.HasSuffix(strings.ToLower(admin.Hostname()), "."+strings.TrimPrefix(strings.ToLower(preview.Hostname()), "example.")) {
			return fail()
		}
	}
	proposal, err := resources.Propose(settings.Profile, nil, resources.Reservation{}, false)
	if err != nil {
		return resources.Config{}, err
	}
	return proposal.Config, nil
}
func validateURL(raw string, origin, preview bool) (*url.URL, error) {
	bad := func() (*url.URL, error) { return nil, fmt.Errorf("invalid URL") }
	if len(raw) > 2048 || strings.ContainsAny(raw, "\r\n\t \\\"'<>,{}") {
		return bad()
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.Opaque != "" {
		return bad()
	}
	if strings.Contains(raw, "#") {
		return bad()
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return bad()
		}
	}
	if strings.HasSuffix(u.Host, ":") {
		return bad()
	}
	if origin && (u.Path != "" || u.RawPath != "") {
		return bad()
	}
	if u.Scheme != "https" {
		host := u.Hostname()
		ip := net.ParseIP(host)
		loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
		if preview {
			loopback = strings.HasSuffix(host, ".localhost")
		}
		if u.Scheme != "http" || !loopback {
			return bad()
		}
	}
	return u, nil
}

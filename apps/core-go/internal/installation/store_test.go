package installation

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func storeFixture(t *testing.T) (*Store, Settings) {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "managed"))
	if err != nil {
		t.Fatal(err)
	}
	return s, Settings{AdminOrigin: "https://admin.example.test", SiteTitle: "我的博客", SiteURL: "https://blog.example.test", PreviewOrigin: "https://{id}.preview.example.test", Profile: "compact"}
}
func TestStorePersistentSetupUpdateRollback(t *testing.T) {
	s, settings := storeFixture(t)
	if _, err := s.Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	first, err := s.Prepare(settings, "admin")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := s.Environment(first)["SEDGE_SECURITY_KEYRING_FILE"]
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = security.ParseKeyring(key); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := reopened.Load()
	if err != nil || pending != first || pending.Initialized {
		t.Fatalf("pending lost: %+v %v", pending, err)
	}
	if _, err = reopened.Prepare(settings, "other-admin"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = reopened.Update(first.Revision, settings); !errors.Is(err, ErrNotInitialized) {
		t.Fatal(err)
	}
	ready, err := reopened.Complete()
	if err != nil || !ready.Initialized || ready.Revision != first.Revision {
		t.Fatal(ready, err)
	}
	if again, err := reopened.Complete(); err != nil || again != ready {
		t.Fatal(again, err)
	}
	settings.Profile = "standard"
	settings.SiteTitle = "新站名"
	second, err := reopened.Update(ready.Revision, settings)
	if err != nil {
		t.Fatal(err)
	}
	if second.Revision == first.Revision || second.PreviousRevision != first.Revision {
		t.Fatal(second)
	}
	if _, err = reopened.Update(first.Revision, settings); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = reopened.Rollback(first.Revision); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	currentKey, err := os.ReadFile(keyPath)
	if err != nil || !bytes.Equal(currentKey, key) {
		t.Fatal("keyring changed", err)
	}
	previous, err := reopened.Rollback(second.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if previous.Revision != first.Revision || previous.Settings != first.Settings || !previous.Initialized || previous.PreviousRevision != second.Revision {
		t.Fatal(previous)
	}
	afterRestart, err := s.Load()
	if err != nil || afterRestart != previous {
		t.Fatal(afterRestart, err)
	}
	if err = filepath.Walk(s.Root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		want := os.FileMode(0600)
		if info.IsDir() {
			want = 0700
		}
		if info.Mode().Perm() != want {
			t.Errorf("unsafe permissions %s: %o", path, info.Mode().Perm())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
func TestStorePreservesExistingInput(t *testing.T) {
	for _, name := range []string{"database.sqlite", "keys", "active.json", ".prepare-unknown"} {
		t.Run(name, func(t *testing.T) {
			s, settings := storeFixture(t)
			path := filepath.Join(s.Root, name)
			original := []byte("existing private input")
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Prepare(settings, "admin"); err == nil {
				t.Fatal("accepted existing content")
			}
			actual, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(actual, original) {
				t.Fatal("changed existing input", err)
			}
		})
	}
	t.Run("console files", func(t *testing.T) {
		s, settings := storeFixture(t)
		for _, name := range []string{"setup-token.json", "recovery-token.json", ".console.lock"} {
			if err := os.WriteFile(filepath.Join(s.Root, name), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Prepare(settings, "admin"); err != nil {
			t.Fatal(err)
		}
	})
}
func TestStoreRejectsUnsafeSettings(t *testing.T) {
	s, original := storeFixture(t)
	cases := []struct {
		name string
		edit func(*Settings)
	}{
		{"public http", func(s *Settings) { s.AdminOrigin = "http://admin.example.test" }},
		{"credentials", func(s *Settings) { s.AdminOrigin = "https://user:pass@admin.example.test" }},
		{"query", func(s *Settings) { s.AdminOrigin = "https://admin.example.test?" }},
		{"path", func(s *Settings) { s.AdminOrigin = "https://admin.example.test/admin" }},
		{"fragment", func(s *Settings) { s.AdminOrigin = "https://admin.example.test/#secret" }},
		{"newline", func(s *Settings) { s.AdminOrigin = "https://admin.example.test\nEVIL=1" }},
		{"wrong scheme", func(s *Settings) { s.SiteURL = "file:///etc/passwd" }},
		{"profile", func(s *Settings) { s.Profile = "auto" }},
		{"blank title", func(s *Settings) { s.SiteTitle = "  " }},
		{"preview static", func(s *Settings) { s.PreviewOrigin = "https://preview.example.test" }},
		{"preview path", func(s *Settings) { s.PreviewOrigin = "https://preview.example.test/{id}" }},
		{"preview double id", func(s *Settings) { s.PreviewOrigin = "https://{id}.{id}.example.test" }},
		{"preview same admin", func(s *Settings) { s.AdminOrigin = "https://example.preview.example.test" }},
		{"preview public http", func(s *Settings) { s.PreviewOrigin = "http://{id}.preview.example.test" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := original
			tc.edit(&settings)
			if _, err := s.Prepare(settings, "admin"); err == nil {
				t.Fatal("accepted unsafe settings")
			}
		})
	}
	entries, err := os.ReadDir(s.Root)
	if err != nil || len(entries) != 0 {
		t.Fatal("validation wrote state", err)
	}
	original.AdminOrigin = "http://127.0.0.1:3000"
	original.PreviewOrigin = "http://{id}.preview.localhost:3000"
	original.SiteURL = ""
	st, err := s.Prepare(original, "admin")
	if err != nil {
		t.Fatal(err)
	}
	env := s.Environment(st)
	if env["NODE_ENV"] != "development" || env["SEDGE_AUTH_RP_ID"] != "127.0.0.1" {
		t.Fatal(env)
	}
}
func TestStoreSymlinksAndOversizedState(t *testing.T) {
	t.Run("root", func(t *testing.T) {
		parent := t.TempDir()
		destination := filepath.Join(parent, "actual")
		if err := os.Mkdir(destination, 0700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(parent, "link")
		if err := os.Symlink(destination, link); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenStore(link); err == nil {
			t.Fatal("symbolic root")
		}
	})
	for _, target := range []string{"active.json", "keys/security-keyring.json", "revisions"} {
		t.Run(target, func(t *testing.T) {
			s, settings := storeFixture(t)
			if _, err := s.Prepare(settings, "admin"); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(s.Root, target)
			saved := path + ".original"
			if err := os.Rename(path, saved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(saved, path); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Load(); err == nil {
				t.Fatal("accepted symlink")
			}
		})
	}
	t.Run("oversized", func(t *testing.T) {
		s, _ := storeFixture(t)
		if err := os.WriteFile(filepath.Join(s.Root, "active.json"), make([]byte, maxStoreFile+1), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(); err == nil {
			t.Fatal("oversized")
		}
	})
}
func TestStoreRevisionCoversSettingsAndResources(t *testing.T) {
	s, settings := storeFixture(t)
	first, err := s.Prepare(settings, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Complete(); err != nil {
		t.Fatal(err)
	}
	settings.SiteTitle = "same resources, different title"
	second, err := s.Update(first.Revision, settings)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision == second.Revision {
		t.Fatal("title absent in revision")
	}
	env := s.Environment(second)
	raw, err := os.ReadFile(env["SEDGE_RESOURCES_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	config, err := resources.Resolve(raw, resources.EnvironmentOverrides(func(k string) string { return env[k] }), false)
	if err != nil {
		t.Fatal(err)
	}
	if config.Profile != settings.Profile || env["NODE_ENV"] != "production" {
		t.Fatal("incorrect env")
	}
	if err = os.WriteFile(env["SEDGE_RESOURCES_FILE"], append(raw, []byte("\n# changed\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Load(); err == nil {
		t.Fatal("accepted tampered revision")
	}
}
func TestStoreConcurrentUpdatesHaveOneWinner(t *testing.T) {
	s, settings := storeFixture(t)
	first, err := s.Prepare(settings, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Complete(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, title := range []string{"concurrent one", "concurrent two"} {
		wg.Add(1)
		go func(title string) {
			defer wg.Done()
			other, err := OpenStore(s.Root)
			if err != nil {
				results <- err
				return
			}
			next := settings
			next.SiteTitle = title
			_, err = other.Update(first.Revision, next)
			results <- err
		}(title)
	}
	wg.Wait()
	close(results)
	success, conflicts := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflicts=%d", success, conflicts)
	}
}
func TestStoreFailedUpdateRetainsActive(t *testing.T) {
	s, settings := storeFixture(t)
	first, err := s.Prepare(settings, "admin")
	if err != nil {
		t.Fatal(err)
	}
	first, err = s.Complete()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(s.Root, "active.json"))
	if err != nil {
		t.Fatal(err)
	}
	settings.Profile = "standard"
	config, err := validateSettings(settings)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := resources.RuntimeYAML(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "revisions", revisionFor(settings, raw))
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "settings.json"), []byte("invalid-json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Update(first.Revision, settings); err == nil {
		t.Fatal("accepted corrupt candidate")
	}
	after, err := os.ReadFile(filepath.Join(s.Root, "active.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed update modified active", err)
	}
	st, err := s.Load()
	if err != nil || st.Revision != first.Revision {
		t.Fatal(st, err)
	}
}

func TestStoreHistoricalReadDoesNotChangeActive(t *testing.T) {
	s, settings := storeFixture(t)
	first, err := s.Prepare(settings, "站长")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Complete(); err != nil {
		t.Fatal(err)
	}
	settings.SiteTitle = "第二修订"
	second, err := s.Update(first.Revision, settings)
	if err != nil {
		t.Fatal(err)
	}
	historical, err := s.ReadRevision(first.Revision)
	if err != nil || historical.Settings != first.Settings || historical.Revision != first.Revision || !historical.Initialized || historical.Username != "站长" {
		t.Fatal(historical, err)
	}
	active, err := s.Load()
	if err != nil || active != second {
		t.Fatal("historical read changed active", active, err)
	}
	if _, err = s.ReadRevision("../../keys"); err == nil {
		t.Fatal("accepted revision path")
	}
	env := s.Environment(active)
	if env["ALLOWED_ORIGINS"] != "https://admin.example.test,https://blog.example.test" || env["SEDGE_AUTH_ORIGINS"] != "https://admin.example.test" {
		t.Fatal("mixed reader and admin origins", env)
	}
}
func TestStoreRejectsInvalidKeyringAndSymlinkedRevisionFiles(t *testing.T) {
	for _, name := range []string{"targets.json", "compose.resources.yml", "settings.json", "resources.yaml"} {
		t.Run(name, func(t *testing.T) {
			s, settings := storeFixture(t)
			state, err := s.Prepare(settings, "admin")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(s.Root, "revisions", state.Revision, name)
			if err = os.Rename(path, path+".original"); err != nil {
				t.Fatal(err)
			}
			if err = os.Symlink(path+".original", path); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Load(); err == nil {
				t.Fatal("accepted symlinked revision file")
			}
		})
	}
	s, settings := storeFixture(t)
	if _, err := s.Prepare(settings, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "keys", "security-keyring.json"), []byte(`{"active":"missing","keys":{"different":"short"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); err == nil {
		t.Fatal("accepted invalid keyring")
	}
}

func TestStorePreparationResumesEveryDurablePhase(t *testing.T) {
	for _, stage := range []string{"receipt", "keys", "revision", "active"} {
		for _, method := range []string{"load", "prepare"} {
			t.Run(stage+"/"+method, func(t *testing.T) {
				s, settings := storeFixture(t)
				token := []byte("setup credential must survive")
				if err := os.WriteFile(filepath.Join(s.Root, "setup-token.json"), token, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s.Root, ".console.lock"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				stop := errors.New("injected preparation interruption")
				s.prepareCheckpoint = func(point string) error {
					if point == stage {
						return stop
					}
					return nil
				}
				if _, err := s.Prepare(settings, "站长"); !errors.Is(err, stop) {
					t.Fatal("did not hit checkpoint", err)
				}
				receipt, err := s.readPreparation()
				if err != nil {
					t.Fatal(err)
				}
				receiptBefore, err := os.ReadFile(filepath.Join(s.Root, "pending.json"))
				if err != nil {
					t.Fatal(err)
				}
				keyDigest := sha256.Sum256(receipt.Keyring)
				if stage != "receipt" {
					key, err := os.ReadFile(filepath.Join(s.Root, "keys", "security-keyring.json"))
					if err != nil || sha256.Sum256(key) != keyDigest {
						t.Fatal("checkpoint changed key", err)
					}
				}
				restarted, err := OpenStore(s.Root)
				if err != nil {
					t.Fatal(err)
				}
				different := settings
				different.SiteTitle = "不能替换首次输入"
				if _, err = restarted.Prepare(different, "站长"); !errors.Is(err, ErrConflict) {
					t.Fatal("accepted changed preparation inputs", err)
				}
				// An active checkpoint can safely finish receipt cleanup while rejecting
				// changed input; earlier phases must leave the durable receipt unchanged.
				if stage != "active" {
					after, err := os.ReadFile(filepath.Join(s.Root, "pending.json"))
					if err != nil || !bytes.Equal(after, receiptBefore) {
						t.Fatal("conflict changed pending transaction", err)
					}
				}
				var pending State
				if method == "load" {
					pending, err = restarted.Load()
				} else {
					pending, err = restarted.Prepare(settings, "站长")
				}
				if err != nil || pending != receipt.State || pending.Initialized {
					t.Fatal("failed to resume", pending, err)
				}
				key, err := os.ReadFile(filepath.Join(s.Root, "keys", "security-keyring.json"))
				if err != nil || sha256.Sum256(key) != keyDigest {
					t.Fatal("recovery replaced key", err)
				}
				if _, err = os.Lstat(filepath.Join(s.Root, "pending.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("committed receipt retained", err)
				}
				if repeat, err := restarted.Prepare(settings, "站长"); err != nil || repeat != pending {
					t.Fatal("same-input prepare replay failed", repeat, err)
				}
				if _, err = restarted.Complete(); err != nil {
					t.Fatal(err)
				}
				if _, err = restarted.Prepare(settings, "站长"); !errors.Is(err, ErrAlreadyPrepared) {
					t.Fatal("accepted initialized instance", err)
				}
				actualToken, err := os.ReadFile(filepath.Join(s.Root, "setup-token.json"))
				if err != nil || !bytes.Equal(actualToken, token) {
					t.Fatal("setup credential changed", err)
				}
			})
		}
	}
}
func TestStorePreparationResumesVerifiedPartialFile(t *testing.T) {
	s, settings := storeFixture(t)
	s.prepareCheckpoint = func(stage string) error {
		if stage == "receipt" {
			return errors.New("interrupted")
		}
		return nil
	}
	if _, err := s.Prepare(settings, "admin"); err == nil {
		t.Fatal("expected injected interruption")
	}
	receipt, err := s.readPreparation()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(s.Root, "keys"), 0700); err != nil {
		t.Fatal(err)
	}
	part := receipt.Keyring[:len(receipt.Keyring)/2]
	temporary := filepath.Join(s.Root, "keys", "security-keyring.json.pending")
	if err = os.WriteFile(temporary, part, 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	state, err := reopened.Load()
	if err != nil || state != receipt.State {
		t.Fatal(state, err)
	}
	key, err := os.ReadFile(filepath.Join(s.Root, "keys", "security-keyring.json"))
	if err != nil || !bytes.Equal(key, receipt.Keyring) {
		t.Fatal("partial write did not resume same key", err)
	}
	if _, err = os.Lstat(temporary); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temporary key remains", err)
	}
}
func TestStorePreparationRejectsUnknownOrDifferentFiles(t *testing.T) {
	for _, target := range []string{"keys/security-keyring.json", "keys/security-keyring.json.pending", "revisions/unknown", "unrelated.sqlite"} {
		t.Run(target, func(t *testing.T) {
			s, settings := storeFixture(t)
			s.prepareCheckpoint = func(stage string) error {
				if stage == "receipt" {
					return errors.New("interrupted")
				}
				return nil
			}
			if _, err := s.Prepare(settings, "admin"); err == nil {
				t.Fatal("expected interruption")
			}
			path := filepath.Join(s.Root, target)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			original := []byte("unknown original bytes must survive")
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			restarted, err := OpenStore(s.Root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = restarted.Load(); err == nil {
				t.Fatal("resumed unknown data")
			}
			if _, err = restarted.Prepare(settings, "admin"); err == nil {
				t.Fatal("adopted unknown data")
			}
			actual, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(actual, original) {
				t.Fatal("overwrote unknown file", err)
			}
			if _, err = os.Lstat(filepath.Join(s.Root, "active.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("activated invalid preparation", err)
			}
		})
	}
}

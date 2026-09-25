package updater

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testFeed struct{ release updatefeed.Release }

func (f *testFeed) Check(context.Context) (updatefeed.Catalog, error) {
	return updatefeed.Catalog{ObservedAt: time.Now(), Releases: []updatefeed.Release{f.release}}, nil
}
func (f *testFeed) Download(_ context.Context, _ string, dir string) (updatefeed.Bundle, error) {
	return updatefeed.Bundle{Release: f.release, Directory: dir, Images: map[string]string{"core": "verified"}}, nil
}
func (f *testFeed) Probe(context.Context, updatefeed.SourceProfile, int64) (updatefeed.ProbeResult, error) {
	return updatefeed.ProbeResult{}, nil
}

type testRuntime struct {
	base    Baseline
	started []string
	opened  []string
	stopped []string
}

func (r *testRuntime) Baseline(context.Context) (Baseline, error)                       { return r.base, nil }
func (r *testRuntime) Revalidate(context.Context, updateprotocol.Actor, Baseline) error { return nil }
func (r *testRuntime) Drain(context.Context, string, updateprotocol.Actor) error        { return nil }
func (r *testRuntime) Stop(_ context.Context, g Generation) error {
	r.stopped = append(r.stopped, g.Generation)
	return nil
}
func (r *testRuntime) Checkpoint(context.Context, Generation, string) (string, error) {
	return "verified-checkpoint", nil
}
func (r *testRuntime) Candidate(_ context.Context, g Generation, b updatefeed.Bundle, _ string) (Generation, error) {
	g.Generation = "candidate"
	g.Version = b.Release.Version
	g.Previous = r.base.Generation
	return g, nil
}
func (r *testRuntime) Start(_ context.Context, g Generation) error {
	r.started = append(r.started, g.Generation)
	return nil
}
func (r *testRuntime) Verify(context.Context, Generation) error { return nil }
func (r *testRuntime) Open(_ context.Context, g Generation) error {
	r.opened = append(r.opened, g.Generation)
	return nil
}
func fixture(t *testing.T) (*Engine, *testRuntime, updateprotocol.Actor, Plan) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	r := &testRuntime{base: Baseline{InstanceID: "instance", Epoch: "epoch", Generation: "original", Version: "1.0.0", Platform: "linux/amd64", Schema: 12}}
	e := &Engine{Store: s, Runtime: r, Profile: updatefeed.SourceProfile{ID: "direct", Revision: 1, Enabled: true}, Feed: &testFeed{updatefeed.Release{ID: "system-1.0.1", Kind: "system", Version: "1.0.1", ManifestDigest: strings.Repeat("a", 64), Platforms: []string{"linux/amd64"}, FromVersions: []string{"1.0.0"}, SchemaMin: 12, SchemaMax: 12, TargetSchema: 12}}}
	if err = s.Put("active.json", Generation{Baseline: r.base}); err != nil {
		t.Fatal(err)
	}
	a := updateprotocol.Actor{ID: "owner", SecurityVersion: 2}
	p, err := e.Plan(context.Background(), a, "system-1.0.1", "original")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Download(context.Background(), uuid.NewString(), p.PlanID, p.Digest, a); err != nil {
		t.Fatal(err)
	}
	waitFinished(t, e)
	return e, r, a, p
}
func waitFinished(t *testing.T, e *Engine) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		done := e.active == "" && len(e.downloads) == 0
		e.mu.Unlock()
		if done {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("operation did not finish")
}
func TestCrashRecoveryEveryDurablePhase(t *testing.T) {
	for _, phase := range []string{"draining", "checkpointing", "migrating", "validating", "switching", "committed"} {
		t.Run(phase, func(t *testing.T) {
			e, r, a, p := fixture(t)
			e.Fault = func(at string) error {
				if at == phase {
					return ErrSimulatedCrash
				}
				return nil
			}
			id := uuid.NewString()
			if _, err := e.Apply(context.Background(), id, p.PlanID, p.Digest, a); err != nil {
				t.Fatal(err)
			}
			waitFinished(t, e)
			e.Fault = nil
			if err := e.RecoverPending(context.Background()); err != nil {
				t.Fatal(err)
			}
			o, err := e.Operation(id, a)
			if err != nil {
				t.Fatal(err)
			}
			var active Generation
			e.Store.Read("active.json", &active)
			if phase == "committed" {
				if active.Generation != "candidate" || o.Phase != "succeeded" || contains(r.started, "original") {
					t.Fatalf("postcommit lost data generation: %#v %#v", active, o)
				}
			} else if phase == "draining" {
				if active.Generation != "original" || o.Phase != "blocked" || len(r.started) != 0 {
					t.Fatalf("drain cancellation restarted business: %#v", o)
				}
			} else if active.Generation != "original" || o.Phase != "rolled_back" {
				t.Fatalf("precommit failed restore: %#v %#v", active, o)
			}
		})
	}
}
func TestPlanRawDigestAndOperationIdempotency(t *testing.T) {
	e, _, a, p := fixture(t)
	defer waitFinished(t, e)
	if _, err := e.readPlan(p.PlanID, strings.Repeat("b", 64), a); err == nil {
		t.Fatal("tampered digest accepted")
	}
	id := uuid.NewString()
	o, err := e.Download(context.Background(), id, p.PlanID, p.Digest, a)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.Download(context.Background(), id, p.PlanID, p.Digest, a)
	if err != nil || again.OperationID != o.OperationID {
		t.Fatal("idempotency lost")
	}
	other := a
	other.ID = "other"
	if _, err = e.Operation(id, other); err == nil {
		t.Fatal("cross owner read")
	}
	if _, _, err = e.begin(id, "apply", p, a); err == nil {
		t.Fatal("cross-kind reuse accepted")
	}
}
func TestPostCommitCorruptJournalNeverRestoresOldDatabase(t *testing.T) {
	e, r, a, p := fixture(t)
	e.Fault = func(at string) error {
		if at == "committed" {
			return ErrSimulatedCrash
		}
		return nil
	}
	id := uuid.NewString()
	e.Apply(context.Background(), id, p.PlanID, p.Digest, a)
	waitFinished(t, e)
	e.Fault = nil
	e.Store.PutBytes("operations/"+id+"/events.json", []byte("corrupt"))
	_ = e.RecoverPending(context.Background())
	if contains(r.started, "original") {
		t.Fatal("restored old database after commit high-water mark")
	}
}
func TestIPCNonceAndReadOnlyBoundary(t *testing.T) {
	e, _, _, _ := fixture(t)
	key := filepath.Join(t.TempDir(), "key")
	os.WriteFile(key, []byte(strings.Repeat("k", 64)), 0600)
	s := &Server{Engine: e, InstanceID: "instance", Epoch: "epoch", CredentialFile: key, ReadOnly: true}
	q := updateprotocol.Request{InstanceID: "instance", InstallationEpoch: "epoch", RequestID: uuid.NewString(), Action: "apply", Actor: updateprotocol.Actor{ID: "owner"}, Payload: json.RawMessage(`{}`), Nonce: uuid.NewString(), IssuedAt: time.Now().UTC().Format(time.RFC3339), ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339)}
	raw, _ := json.Marshal(q)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest("POST", "/v1/apply", bytes.NewReader(raw))
		req.Header.Set(SignatureHeader, sign([]byte(strings.Repeat("k", 64)), raw))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusConflict {
			t.Fatal("read-only or nonce bypass")
		}
	}
}
func TestProgressSingleUseScopeEpochAndKind(t *testing.T) {
	e, _, a, _ := fixture(t)
	p := &Progress{Engine: e, Epoch: "epoch"}
	id := uuid.NewString()
	v, err := p.Grant(id, a, "browser")
	if err != nil {
		t.Fatal(err)
	}
	ticket := v.(map[string]any)["progressTicket"].(string)
	session, err := p.Exchange(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Exchange(ticket); err == nil {
		t.Fatal("ticket replay")
	}
	token := session.(map[string]any)["capability"].(string)
	if _, err = p.Read(token, id, "agent"); err == nil {
		t.Fatal("browser credential accepted as machine")
	}
	if _, err = p.Read(token, uuid.NewString(), "browser"); err == nil {
		t.Fatal("cross operation")
	}
	p.Epoch = "new"
	if _, err = p.Read(token, id, "browser"); err == nil {
		t.Fatal("old epoch accepted")
	}
}
func TestCheckpointPreservesWALAndSource(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.sqlite")
	db, err := sql.Open("sqlite3", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec("PRAGMA journal_mode=WAL")
	if _, err = db.Exec("CREATE TABLE records(id INTEGER PRIMARY KEY,value TEXT);INSERT INTO records(value)VALUES('last-write')"); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "checkpoint.sqlite")
	if err = backupSQLite(context.Background(), source, target); err != nil {
		t.Fatal(err)
	}
	copy, err := sql.Open("sqlite3", target)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	var value string
	if err = copy.QueryRow("SELECT value FROM records").Scan(&value); err != nil || value != "last-write" {
		t.Fatalf("lost WAL transaction: %s %v", value, err)
	}
	if _, err = db.Exec("INSERT INTO records(value)VALUES('after')"); err != nil {
		t.Fatal(err)
	}
	var count int
	copy.QueryRow("SELECT count(*) FROM records").Scan(&count)
	if count != 1 {
		t.Fatal("checkpoint not isolated")
	}
}

func TestCheckpointOpensWithoutSidecarsOnReadOnlyDirectory(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.sqlite")
	db, err := sql.Open("sqlite3", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE records(value TEXT); INSERT INTO records(value) VALUES('new write before compatible rollback')"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "read-only-candidate")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "blog.sqlite")
	if err = backupSQLite(context.Background(), source, target); err != nil {
		t.Fatal(err)
	}
	header, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(header) < 20 || header[18] != 1 || header[19] != 1 {
		t.Fatal("standalone checkpoint still requires WAL sidecars")
	}
	var sourceMode string
	if err = db.QueryRow("PRAGMA journal_mode").Scan(&sourceMode); err != nil || sourceMode != "wal" {
		t.Fatal("source WAL configuration changed")
	}
	if err = os.Chmod(target, 0400); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700); _ = os.Chmod(target, 0600) })
	u := url.URL{Scheme: "file", Path: target, RawQuery: "mode=ro&_query_only=true"}
	probe, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	var value string
	if err = probe.QueryRow("SELECT value FROM records").Scan(&value); err != nil || value != "new write before compatible rollback" {
		t.Fatalf("read-only candidate lost latest committed data: %q %v", value, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err = os.Stat(target + suffix); !os.IsNotExist(err) {
			t.Fatal("read-only checkpoint created journal sidecar", suffix)
		}
	}
}

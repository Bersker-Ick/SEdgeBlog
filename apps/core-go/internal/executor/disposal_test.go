package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type disposalServer struct {
	mu          sync.Mutex
	records     map[string]runner.Record
	cancels     map[string]int
	submissions map[string]int
	ackFailures int
	terminal    bool
	output      []byte
}

func disposalFixture(t *testing.T) (*Manager, *disposalServer, string) {
	t.Helper()
	f := &disposalServer{records: map[string]runner.Record{}, cancels: map[string]int{}, submissions: map[string]int{}, output: []byte(`{"html":"<p>private preview</p>","warnings":[]}`)}
	h := sha256.Sum256(f.output)
	digest := hex.EncodeToString(h[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if strings.Contains(r.URL.Path, "/blobs/") {
			w.WriteHeader(201)
			return
		}
		if r.URL.Path == "/v2/tasks" {
			var req runner.Request
			if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
				t.Error(e)
				w.WriteHeader(400)
				return
			}
			f.submissions[req.Key()]++
			if _, ok := f.records[req.Key()]; !ok {
				v := runner.Record{Key: req.Key(), Request: req, State: runner.Queued}
				if f.terminal {
					v.State = runner.Succeeded
					v.OutputDigest = digest
					v.OutputSize = int64(len(f.output))
				}
				f.records[req.Key()] = v
			}
			json.NewEncoder(w).Encode(map[string]any{"data": f.records[req.Key()]})
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v2/tasks/"), "/")
		record, ok := f.records[parts[0]]
		if !ok {
			w.WriteHeader(404)
			return
		}
		action := ""
		if len(parts) > 1 {
			action = parts[1]
		}
		switch action {
		case "cancel":
			f.cancels[record.Key]++
			if record.State != runner.Succeeded {
				record.State = runner.Cancelled
				f.records[record.Key] = record
			}
		case "acknowledge":
			if f.ackFailures > 0 {
				f.ackFailures--
				w.WriteHeader(503)
				return
			}
		case "output":
			w.Header().Set("Content-Length", strconv.Itoa(len(f.output)))
			w.Header().Set("X-Content-SHA256", digest)
			w.Write(f.output)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": record})
	}))
	t.Cleanup(server.Close)
	client, e := New(Options{URL: server.URL, InstanceID: "preview-test", Token: strings.Repeat("p", 32)})
	if e != nil {
		t.Fatal(e)
	}
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	m := &Manager{DB: db, Root: t.TempDir(), Bindings: map[string]TemplateBinding{"render": {Client: client, ExecutorDigest: strings.Repeat("a", 64), ResourceRevision: strings.Repeat("b", 64), MaxInputBytes: 1 << 20, MaxOutputBytes: 1 << 20}}}
	input := filepath.Join(t.TempDir(), "input")
	if e = os.WriteFile(input, []byte("private preview input"), 0600); e != nil {
		t.Fatal(e)
	}
	return m, f, input
}
func assertPreviewReleased(t *testing.T, m *Manager, id string) {
	t.Helper()
	row, e := m.DB.One(context.Background(), "SELECT state,acknowledged FROM go_executor_tasks WHERE id=?", id)
	if e != nil || row.String("state") != "released" || !row.Bool("acknowledged") {
		t.Fatal("preview not released", row, e)
	}
	if _, e = os.Stat(filepath.Join(m.Root, id)); !os.IsNotExist(e) {
		t.Fatal("preview directory remains", e)
	}
	marker, e := m.DB.One(context.Background(), "SELECT 1 FROM go_executor_disposals WHERE executor_task_id=?", id)
	if e != nil || marker != nil {
		t.Fatal("cleanup marker remains", marker, e)
	}
}
func runDisposalBackground(t *testing.T, m *Manager, id string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		row, e := m.DB.One(context.Background(), "SELECT 1 FROM go_executor_disposals WHERE executor_task_id=?", id)
		if e != nil {
			t.Fatal(e)
		}
		if row == nil {
			assertPreviewReleased(t, m, id)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("background preview cleanup did not finish")
}
func TestAbandonedPreviewRetriesAcknowledgementAfterRestart(t *testing.T) {
	ctx := context.Background()
	m, f, input := disposalFixture(t)
	id, e := m.EnqueuePreview(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	ordinary, e := m.Enqueue(ctx, "render", input)
	if e != nil {
		t.Fatal(e)
	}
	if e = m.Reconcile(ctx, id); e != nil {
		t.Fatal(e)
	}
	if e = m.Reconcile(ctx, ordinary); e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	f.ackFailures = 1
	f.mu.Unlock()
	if e = m.AbandonPreview(ctx, id); e != nil {
		t.Fatal(e)
	}
	if e = m.Reconcile(ctx, id); e != nil {
		t.Fatal(e)
	}
	row, e := m.DB.One(ctx, "SELECT * FROM go_executor_tasks WHERE id=?", id)
	if e != nil || row.String("state") != "cancelled" || row.Bool("acknowledged") {
		t.Fatal(row, e)
	}
	if _, e = os.Stat(filepath.Join(m.Root, id)); e != nil {
		t.Fatal("unacknowledged evidence removed", e)
	}
	fresh := &Manager{DB: m.DB, Root: m.Root, Bindings: m.Bindings}
	runDisposalBackground(t, fresh, id)
	other, e := m.DB.One(ctx, "SELECT * FROM go_executor_tasks WHERE id=?", ordinary)
	if e != nil || other.String("state") != "submitted" {
		t.Fatal("ordinary durable task changed", other, e)
	}
	if _, e = os.Stat(filepath.Join(m.Root, ordinary)); e != nil {
		t.Fatal("ordinary input removed", e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancels[row.String("execution_key")] != 1 || f.submissions[row.String("execution_key")] != 1 || f.cancels[other.String("execution_key")] != 0 {
		t.Fatal("task identity or cancellation scope changed", f.cancels, f.submissions)
	}
}
func TestPreviewDeadlineRecoversAfterCrashWithoutDeferredAbandon(t *testing.T) {
	ctx := context.Background()
	m, _, input := disposalFixture(t)
	id, e := m.EnqueuePreview(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.DB.Exec(ctx, "UPDATE go_executor_disposals SET eligible_after=0 WHERE executor_task_id=?", id); e != nil {
		t.Fatal(e)
	}
	fresh := &Manager{DB: m.DB, Root: m.Root, Bindings: m.Bindings}
	runDisposalBackground(t, fresh, id)
}
func TestCompletedPreviewWithLostAckIsEventuallyReleased(t *testing.T) {
	ctx := context.Background()
	m, f, input := disposalFixture(t)
	f.terminal = true
	f.ackFailures = 1
	id, e := m.EnqueuePreview(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	output, e := m.Await(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	if b, e := os.ReadFile(output); e != nil || string(b) != string(f.output) {
		t.Fatal("consumer lost verified output", e)
	}
	if e = m.Release(ctx, id); e != nil {
		t.Fatal(e)
	}
	row, e := m.DB.One(ctx, "SELECT state,acknowledged FROM go_executor_tasks WHERE id=?", id)
	if e != nil || row.String("state") != "accepted" || row.Bool("acknowledged") {
		t.Fatal(row, e)
	}
	if e = m.AbandonPreview(ctx, id); e != nil {
		t.Fatal(e)
	}
	fresh := &Manager{DB: m.DB, Root: m.Root, Bindings: m.Bindings}
	runDisposalBackground(t, fresh, id)
}
func TestPreviewCleanupIgnoresStoredAbsoluteInputPath(t *testing.T) {
	ctx := context.Background()
	m, _, input := disposalFixture(t)
	id, e := m.EnqueuePreview(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	foreign := filepath.Join(t.TempDir(), "foreign-secret")
	if e = os.WriteFile(foreign, []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='released',acknowledged=1,input_path=?,output_path=? WHERE id=?", foreign, foreign, id); e != nil {
		t.Fatal(e)
	}
	if e = m.AbandonPreview(ctx, id); e != nil {
		t.Fatal(e)
	}
	if e = m.Reconcile(ctx, id); e != nil {
		t.Fatal(e)
	}
	assertPreviewReleased(t, m, id)
	if b, e := os.ReadFile(foreign); e != nil || string(b) != "keep" {
		t.Fatal("foreign file changed", e)
	}
}

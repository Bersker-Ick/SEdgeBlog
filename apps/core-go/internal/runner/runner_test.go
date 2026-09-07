package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

func hashBytes(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func frame(b []byte) []byte {
	h, _ := json.Marshal(OutputHeader{SchemaVersion: 2, Size: int64(len(b)), SHA256: hashBytes(b)})
	return append(append(h, '\n'), b...)
}

type fakeEngine struct {
	mu         sync.Mutex
	containers map[string]Container
	outputs    map[string][]byte
	starts     int
	creates    int
	removed    int
	hold       bool
	done       chan struct{}
	inspectErr error
}

func newFake() *fakeEngine {
	return &fakeEngine{containers: map[string]Container{}, outputs: map[string][]byte{}, done: make(chan struct{})}
}
func (f *fakeEngine) Create(_ context.Context, r Record) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	f.containers[r.Container] = Container{Exists: true, Status: "created", Labels: Labels(r)}
	return nil
}
func (f *fakeEngine) Inspect(_ context.Context, n string) (Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.containers[n], f.inspectErr
}
func (f *fakeEngine) Start(ctx context.Context, r Record, in io.Reader, out io.Writer) error {
	f.mu.Lock()
	f.starts++
	v := f.containers[r.Container]
	v.Status = "running"
	f.containers[r.Container] = v
	hold := f.hold
	f.mu.Unlock()
	if hold {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.done:
		}
	}
	b, e := io.ReadAll(in)
	if e != nil {
		return e
	}
	payload := frame(b)
	f.mu.Lock()
	v = f.containers[r.Container]
	v.Status = "exited"
	v.ExitCode = 0
	f.containers[r.Container] = v
	f.outputs[r.Container] = payload
	f.mu.Unlock()
	_, e = out.Write(payload)
	return e
}
func (f *fakeEngine) Wait(ctx context.Context, n string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-f.done:
		return nil
	}
}
func (f *fakeEngine) Output(_ context.Context, n string, w io.Writer, limit int64) error {
	f.mu.Lock()
	b := append([]byte{}, f.outputs[n]...)
	f.mu.Unlock()
	_, e := w.Write(b)
	return e
}
func (f *fakeEngine) Remove(_ context.Context, n string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.containers, n)
	f.removed++
	return nil
}
func setup(t *testing.T) (*Controller, *fakeEngine, Config) {
	t.Helper()
	r, e := resources.Resolve([]byte("profile: compact"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	cfg := Config{Root: t.TempDir(), Resources: r, Templates: map[string]Template{"build": {Image: "sha256:" + strings.Repeat("a", 64), ExecutorDigest: strings.Repeat("b", 64)}}, Tokens: map[string]string{"site-a": strings.Repeat("x", 32), "site-b": strings.Repeat("y", 32)}}
	f := newFake()
	c, e := Open(cfg, f)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = c.Close() })
	if e = c.RegisterEpoch("site-a", "epoch-1", ""); e != nil {
		t.Fatal(e)
	}
	return c, f, cfg
}
func request(t *testing.T, c *Controller, body []byte) Request {
	t.Helper()
	d := hashBytes(body)
	if e := c.PutBlob("site-a", d, int64(len(body)), bytes.NewReader(body)); e != nil {
		t.Fatal(e)
	}
	return Request{SchemaVersion: 2, InstanceID: "site-a", ExecutionEpoch: "epoch-1", JobID: "job-1", Attempt: 1, Fence: 1, Kind: "build", InputDigest: d, ExecutorDigest: strings.Repeat("b", 64), ResourceRevision: c.cfg.Resources.Revision()}
}
func startLoop(t *testing.T, c *Controller) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	return func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Run did not stop")
		}
	}
}
func awaitState(t *testing.T, c *Controller, key string, state State) Record {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		r, e := c.Get("site-a", key)
		if e != nil {
			t.Fatal(e)
		}
		if r.State == state {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := c.Get("site-a", key)
	t.Fatalf("state %s wanted %s; error=%s", r.State, state, r.ErrorCode)
	return r
}

func TestExecutionIdentityFenceAndEpoch(t *testing.T) {
	c, _, _ := setup(t)
	req := request(t, c, []byte("content"))
	r, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	req.Fence = 2
	r2, e := c.Submit(req)
	if e != nil || r.Key != r2.Key {
		t.Fatal("fence created another execution", e)
	}
	req.Fence = 1
	if _, e = c.Submit(req); e == nil {
		t.Fatal("stale fence accepted")
	}
	if _, e = c.Cancel(context.Background(), "site-a", r.Key, "epoch-1", 1); e == nil {
		t.Fatal("old owner cancelled")
	}
	if e = c.RegisterEpoch("site-a", "epoch-2", "epoch-1"); e == nil {
		t.Fatal("epoch change bypassed pending task")
	}
	if _, e = c.Get("site-b", r.Key); e == nil {
		t.Fatal("cross-instance receipt readable")
	}
	if _, e = c.Cancel(context.Background(), "site-a", r.Key, "epoch-1", 2); e != nil {
		t.Fatal(e)
	}
	if e = c.RegisterEpoch("site-a", "epoch-2", "epoch-1"); e != nil {
		t.Fatal(e)
	}
	if e = c.RegisterEpoch("site-a", "epoch-1", ""); e == nil {
		t.Fatal("old process restored old epoch")
	}
	if _, e = c.Submit(req); e == nil {
		t.Fatal("old epoch submit accepted")
	}
}
func TestCompleteBinaryExecutionAndDuplicate(t *testing.T) {
	c, f, _ := setup(t)
	body := make([]byte, 256)
	for i := range body {
		body[i] = byte(i)
	}
	req := request(t, c, body)
	r, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	stop := startLoop(t, c)
	defer stop()
	r = awaitState(t, c, r.Key, Succeeded)
	file, _, e := c.Output("site-a", r.Key)
	if e != nil {
		t.Fatal(e)
	}
	actual, _ := io.ReadAll(file)
	file.Close()
	if !bytes.Equal(actual, body) {
		t.Fatal("binary output changed")
	}
	if _, e = c.Submit(req); e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.starts != 1 || f.creates != 1 {
		t.Fatalf("duplicate executed: %d %d", f.starts, f.creates)
	}
}
func TestRestartAdoptsExitedContainerWithoutSecondStart(t *testing.T) {
	c, f, cfg := setup(t)
	body := []byte("durable output")
	r, e := c.Submit(request(t, c, body))
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	r.State = Running
	r.StartedAt = &now
	c.mu.Lock()
	e = c.saveLocked(r)
	c.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	f.containers[r.Container] = Container{Exists: true, Status: "exited", ExitCode: 0, Labels: Labels(r)}
	f.outputs[r.Container] = frame(body)
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	next, e := Open(cfg, f)
	if e != nil {
		t.Fatal(e)
	}
	defer next.Close()
	stop := startLoop(t, next)
	defer stop()
	awaitState(t, next, r.Key, Succeeded)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.starts != 0 || f.creates != 0 {
		t.Fatal("recovery restarted execution")
	}
}
func TestRestartMissingContainerIsUnknown(t *testing.T) {
	c, f, cfg := setup(t)
	r, e := c.Submit(request(t, c, []byte("input")))
	if e != nil {
		t.Fatal(e)
	}
	r.State = Creating
	c.mu.Lock()
	e = c.saveLocked(r)
	c.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	next, e := Open(cfg, f)
	if e != nil {
		t.Fatal(e)
	}
	defer next.Close()
	stop := startLoop(t, next)
	defer stop()
	awaitState(t, next, r.Key, Unknown)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.creates != 0 {
		t.Fatal("uncertain attempt recreated")
	}
}
func TestMemoryAdmissionAndCancellation(t *testing.T) {
	c, f, _ := setup(t)
	f.hold = true
	r1, e := c.Submit(request(t, c, []byte("a")))
	if e != nil {
		t.Fatal(e)
	}
	req := request(t, c, []byte("b"))
	req.JobID = "job-2"
	r2, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	stop := startLoop(t, c)
	defer stop()
	awaitState(t, c, r1.Key, Running)
	time.Sleep(250 * time.Millisecond)
	other, _ := c.Get("site-a", r2.Key)
	if other.State != Queued {
		t.Fatal("two 1GiB builds exceeded compact pool")
	}
	if _, e = c.Cancel(context.Background(), "site-a", r1.Key, "epoch-1", 1); e != nil {
		t.Fatal(e)
	}
	awaitState(t, c, r1.Key, Cancelled)
}
func TestBlobStreamingRejectsMismatchAndStorageBudget(t *testing.T) {
	c, _, _ := setup(t)
	body := []byte("good")
	if e := c.PutBlob("site-a", hashBytes(body), 4, strings.NewReader("evil")); e == nil {
		t.Fatal("mismatch accepted")
	}
	if _, e := os.Stat(c.blobPath("site-a", hashBytes(body))); !os.IsNotExist(e) {
		t.Fatal("invalid blob persisted")
	}
	if e := c.PutBlob("../other", hashBytes(body), 4, bytes.NewReader(body)); e == nil {
		t.Fatal("unsafe instance accepted")
	}
	c.cfg.MaxRetainedBytes = 3
	if e := c.PutBlob("site-a", hashBytes(body), 4, bytes.NewReader(body)); e == nil {
		t.Fatal("storage budget ignored")
	}
}
func TestFramingRejectsTruncationTailAndWrongDigest(t *testing.T) {
	valid := frame([]byte("hello"))
	badDigest := append([]byte{}, valid...)
	badDigest[len(badDigest)-1] = 'x'
	for _, payload := range [][]byte{valid[:len(valid)-1], append(append([]byte{}, valid...), 'x'), badDigest, []byte("{}\n"), bytes.Repeat([]byte("x"), 1025)} {
		r, e := newReceiver(filepath.Join(t.TempDir(), "out"), 1024)
		if e != nil {
			t.Fatal(e)
		}
		_, e = r.Write(payload)
		if e == nil {
			_, e = r.commit()
		}
		r.abort()
		if e == nil {
			t.Fatal("invalid output became success")
		}
	}
}
func TestHTTPInstanceAuthenticationAndUnknownFields(t *testing.T) {
	c, _, _ := setup(t)
	h := c.Handler()
	req := httptest.NewRequest(http.MethodGet, "/v2/health", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/v2/instances/site-b/epochs", strings.NewReader(`{"executionEpoch":"epoch-b","previousEpoch":""}`))
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 32))
	req.Header.Set("X-Sedge-Instance", "site-a")
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	r := request(t, c, []byte("test"))
	b, _ := json.Marshal(r)
	b = append(b[:len(b)-1], []byte(`,"command":"rm -rf /"}`)...)
	req = httptest.NewRequest(http.MethodPost, "/v2/tasks", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 32))
	req.Header.Set("X-Sedge-Instance", "site-a")
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestStateLockAndForbiddenDockerArguments(t *testing.T) {
	c, f, cfg := setup(t)
	if other, e := Open(cfg, f); e == nil {
		other.Close()
		t.Fatal("second controller acquired same directory")
	}
	r, e := c.Submit(request(t, c, []byte("x")))
	if e != nil {
		t.Fatal(e)
	}
	args, e := DockerArguments(r)
	if e != nil {
		t.Fatal(e)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--network none", "--read-only", "--cap-drop=ALL", "--log-driver=local", "--memory-swap", "--pull=never"} {
		if !strings.Contains(joined, want) {
			t.Fatal("missing isolation", want)
		}
	}
	if strings.Contains(joined, "--volume") || strings.Contains(joined, "--entrypoint") || strings.Contains(joined, "--privileged") {
		t.Fatal("unsafe docker args")
	}
	r.Image = "node:latest"
	if _, e = DockerArguments(r); e == nil {
		t.Fatal("floating image accepted")
	}
}

func TestAcknowledgementReleasesBytesButRetainsExecutionIdentity(t *testing.T) {
	c, f, cfg := setup(t)
	req := request(t, c, []byte("keep until core commit"))
	r, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	stop := startLoop(t, c)
	r = awaitState(t, c, r.Key, Succeeded)
	stop()
	if e = c.RegisterEpoch("site-a", "epoch-2", "epoch-1"); e == nil {
		t.Fatal("unacknowledged result lost at epoch transition")
	}
	if _, e = c.Acknowledge("site-a", r.Key, "epoch-1", 1, strings.Repeat("a", 64)); e == nil {
		t.Fatal("wrong output accepted")
	}
	if _, e = c.Acknowledge("site-a", r.Key, "epoch-1", 1, r.OutputDigest); e != nil {
		t.Fatal(e)
	}
	if _, _, e = c.Output("site-a", r.Key); e == nil {
		t.Fatal("released output still served")
	}
	if _, e = os.Stat(c.blobPath("site-a", req.InputDigest)); !os.IsNotExist(e) {
		t.Fatal("unreferenced input not released")
	}
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	next, e := Open(cfg, f)
	if e != nil {
		t.Fatal(e)
	}
	defer next.Close()
	again, e := next.Submit(req)
	if e != nil || !again.ArtifactsReleased || again.State != Succeeded {
		t.Fatal("acknowledged attempt resurrected", e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.starts != 1 {
		t.Fatal("ack led to re-execution")
	}
}

func TestRecoveryOOMAndTimeoutAreNotSuccess(t *testing.T) {
	for _, mode := range []string{"oom", "timeout", "ownership"} {
		t.Run(mode, func(t *testing.T) {
			c, f, _ := setup(t)
			r, e := c.Submit(request(t, c, []byte("task")))
			if e != nil {
				t.Fatal(e)
			}
			now := time.Now().UTC()
			r.State = Running
			r.StartedAt = &now
			v := Container{Exists: true, Status: "exited", Labels: Labels(r)}
			want := Failed
			switch mode {
			case "oom":
				v.OOMKilled = true
				v.ExitCode = 137
			case "timeout":
				past := now.Add(-11 * time.Minute)
				r.StartedAt = &past
				v.FinishedAt = now
			case "ownership":
				v.Labels = map[string]string{"org.sedge.instance": "other"}
				want = Unknown
			}
			c.mu.Lock()
			e = c.saveLocked(r)
			c.mu.Unlock()
			if e != nil {
				t.Fatal(e)
			}
			f.containers[r.Container] = v
			f.outputs[r.Container] = frame([]byte("task"))
			stop := startLoop(t, c)
			defer stop()
			result := awaitState(t, c, r.Key, want)
			if mode == "oom" && result.ErrorCode != "EXECUTION_OOM" {
				t.Fatal(result.ErrorCode)
			}
			if mode == "timeout" && result.ErrorCode != "EXECUTION_TIMEOUT" {
				t.Fatal(result.ErrorCode)
			}
			if mode == "ownership" {
				f.mu.Lock()
				defer f.mu.Unlock()
				if f.removed != 0 {
					t.Fatal("removed another instance container")
				}
			}
		})
	}
}

func TestUnremovedTerminalContainerStillReservesBudget(t *testing.T) {
	c, engine, _ := setup(t)
	req := request(t, c, []byte("reserved"))
	old, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	c.mu.Lock()
	old.State = Failed
	old.NextCheckAt = time.Now().Add(time.Hour)
	e = c.saveLocked(old)
	memory, _ := c.allReservationsLocked()
	c.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	if memory != int64(old.Limits.Memory) {
		t.Fatal("failed container budget released before removal")
	}
	req.JobID = "second"
	next, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	if e = c.tick(context.Background()); e != nil {
		t.Fatal(e)
	}
	record, e := c.Get(req.InstanceID, next.Key)
	if e != nil || record.State != Queued {
		t.Fatal("new task admitted while failed container still reserved", record.State, e)
	}
	engine.mu.Lock()
	creates := engine.creates
	engine.mu.Unlock()
	if creates != 0 {
		t.Fatal("overlapping container created")
	}
}

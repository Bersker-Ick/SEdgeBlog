package executor

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUploadResumeKeepsIdentityAndSeparatesSecrets(t *testing.T) {
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var mu sync.Mutex
	var record runner.Record
	submissions := 0
	secrets := 0
	loseResponse := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("k", 32) || r.Header.Get("X-Sedge-Instance") != "synthetic" {
			t.Error("missing caller identity")
		}
		switch {
		case strings.Contains(r.URL.Path, "/blobs/"):
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "synthetic-secret") {
				t.Error("secret leaked in input")
			}
			w.WriteHeader(201)
		case r.URL.Path == "/v2/tasks":
			var request runner.Request
			json.NewDecoder(r.Body).Decode(&request)
			submissions++
			if record.Key != "" && record.Request != request {
				t.Error("resume changed frozen request")
			}
			record = runner.Record{Key: request.Key(), Request: request, State: runner.Queued}
			if loseResponse {
				loseResponse = false
				w.WriteHeader(503)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"data": record})
		case strings.HasSuffix(r.URL.Path, "/secrets"):
			var v runner.SecretRequest
			if json.NewDecoder(r.Body).Decode(&v) != nil {
				t.Error("invalid secret JSON")
			}
			secrets++
			if v.SecretRef != "job-secret" || v.ExecutionEpoch != record.Request.ExecutionEpoch || v.Fence != record.Request.Fence || !strings.Contains(string(v.Credentials), "synthetic-secret") {
				t.Error("secret identity mismatch")
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"accepted": true}})
		default:
			json.NewEncoder(w).Encode(map[string]any{"data": record})
		}
	}))
	defer server.Close()
	client, e := New(Options{URL: server.URL, InstanceID: "synthetic", Token: strings.Repeat("k", 32)})
	if e != nil {
		t.Fatal(e)
	}
	binding := TemplateBinding{Client: client, ExecutorDigest: strings.Repeat("a", 64), ResourceRevision: strings.Repeat("b", 64), MaxOutputBytes: 2 << 20}
	manager := &Manager{DB: db, Root: t.TempDir(), Bindings: map[string]TemplateBinding{"upload": binding}}
	manager.ResolveUploadSecrets = func(context.Context, runner.Request) (json.RawMessage, time.Time, error) {
		return json.RawMessage(`{"storage":{"accessKeyId":"synthetic","secretAccessKey":"synthetic-secret"}}`), time.Now().Add(time.Hour), nil
	}
	input := filepath.Join(t.TempDir(), "input")
	os.WriteFile(input, []byte("nonsecret bytes"), 0600)
	id, e := manager.EnqueueUploadLinked(ctx, input, "object-store", "job-secret", nil)
	if e != nil {
		t.Fatal(e)
	}
	if manager.Reconcile(ctx, id) == nil {
		t.Fatal("lost submit response must remain pending")
	}
	row, _ := db.One(ctx, "SELECT * FROM go_executor_tasks WHERE id=?", id)
	if row.String("state") != "queued" {
		t.Fatal("ambiguous submission changed state")
	}
	// A fresh manager resumes the same durable key after a process restart.
	fresh := &Manager{DB: db, Root: manager.Root, Bindings: manager.Bindings, ResolveUploadSecrets: manager.ResolveUploadSecrets}
	if e = fresh.Reconcile(ctx, id); e != nil {
		t.Fatal(e)
	}
	row, _ = db.One(ctx, "SELECT * FROM go_executor_tasks WHERE id=?", id)
	if row.String("upload_policy_ref") != "object-store" || row.String("secret_ref") != "job-secret" || strings.Contains(row.String("receipt"), "synthetic-secret") {
		t.Fatal("durable receipt contains wrong references or secret")
	}
	mu.Lock()
	if submissions != 2 || secrets != 1 {
		t.Error("unexpected requests", submissions, secrets)
	}
	mu.Unlock()
	files, _ := os.ReadDir(manager.Root)
	before := len(files)
	_, e = manager.EnqueueUploadLinked(ctx, input, "object-store", "another-secret", func(context.Context, string) error { return errors.New("link rejected") })
	if e == nil {
		t.Fatal("link failure ignored")
	}
	files, _ = os.ReadDir(manager.Root)
	if len(files) != before {
		t.Fatal("rolled back task leaked input")
	}
	row, _ = db.One(ctx, "SELECT count(*) n FROM go_executor_tasks")
	if row.Int("n") != 1 {
		t.Fatal("link failure left task")
	}
}

func TestControlCallsAreBoundedAndStreamingKeepsCallerContext(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/blobs/") {
			w.WriteHeader(201)
			return
		}
		// A control call that never answers must fail on its own deadline.
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer server.Close()
	client, e := New(Options{URL: server.URL, InstanceID: "synthetic", Token: strings.Repeat("k", 32), ControlTimeout: 50 * time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	started := time.Now()
	if _, e = client.Get(ctx, "synthetic-key"); e == nil || !strings.Contains(e.Error(), "timed out") {
		t.Fatal("missing control timeout", e)
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("control call ignored its deadline")
	}
	// Streaming uploads keep the caller's context instead of the control budget.
	input := filepath.Join(t.TempDir(), "input")
	if e = os.WriteFile(input, []byte("payload"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = client.PutFile(ctx, input); e != nil {
		t.Fatal("streaming upload was aborted by the control timeout", e)
	}
}

func TestAttemptContextKeepsCallerDeadlineAndBoundsBackgroundWork(t *testing.T) {
	bounded, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	attempt, release := AttemptContext(bounded)
	defer release()
	if attempt != bounded {
		t.Fatal("caller deadline was replaced")
	}
	bare, release := AttemptContext(context.Background())
	defer release()
	if _, ok := bare.Deadline(); !ok {
		t.Fatal("unbounded background work stayed unbounded")
	}
}

package uploads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
	"io"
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

func TestDurableEncryptedTransferReplayAndRevokedOwner(t *testing.T) {
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	output := []byte(`{"schemaVersion":1,"verified":true}`)
	digest := sha256.Sum256(output)
	var mu sync.Mutex
	records := map[string]runner.Record{}
	submissions := 0
	secretPuts := 0
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(r.URL.Path, "/blobs/") {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "synthetic-private-secret") {
				t.Error("plaintext in input")
			}
			w.WriteHeader(201)
			return
		}
		if r.URL.Path == "/v2/tasks" {
			var request runner.Request
			json.NewDecoder(r.Body).Decode(&request)
			submissions++
			record, exists := records[request.Key()]
			if !exists {
				record = runner.Record{Request: request, Key: request.Key(), State: runner.Queued}
				records[record.Key] = record
			}
			json.NewEncoder(w).Encode(map[string]any{"data": record})
			return
		}
		parts := strings.Split(r.URL.Path, "/")
		key := ""
		if len(parts) > 3 {
			key = parts[3]
		}
		record := records[key]
		switch {
		case strings.HasSuffix(r.URL.Path, "/secrets"):
			var v runner.SecretRequest
			json.NewDecoder(r.Body).Decode(&v)
			secretPuts++
			if !strings.Contains(string(v.Credentials), "synthetic-private-secret") {
				t.Error("missing independent credentials")
			}
			row, e := db.One(ctx, "SELECT secret_ciphertext,secret_key_id FROM go_upload_tasks WHERE executor_task_id=?", record.Request.JobID)
			if e != nil || row.String("secret_ciphertext") == "" || strings.Contains(row.String("secret_ciphertext"), "synthetic-private-secret") {
				t.Error("credentials not encrypted", e)
			}
			record.State = runner.Succeeded
			record.OutputSize = int64(len(output))
			record.OutputDigest = hex.EncodeToString(digest[:])
			records[key] = record
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"accepted": true}})
		case strings.HasSuffix(r.URL.Path, "/output"):
			w.Header().Set("X-Content-SHA256", record.OutputDigest)
			w.Header().Set("Content-Length", strconv.Itoa(len(output)))
			w.Write(output)
		default:
			json.NewEncoder(w).Encode(map[string]any{"data": record})
		}
	}))
	defer service.Close()
	client, e := executor.New(executor.Options{URL: service.URL, InstanceID: "fixture", Token: strings.Repeat("x", 32)})
	if e != nil {
		t.Fatal(e)
	}
	manager := &executor.Manager{DB: db, Root: t.TempDir(), Bindings: map[string]executor.TemplateBinding{"upload": {Client: client, ExecutorDigest: strings.Repeat("a", 64), ResourceRevision: strings.Repeat("b", 64), MaxInputBytes: 603 << 20, MaxOutputBytes: 2 << 20}}}
	ring := security.Keyring{Active: "synthetic-key", Keys: map[string][]byte{"synthetic-key": []byte(strings.Repeat("s", 32))}}
	s := &Service{DB: db, Executors: manager, Root: t.TempDir(), Keyring: func(context.Context) (security.Keyring, error) { return ring, nil }, Policies: map[string][]string{"test": {"objects.example:443"}}}
	manager.ResolveUploadSecrets = s.ResolveSecrets
	source := filepath.Join(t.TempDir(), "source")
	os.WriteFile(source, []byte("source"), 0600)
	hash := sha256.Sum256([]byte("source"))
	config := storage.Config{Endpoint: "https://objects.example", Bucket: "bucket", ForcePathStyle: true}
	v := Request{Key: "asset:one", Plan: uploadtask.Plan{SchemaVersion: 1, Operation: "storage-object", Storage: &uploadtask.StoragePlan{Driver: "s3", Config: config, Identity: storage.Identity("s3", config), Key: "object", Expected: storage.Object{Owner: "file", Size: 6, SHA256: hex.EncodeToString(hash[:])}}}, Source: source, Secrets: uploadtask.Secrets{Storage: storage.Credentials{AccessKeyID: "synthetic", SecretAccessKey: "synthetic-private-secret"}}, Expires: time.Now().Add(time.Hour), Guard: func(context.Context) error { return nil }}
	result, e := s.Execute(ctx, v)
	if e != nil || !result.Verified {
		t.Fatal(result, e)
	}
	row, _ := db.One(ctx, "SELECT * FROM go_upload_tasks WHERE task_key=?", v.Key)
	if row.String("secret_ciphertext") != "" || row.String("result_json") == "" {
		t.Fatal("successful receipt did not erase temporary secret")
	}
	result, e = s.Execute(ctx, v)
	if e != nil || !result.Verified {
		t.Fatal("durable result replay", e)
	}
	mu.Lock()
	if submissions != 1 || secretPuts != 1 {
		t.Error("replayed side effect", submissions, secretPuts)
	}
	mu.Unlock()
	v.Plan.Storage.Key = "different"
	if _, e = s.Execute(ctx, v); e == nil {
		t.Fatal("changed frozen object accepted")
	}
	v.Key = "asset:two"
	v.Guard = func(context.Context) error { return errors.New("revoked") }
	if _, e = s.Execute(ctx, v); e == nil {
		t.Fatal("revoked caller queued transfer")
	}
	row, _ = db.One(ctx, "SELECT count(*) n FROM go_upload_tasks")
	if row.Int("n") != 1 {
		t.Fatal("revoked caller left task")
	}
	// A manager cannot restore a secret for an upload without an active business owner.
	task, _ := db.One(ctx, "SELECT id FROM go_executor_tasks LIMIT 1")
	if _, _, e = s.ResolveSecrets(ctx, runner.Request{JobID: task.String("id")}); e == nil {
		t.Fatal("ownerless replay obtained credentials")
	}
}

package searchsubmit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func testService(t *testing.T) (*Service, *database.Store, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(filepath.Join(dataDir, "blog.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return &Service{DB: store, DataDir: dataDir}, store, root
}

func writeCredential(t *testing.T, root, name, value string) {
	t.Helper()
	dir := filepath.Join(root, "credentials", "search")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedRelease(t *testing.T, store *database.Store, id string, generation int64, bundle string) {
	t.Helper()
	if _, err := store.Exec(context.Background(), "INSERT INTO releases(id,generation,bundle,created_at,state,targets) VALUES(?,?,?,?,'built','[]')",
		id, generation, bundle, database.Now()); err != nil {
		t.Fatal(err)
	}
}

func releaseBundle(siteURL string, contents ...bundleContent) string {
	encoded, _ := json.Marshal(map[string]any{
		"settings": map[string]any{"siteUrl": siteURL},
		"contents": contents,
	})
	return string(encoded)
}

func enable(t *testing.T, svc *Service, settings Settings) {
	t.Helper()
	settings.Enabled = true
	if _, _, err := svc.SaveSettings(context.Background(), settings, 0); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueueIsIdempotentPerEngine(t *testing.T) {
	svc, store, _ := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true, EngineIndexNow: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	for i := 0; i < 2; i++ {
		if err := svc.Enqueue(context.Background(), "r1"); err != nil {
			t.Fatal(err)
		}
	}
	row, err := store.One(context.Background(), "SELECT count(*) n FROM search_submissions WHERE release_id='r1'")
	if err != nil {
		t.Fatal(err)
	}
	if row.Int("n") != 2 {
		t.Fatalf("want one row per enabled engine, got %d", row.Int("n"))
	}
}

func TestEnqueueSkipsWhenDisabledOrUnchanged(t *testing.T) {
	svc, store, _ := testService(t)
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	row, _ := store.One(context.Background(), "SELECT count(*) n FROM search_submissions")
	if row.Int("n") != 0 {
		t.Fatal("disabled push must not queue anything")
	}

	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	seedRelease(t, store, "r0", 10, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	seedRelease(t, store, "r2", 11, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r2"); err != nil {
		t.Fatal(err)
	}
	row, _ = store.One(context.Background(), "SELECT count(*) n FROM search_submissions WHERE release_id='r2'")
	if row.Int("n") != 0 {
		t.Fatal("a release with no changed content must not queue")
	}
}

func TestRunOneSendsAndRecordsResult(t *testing.T) {
	svc, store, root := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	writeCredential(t, root, "baidu.token", "token-1")
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		_, _ = w.Write([]byte(`{"success":1,"remain":9}`))
	}))
	defer srv.Close()
	svc.Endpoints = map[Engine]string{EngineBaidu: srv.URL + "/urls"}

	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/archives/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	worked, err := svc.RunOne(context.Background(), "owner", nil)
	if err != nil || !worked {
		t.Fatalf("expected work, got %v %v", worked, err)
	}
	if body != "https://blog.example.com/archives/a" {
		t.Fatalf("unexpected pushed body %q", body)
	}
	row, _ := store.One(context.Background(), "SELECT state,submitted,status_code,attempts,message FROM search_submissions WHERE release_id='r1'")
	if row.String("state") != "succeeded" || row.Int("submitted") != 1 || row.Int("status_code") != 200 {
		t.Fatalf("unexpected row %+v", row)
	}
	if row.Int("attempts") != 1 {
		t.Fatalf("attempts should be 1, got %d", row.Int("attempts"))
	}
}

func TestRunOneRetriesTransientAndStopsAtCeiling(t *testing.T) {
	svc, store, root := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	writeCredential(t, root, "baidu.token", "token-1")
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	svc.Endpoints = map[Engine]string{EngineBaidu: srv.URL + "/urls"}
	frozen := time.Unix(1_800_000_000, 0)
	nowFunc = func() time.Time { return frozen }
	defer func() { nowFunc = time.Now }()

	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		if _, err := svc.RunOne(context.Background(), "owner", nil); err != nil {
			t.Fatal(err)
		}
		row, _ := store.One(context.Background(), "SELECT state,attempts,next_attempt FROM search_submissions WHERE release_id='r1'")
		if attempt < MaxAttempts {
			if row.String("state") != "queued" || row.Int("next_attempt") <= frozen.UnixMilli() {
				t.Fatalf("attempt %d should back off, got %+v", attempt, row)
			}
			// Move past the backoff window without waiting.
			if _, err := store.Exec(context.Background(), "UPDATE search_submissions SET next_attempt=0 WHERE release_id='r1'"); err != nil {
				t.Fatal(err)
			}
		} else if row.String("state") != "failed" {
			t.Fatalf("after %d attempts state should be failed, got %s", MaxAttempts, row.String("state"))
		}
	}
	if calls != MaxAttempts {
		t.Fatalf("want %d calls, got %d", MaxAttempts, calls)
	}
}

func TestRunOneDoesNotRetryClientErrors(t *testing.T) {
	svc, store, root := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	writeCredential(t, root, "baidu.token", "bad")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":401,"message":"token is not valid"}`))
	}))
	defer srv.Close()
	svc.Endpoints = map[Engine]string{EngineBaidu: srv.URL + "/urls"}
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := svc.RunOne(context.Background(), "owner", nil); err != nil {
			t.Fatal(err)
		}
	}
	row, _ := store.One(context.Background(), "SELECT state,attempts FROM search_submissions WHERE release_id='r1'")
	if row.String("state") != "failed" || row.Int("attempts") != 1 {
		t.Fatalf("4xx must fail on the first attempt, got %+v", row)
	}
}

func TestRunOneSkipsWhenCredentialsMissing(t *testing.T) {
	svc, store, _ := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineIndexNow: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunOne(context.Background(), "owner", nil); err != nil {
		t.Fatal(err)
	}
	row, _ := store.One(context.Background(), "SELECT state,message FROM search_submissions WHERE release_id='r1'")
	if row.String("state") != "skipped" || !strings.Contains(row.String("message"), "indexnow.key") {
		t.Fatalf("missing credentials must be reported, got %+v", row)
	}
}

func TestRunOneSkipsAfterChannelDisabled(t *testing.T) {
	svc, store, root := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	writeCredential(t, root, "baidu.token", "token-1")
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	// Turn everything off after queueing: the run must not send.
	if _, _, err := svc.SaveSettings(context.Background(), Settings{}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunOne(context.Background(), "owner", nil); err != nil {
		t.Fatal(err)
	}
	row, _ := store.One(context.Background(), "SELECT state FROM search_submissions WHERE release_id='r1'")
	if row.String("state") != "skipped" {
		t.Fatalf("disabled channel should skip, got %s", row.String("state"))
	}
}

func TestRetryResetsFailedSubmission(t *testing.T) {
	svc, store, _ := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com", bundleContent{ID: "a", Path: "/a", Revision: 1}))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Exec(context.Background(), "UPDATE search_submissions SET state='failed',attempts=3 WHERE release_id='r1'"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Retry(context.Background(), "r1", ""); err != nil {
		t.Fatal(err)
	}
	row, _ := store.One(context.Background(), "SELECT state,attempts FROM search_submissions WHERE release_id='r1'")
	if row.String("state") != "queued" || row.Int("attempts") != 0 {
		t.Fatalf("retry should requeue, got %+v", row)
	}
	if err := svc.Retry(context.Background(), "r1", "nope"); err == nil {
		t.Fatal("unknown engine must be rejected")
	}
}

func TestDetailReportsQueueState(t *testing.T) {
	svc, store, _ := testService(t)
	enable(t, svc, Settings{Engines: map[Engine]bool{EngineBaidu: true}})
	seedRelease(t, store, "r1", 1, releaseBundle("https://blog.example.com",
		bundleContent{ID: "a", Path: "/a", Revision: 1},
		bundleContent{ID: "b", Path: "/b", Revision: 1},
	))
	if err := svc.Enqueue(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	detail, err := svc.Detail(context.Background(), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(detail) != 1 || detail[0]["engine"] != "baidu" || detail[0]["urlCount"] != 2 {
		t.Fatalf("unexpected detail %+v", detail)
	}
}

func TestSettingsRevisionConflict(t *testing.T) {
	svc, _, _ := testService(t)
	if _, _, err := svc.SaveSettings(context.Background(), Settings{Enabled: true}, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SaveSettings(context.Background(), Settings{Enabled: true}, 0); err != ErrRevisionConflict {
		t.Fatalf("stale revision must conflict, got %v", err)
	}
	if _, revision, err := svc.SaveSettings(context.Background(), Settings{Enabled: false}, 1); err != nil || revision != 2 {
		t.Fatalf("second save should bump revision, got %d %v", revision, err)
	}
}

func TestCredentialStatusReportsPresenceOnly(t *testing.T) {
	svc, _, root := testService(t)
	if status := svc.CredentialStatus(); status["baidu"] || status["indexnow"] || status["google"] {
		t.Fatalf("empty dir should report nothing configured: %+v", status)
	}
	writeCredential(t, root, "baidu.token", "秘密值")
	status := svc.CredentialStatus()
	if !status["baidu"] || status["indexnow"] {
		t.Fatalf("unexpected status %+v", status)
	}
	for key := range status {
		if strings.Contains(key, "秘密") {
			t.Fatal("status must not leak values")
		}
	}
}

func TestLoadCredentialsToleratesBOMAndComments(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "credentials", "search")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "baidu.token"), []byte("\ufeffabc123 \n# 备注\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := LoadCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	if creds.BaiduToken != "abc123" {
		t.Fatalf("token should be trimmed, got %q", creds.BaiduToken)
	}
}

func TestLoadCredentialsRejectsForeignTokenURI(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "credentials", "search")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := `{"client_email":"a@b.c","private_key":"x","token_uri":"https://evil.example.com/token"}`
	if err := os.WriteFile(filepath.Join(dir, "google-service-account.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCredentials(dir); err == nil {
		t.Fatal("foreign token_uri must be rejected")
	}
}

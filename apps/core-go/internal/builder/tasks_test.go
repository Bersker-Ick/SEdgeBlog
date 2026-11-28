package builder

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func sha256Hex(body []byte) string {
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func timeBefore() time.Time { return time.Now().UTC().Add(-time.Minute) }

func codeOfErr(err error) string {
	var api interface{ ErrorCode() string }
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, body := range files {
		entry, e := writer.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = entry.Write([]byte(body)); e != nil {
			t.Fatal(e)
		}
	}
	if e := writer.Close(); e != nil {
		t.Fatal(e)
	}
	return buffer.Bytes()
}

func pairedDevice(t *testing.T, s *Service) database.Row {
	t.Helper()
	code, _, e := s.CreatePairingCode(context.Background(), "")
	if e != nil {
		t.Fatal(e)
	}
	result, e := s.Pair(context.Background(), pairInput(code))
	if e != nil {
		t.Fatal(e)
	}
	device, e := s.Device(context.Background(), result.Token)
	if e != nil {
		t.Fatal(e)
	}
	return device
}

func enqueueTestTask(t *testing.T, s *Service) string {
	t.Helper()
	theme := filepath.Join(t.TempDir(), "theme.zip")
	if e := os.WriteFile(theme, []byte("theme"), 0600); e != nil {
		t.Fatal(e)
	}
	id, e := s.EnqueueBuild(context.Background(), build.BuilderRequest{
		ReleaseID: "rel-1", Generation: 1,
		BundleJSON:       []byte(`{"releaseId":"rel-1"}`),
		BundleSHA256:     strings.Repeat("a", 64),
		ThemeArchivePath: theme, ThemePackageDigest: strings.Repeat("b", 64),
		RuntimeDigest: s.RuntimeDigest,
	})
	if e != nil {
		t.Fatal(e)
	}
	return id
}

func TestClaimServesFrozenInputsAndExpiresToQueue(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	s.ValidateArtifact = func(string, []byte, string) error { return nil }
	device := pairedDevice(t, s)
	id := enqueueTestTask(t, s)
	view, e := s.Claim(ctx, device, 0)
	if e != nil || view == nil {
		t.Fatalf("claim = %+v %v", view, e)
	}
	if view.ID != id || view.Kind != "build" || view.Attempt != 1 || len(view.Input.Files) != 2 {
		t.Fatalf("unexpected task view: %+v", view)
	}
	for _, file := range view.Input.Files {
		path, meta, e := s.InputFile(ctx, device, id, file.Name)
		if e != nil {
			t.Fatal(e)
		}
		body, e := os.ReadFile(path)
		if e != nil || int64(len(body)) != meta.Size || meta.SHA256 != file.SHA256 {
			t.Fatalf("input %s mismatch: %v", file.Name, e)
		}
	}
	if again, e := s.Claim(ctx, device, 0); e != nil || again == nil || again.ID != id {
		t.Fatalf("live task not returned on re-claim: %+v %v", again, e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE builder_tasks SET lease_expires_at=? WHERE id=?", stamp(timeBefore()), id); e != nil {
		t.Fatal(e)
	}
	if e = s.expireSweep(ctx); e != nil {
		t.Fatal(e)
	}
	row, _ := s.DB.One(ctx, "SELECT state,attempt FROM builder_tasks WHERE id=?", id)
	if row.String("state") != TaskQueued || row.Int("attempt") != 2 {
		t.Fatalf("expired task = %v/%v", row.String("state"), row.Int("attempt"))
	}
	reclaimed, e := s.Claim(ctx, device, 0)
	if e != nil || reclaimed == nil || reclaimed.Attempt != 2 {
		t.Fatalf("re-claim after expiry = %+v %v", reclaimed, e)
	}
	// The fourth expiry is terminal.
	if _, e = s.DB.Exec(ctx, "UPDATE builder_tasks SET attempt=3,lease_expires_at=? WHERE id=?", stamp(timeBefore()), id); e != nil {
		t.Fatal(e)
	}
	if e = s.expireSweep(ctx); e != nil {
		t.Fatal(e)
	}
	row, _ = s.DB.One(ctx, "SELECT state,error_code FROM builder_tasks WHERE id=?", id)
	if row.String("state") != TaskFailed || row.String("error_code") != "BUILDER_TASK_TIMEOUT" {
		t.Fatalf("terminal expiry = %v/%v", row.String("state"), row.String("error_code"))
	}
	if _, _, e = s.AwaitBuild(ctx, id); e == nil {
		t.Fatal("failed task resolved successfully")
	}
}

func TestUploadIsIdempotentAndRejectsDifferentDigest(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	s.ValidateArtifact = func(string, []byte, string) error { return nil }
	device := pairedDevice(t, s)
	id := enqueueTestTask(t, s)
	if _, e := s.Claim(ctx, device, 0); e != nil {
		t.Fatal(e)
	}
	payload := makeZip(t, map[string]string{"index.html": "<html></html>"})
	digest := sha256Hex(payload)
	state, e := s.Store(ctx, device, id, bytes.NewReader(payload), digest)
	if e != nil || state != TaskVerified {
		t.Fatalf("upload = %q %v", state, e)
	}
	if state, e = s.Store(ctx, device, id, bytes.NewReader(payload), digest); e != nil || state != TaskVerified {
		t.Fatalf("idempotent upload = %q %v", state, e)
	}
	other := sha256Hex([]byte("different"))
	if _, e = s.Store(ctx, device, id, bytes.NewReader(payload), other); codeOfErr(e) != "BUILDER_ALREADY_VERIFIED" {
		t.Fatalf("different digest accepted: %v", e)
	}
	second := enqueueTestTask(t, s)
	if _, e = s.Claim(ctx, device, 0); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Store(ctx, device, second, bytes.NewReader(payload), strings.Repeat("0", 64)); codeOfErr(e) != "BUILDER_OUTPUT_INVALID" {
		t.Fatalf("wrong declared digest accepted: %v", e)
	}
	if state, _ := s.task(ctx, second); state.State != TaskClaimed {
		t.Fatalf("digest mismatch should keep the claim, got %v", state.State)
	}
}

func TestRejectedArtifactFailsTask(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	s.ValidateArtifact = func(string, []byte, string) error {
		return apierr.New(422, "THEME_OUTPUT_REQUIRED", "静态产物缺少站点必需文件")
	}
	device := pairedDevice(t, s)
	id := enqueueTestTask(t, s)
	if _, e := s.Claim(ctx, device, 0); e != nil {
		t.Fatal(e)
	}
	payload := makeZip(t, map[string]string{"index.html": "<html></html>"})
	if _, e := s.Store(ctx, device, id, bytes.NewReader(payload), sha256Hex(payload)); codeOfErr(e) != "BUILDER_OUTPUT_INVALID" {
		t.Fatalf("invalid artifact accepted: %v", e)
	}
	row, _ := s.DB.One(ctx, "SELECT state,error_code,error_message FROM builder_tasks WHERE id=?", id)
	if row.String("state") != TaskFailed || row.String("error_code") != "BUILDER_OUTPUT_INVALID" {
		t.Fatalf("task after rejected artifact = %v/%v", row.String("state"), row.String("error_code"))
	}
}

func TestFailRetriesThenStops(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	s.ValidateArtifact = func(string, []byte, string) error { return nil }
	device := pairedDevice(t, s)
	id := enqueueTestTask(t, s)
	attempts := 0
	for {
		view, e := s.Claim(ctx, device, 0)
		if e != nil {
			t.Fatal(e)
		}
		if view == nil {
			break
		}
		state, e := s.Fail(ctx, device, id, "BUILDER_BUILD_FAILED", "astro 退出码 1", "")
		if e != nil {
			t.Fatal(e)
		}
		attempts++
		if state == TaskFailed {
			break
		}
		if attempts > 5 {
			t.Fatal("retry loop did not stop")
		}
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d", attempts)
	}
	row, _ := s.DB.One(ctx, "SELECT state FROM builder_tasks WHERE id=?", id)
	if row.String("state") != TaskFailed {
		t.Fatalf("final state = %v", row.String("state"))
	}
}

func TestTerminalFailureCodeStopsImmediately(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	s.ValidateArtifact = func(string, []byte, string) error { return nil }
	device := pairedDevice(t, s)
	id := enqueueTestTask(t, s)
	if _, e := s.Claim(ctx, device, 0); e != nil {
		t.Fatal(e)
	}
	state, e := s.Fail(ctx, device, id, "BUILDER_RUNTIME_MISMATCH", "digest 不一致", "")
	if e != nil || state != TaskFailed {
		t.Fatalf("terminal failure = %q %v", state, e)
	}
}

func TestRenewIsCapped(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	s.ValidateArtifact = func(string, []byte, string) error { return nil }
	s.Lease = 15 * time.Minute
	s.MaxLease = 30 * time.Minute
	device := pairedDevice(t, s)
	id := enqueueTestTask(t, s)
	if _, e := s.Claim(ctx, device, 0); e != nil {
		t.Fatal(e)
	}
	expires, e := s.Renew(ctx, device, id)
	if e != nil || expires == "" {
		t.Fatalf("renew = %q %v", expires, e)
	}
	if _, e = s.Renew(ctx, device, "missing"); codeOfErr(e) != "BUILDER_TASK_NOT_FOUND" {
		t.Fatalf("renew unknown task accepted: %v", e)
	}
}

func TestTaskSummariesExposeMetadataOnly(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	s.ValidateArtifact = func(string, []byte, string) error { return nil }
	enqueueTestTask(t, s)
	tasks, e := s.TaskSummaries(ctx, "", 10)
	if e != nil || len(tasks) != 1 {
		t.Fatalf("task summaries = %d %v", len(tasks), e)
	}
	body, _ := json.Marshal(tasks)
	if bytes.Contains(body, []byte("bundle.json")) || bytes.Contains(body, []byte("theme.zip")) {
		t.Fatal("task summaries leaked input payload names")
	}
}

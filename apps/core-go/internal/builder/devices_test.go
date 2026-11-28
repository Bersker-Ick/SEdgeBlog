package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func testService(t *testing.T) *Service {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	return &Service{DB: db, DataDir: t.TempDir(), ServerCommit: "abc1234", ServerNodeVersion: RuntimeNodeVersion, RuntimeDigest: strings.Repeat("a", 64)}
}

func pairInput(code string) PairInput {
	return PairInput{
		Code:                 code,
		Name:                 "书房台式机",
		Commit:               "abc1234",
		NodeVersion:          RuntimeNodeVersion,
		Platform:             "win32",
		Arch:                 "x64",
		RuntimeDigest:        strings.Repeat("a", 64),
		SourceManifestSHA256: strings.Repeat("b", 64),
	}
}

func codeOf(err error) string {
	var api interface{ ErrorCode() string }
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

func TestPairingCodeIsSingleUseAndTokenIsHashed(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	code, expires, e := s.CreatePairingCode(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	if len(code) != 32 {
		t.Fatalf("pairing code length = %d", len(code))
	}
	if at, e := time.Parse(time.RFC3339Nano, expires); e != nil || !at.After(time.Now()) {
		t.Fatalf("pairing expiry invalid: %q %v", expires, e)
	}
	pending, e := s.DB.One(ctx, "SELECT token_sha256,state FROM builder_devices WHERE code_sha256=?", cryptox.SHA256(code))
	if e != nil || pending == nil || pending.String("state") != DevicePending {
		t.Fatalf("pending device missing: %v", e)
	}
	if pending.String("token_sha256") != "" {
		t.Fatal("pending device already has a token")
	}
	result, e := s.Pair(ctx, pairInput(code))
	if e != nil {
		t.Fatal(e)
	}
	if result.DeviceID == "" || len(result.Token) < 40 || result.ServerCommit != s.ServerCommit {
		t.Fatalf("pair result incomplete: %+v", result)
	}
	row, e := s.DB.One(ctx, "SELECT token_sha256,state,code_sha256,source_commit FROM builder_devices WHERE id=?", result.DeviceID)
	if e != nil {
		t.Fatal(e)
	}
	if row.String("token_sha256") != cryptox.SHA256(result.Token) || row.String("token_sha256") == result.Token {
		t.Fatal("token is not stored as a digest")
	}
	if row.String("state") != DeviceActive || row.String("code_sha256") != "" {
		t.Fatal("paired device state or code retention wrong")
	}
	if _, e = s.Device(ctx, result.Token); e != nil {
		t.Fatalf("paired token rejected: %v", e)
	}
	if _, e = s.Pair(ctx, pairInput(code)); codeOf(e) != "BUILDER_PAIRING_CODE_INVALID" {
		t.Fatalf("code reuse accepted: %v", e)
	}
	if _, e = s.Device(ctx, result.Token+"x"); codeOf(e) != "BUILDER_TOKEN_INVALID" {
		t.Fatalf("unknown token accepted: %v", e)
	}
}

func TestExpiredPairingCodeIsRejected(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	code, _, e := s.CreatePairingCode(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE builder_devices SET code_expires_at=? WHERE code_sha256=?", stamp(time.Now().Add(-time.Minute)), cryptox.SHA256(code)); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Pair(ctx, pairInput(code)); codeOf(e) != "BUILDER_PAIRING_CODE_INVALID" {
		t.Fatalf("expired code accepted: %v", e)
	}
}

func TestConcurrentPairingYieldsOneDevice(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	code, _, e := s.CreatePairingCode(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	var group sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, e := s.Pair(ctx, pairInput(code)); e == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}()
	}
	group.Wait()
	if success != 1 {
		t.Fatalf("concurrent pairing produced %d devices", success)
	}
	rows, e := s.DB.Query(ctx, "SELECT id FROM builder_devices WHERE state=?", DeviceActive)
	if e != nil || len(rows) != 1 {
		t.Fatalf("active devices = %d (%v)", len(rows), e)
	}
}

func TestRevocationTakesEffectImmediately(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	code, _, _ := s.CreatePairingCode(ctx, "")
	result, e := s.Pair(ctx, pairInput(code))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Revoke(ctx, "", result.DeviceID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Device(ctx, result.Token); codeOf(e) != "BUILDER_TOKEN_INVALID" {
		t.Fatalf("revoked token accepted: %v", e)
	}
	if e = s.Revoke(ctx, "", result.DeviceID); e != nil {
		t.Fatalf("revoke is not idempotent: %v", e)
	}
	devices, e := s.Devices(ctx)
	if e != nil || len(devices) != 1 || devices[0].Status != "revoked" {
		t.Fatalf("revoked device listing wrong: %+v %v", devices, e)
	}
}

func TestRevokingUnknownDeviceFails(t *testing.T) {
	s := testService(t)
	if e := s.Revoke(context.Background(), "", "missing"); codeOf(e) != "BUILDER_DEVICE_NOT_FOUND" {
		t.Fatalf("unknown device revoke accepted: %v", e)
	}
}

func TestHeartbeatDetectsDrift(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	code, _, _ := s.CreatePairingCode(ctx, "")
	result, e := s.Pair(ctx, pairInput(code))
	if e != nil {
		t.Fatal(e)
	}
	row, e := s.Device(ctx, result.Token)
	if e != nil {
		t.Fatal(e)
	}
	beat, e := s.Heartbeat(ctx, row, HeartbeatInput{Commit: row.String("commit"), RuntimeDigest: row.String("runtime_digest")})
	if e != nil || beat.State != "online" {
		t.Fatalf("healthy heartbeat = %+v %v", beat, e)
	}
	s.RuntimeDigest = strings.Repeat("c", 64)
	s.ServerCommit = "def5678"
	row, _ = s.Device(ctx, result.Token)
	beat, e = s.Heartbeat(ctx, row, HeartbeatInput{Commit: row.String("commit"), RuntimeDigest: row.String("runtime_digest")})
	if e != nil || beat.State != "drifted" {
		t.Fatalf("drifted heartbeat = %+v %v", beat, e)
	}
	devices, _ := s.Devices(ctx)
	if len(devices) != 1 || devices[0].Status != "drifted" {
		t.Fatalf("drift not reflected in device list: %+v", devices)
	}
}

func TestPairingCodeIntentIsNotLeaked(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	code, _, _ := s.CreatePairingCode(ctx, "")
	result, e := s.Pair(ctx, pairInput(code))
	if e != nil {
		t.Fatal(e)
	}
	body, _ := json.Marshal(result)
	if bytes.Contains(body, []byte(code)) {
		t.Fatal("pairing code echoed in pair response")
	}
}

func TestDeviceChannelPairAndHeartbeat(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	code, _, _ := s.CreatePairingCode(ctx, "")
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	payload := pairInput(code)
	payload.Code = code
	body, _ := json.Marshal(payload)
	response, e := http.Post(server.URL+"/api/builder/v1/pair", "application/json", bytes.NewReader(body))
	if e != nil {
		t.Fatal(e)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("pair status = %d", response.StatusCode)
	}
	var envelope struct {
		Data PairResult `json:"data"`
	}
	if e = json.NewDecoder(response.Body).Decode(&envelope); e != nil || envelope.Data.Token == "" {
		t.Fatalf("pair response invalid: %v", e)
	}
	heartbeat, _ := json.Marshal(HeartbeatInput{Commit: "abc1234", RuntimeDigest: strings.Repeat("a", 64)})
	request, _ := http.NewRequest("POST", server.URL+"/api/builder/v1/heartbeat", bytes.NewReader(heartbeat))
	request.Header.Set("Authorization", "Bearer "+envelope.Data.Token)
	request.Header.Set("Content-Type", "application/json")
	reply, e := http.DefaultClient.Do(request)
	if e != nil {
		t.Fatal(e)
	}
	defer reply.Body.Close()
	if reply.StatusCode != 200 {
		t.Fatalf("heartbeat status = %d", reply.StatusCode)
	}
	noToken, _ := http.NewRequest("POST", server.URL+"/api/builder/v1/heartbeat", bytes.NewReader(heartbeat))
	denied, e := http.DefaultClient.Do(noToken)
	if e != nil {
		t.Fatal(e)
	}
	denied.Body.Close()
	if denied.StatusCode != 401 {
		t.Fatalf("unauthenticated heartbeat status = %d", denied.StatusCode)
	}
	unknown, _ := json.Marshal(map[string]any{"commit": "abc1234", "runtimeDigest": strings.Repeat("a", 64), "extra": true})
	request, _ = http.NewRequest("POST", server.URL+"/api/builder/v1/heartbeat", bytes.NewReader(unknown))
	request.Header.Set("Authorization", "Bearer "+envelope.Data.Token)
	request.Header.Set("Content-Type", "application/json")
	strict, e := http.DefaultClient.Do(request)
	if e != nil {
		t.Fatal(e)
	}
	strict.Body.Close()
	if strict.StatusCode != 400 {
		t.Fatalf("unknown heartbeat field status = %d", strict.StatusCode)
	}
	if pending, e := s.DB.One(ctx, "SELECT count(*) n FROM builder_devices WHERE state=?", DeviceActive); e != nil || pending.Int("n") != 1 {
		t.Fatalf("active device count = %v (%v)", pending, e)
	}
}

func TestAvailableRequiresOnlineMatchingDevice(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	if available, e := s.Available(ctx); e != nil || available {
		t.Fatalf("fresh service reports a device: %v %v", available, e)
	}
	device := pairedDevice(t, s)
	if available, e := s.Available(ctx); e != nil || !available {
		t.Fatalf("paired device not available: %v %v", available, e)
	}
	if _, e := s.DB.Exec(ctx, "UPDATE builder_devices SET last_seen_at=? WHERE id=?", stamp(time.Now().Add(-10*time.Minute)), device.String("id")); e != nil {
		t.Fatal(e)
	}
	if available, e := s.Available(ctx); e != nil || available {
		t.Fatalf("offline device available: %v %v", available, e)
	}
	if _, e := s.DB.Exec(ctx, "UPDATE builder_devices SET last_seen_at=? WHERE id=?", stamp(time.Now()), device.String("id")); e != nil {
		t.Fatal(e)
	}
	s.RuntimeDigest = strings.Repeat("c", 64)
	if available, e := s.Available(ctx); e != nil || available {
		t.Fatalf("drifted device available: %v %v", available, e)
	}
}

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

func TestEmptyUploadPoliciesPermitSetupButDenyUploads(t *testing.T) {
	c, _, _ := setup(t)
	c.cfg.Templates["upload"] = c.cfg.Templates["build"]
	c.cfg.UploadBridgeRoot = filepath.Join(c.cfg.Root, "bridge")
	c.cfg.UploadBridgeHostRoot = c.cfg.UploadBridgeRoot
	c.cfg.UploadPolicies = map[string]UploadPolicy{}
	if runtime.GOOS == "linux" {
		if err := validateUploadConfig(c.cfg); err != nil {
			t.Fatal("empty allowlist blocked controller startup", err)
		}
		invalid := c.cfg
		invalid.UploadBridgeRoot = ""
		if validateUploadConfig(invalid) == nil {
			t.Fatal("empty allowlist bypassed bridge validation")
		}
	}
	req := request(t, c, []byte("unauthorized upload"))
	req.Kind, req.UploadPolicyRef, req.SecretRef = "upload", "unknown-store", "secret-1"
	if _, err := c.Submit(req); err == nil || !strings.Contains(err.Error(), "UPLOAD_POLICY_UNAVAILABLE") {
		t.Fatal("empty allowlist did not reject upload", err)
	}
}

func uploadFixture(t *testing.T) (*Controller, Request, Record) {
	t.Helper()
	c, _, _ := setup(t)
	// Substrate unit tests inject a template after Open; real Linux topology is
	// separately exercised by the opt-in integration test.
	c.cfg.UploadBridgeRoot = filepath.Join(c.cfg.Root, "bridge")
	c.cfg.UploadBridgeHostRoot = c.cfg.UploadBridgeRoot
	c.cfg.Templates["upload"] = c.cfg.Templates["build"]
	c.cfg.UploadPolicies = map[string]UploadPolicy{"private-store": {InstanceIDs: []string{"site-a"}, Hosts: []string{"10.23.1.9:9443"}, PrivateCIDRs: []string{"10.23.1.0/24"}, MaxConnections: 2, MaxBytes: 8 << 20, MaxDuration: resources.Duration(time.Minute)}}
	req := request(t, c, []byte("upload input"))
	req.Kind = "upload"
	req.UploadPolicyRef = "private-store"
	req.SecretRef = "secret-1"
	r, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	return c, req, r
}
func secretFixture(req Request) SecretRequest {
	return SecretRequest{ExecutionEpoch: req.ExecutionEpoch, Fence: req.Fence, SecretRef: req.SecretRef, ExpiresAt: time.Now().Add(time.Minute), Credentials: json.RawMessage(`{"provider":{"jwt":"synthetic-secret-not-for-logs"}}`)}
}
func TestUploadReferencesAndFrozenDestinations(t *testing.T) {
	c, req, r := uploadFixture(t)
	if r.Network != "none" || r.UploadPolicy.Addresses["10.23.1.9:9443"][0] != "10.23.1.9" {
		t.Fatal("destination was not frozen")
	}
	original := req.Key()
	changed := req
	changed.SecretRef = "different"
	if changed.Key() != original {
		t.Fatal("execution identity changed")
	}
	if _, e := c.Submit(changed); e == nil {
		t.Fatal("secret reference replacement accepted")
	}
	c.cfg.UploadPolicies["private-store"] = UploadPolicy{}
	if r.UploadPolicy.MaxConnections != 2 {
		t.Fatal("frozen policy aliased configuration")
	}
	req.SecretRef = ""
	if req.Validate() == nil {
		t.Fatal("missing secret ref accepted")
	}
	req.Kind = "build"
	if req.Validate() == nil {
		t.Fatal("upload ref accepted for build")
	}
	args, e := DockerArguments(r)
	if e == nil {
		t.Fatal("disk mount required before create", args)
	}
	r.Limits.WorkStorage = "tmpfs"
	args, e = DockerArguments(r)
	if e != nil {
		t.Fatal(e)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--network none") || !strings.Contains(joined, "dst=/run/sedge-task,readonly") || strings.Contains(joined, "synthetic-secret") {
		t.Fatal("unsafe upload arguments")
	}
	r.Network = "sedge-egress-test"
	if _, e = DockerArguments(r); e == nil {
		t.Fatal("IP network granted")
	}
}
func TestUploadDestinationPolicyRejectsSpecialAddresses(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "169.254.169.254", "100.100.100.200", "::1", "fe80::1", "::ffff:127.0.0.1", "192.0.2.1", "198.18.0.2", "2002:7f00:1::1", "64:ff9b::7f00:1", "fd00:ec2::254", "168.63.129.16"} {
		if uploadAllowedIP(netip.MustParseAddr(ip), []string{"10.0.0.0/8", "fc00::/7"}) {
			t.Errorf("allowed special address %s", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !uploadAllowedIP(netip.MustParseAddr(ip), nil) {
			t.Errorf("rejected public %s", ip)
		}
	}
	if uploadAllowedIP(netip.MustParseAddr("10.3.4.5"), nil) || !uploadAllowedIP(netip.MustParseAddr("10.3.4.5"), []string{"10.3.0.0/16"}) {
		t.Fatal("private exception boundary")
	}
	for _, s := range []string{"https://store.test:443", "*.test:443", "STORE.test:443", "store.test.:443", "store.test:0", "store.test:0443", "store.test:65536", "user@store.test:443"} {
		if uploadAuthority(s) {
			t.Errorf("unsafe authority %s", s)
		}
	}
	if !uploadAuthority("store.test:9443") {
		t.Fatal("explicit operator TLS port rejected")
	}
}
func TestUploadSecretsMemoryBindingExpiryAndCancellation(t *testing.T) {
	c, req, r := uploadFixture(t)
	v := secretFixture(req)
	if e := c.PutSecrets("site-b", r.Key, v); e == nil {
		t.Fatal("cross-instance injection")
	}
	v = secretFixture(req)
	v.Fence++
	if e := c.PutSecrets(req.InstanceID, r.Key, v); e == nil {
		t.Fatal("stale fence accepted")
	}
	v = secretFixture(req)
	v.ExpiresAt = time.Now().Add(time.Hour)
	if e := c.PutSecrets(req.InstanceID, r.Key, v); e == nil {
		t.Fatal("unbounded lifetime")
	}
	v = secretFixture(req)
	if e := c.PutSecrets(req.InstanceID, r.Key, v); e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(v.Credentials, []byte("synthetic")) {
		t.Fatal("caller credential buffer not cleared")
	}
	c.mu.Lock()
	ready := c.secretReadyLocked(r.Key)
	saved := c.secrets[r.Key].data
	c.mu.Unlock()
	if !ready {
		t.Fatal("secret not ready")
	}
	receipt, e := os.ReadFile(filepath.Join(c.cfg.Root, "receipts", r.Key+".json"))
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(receipt, []byte("synthetic")) {
		t.Fatal("credentials persisted")
	}
	replacement := secretFixture(req)
	replacement.Credentials = json.RawMessage(`{"provider":{"jwt":"replacement"}}`)
	if c.PutSecrets(req.InstanceID, r.Key, replacement) == nil {
		t.Fatal("secret replacement accepted")
	}
	req.Fence++
	if _, e = c.Submit(req); e != nil {
		t.Fatal(e)
	}
	c.mu.Lock()
	ready = c.secretReadyLocked(r.Key)
	c.mu.Unlock()
	if ready {
		t.Fatal("secret was not fenced")
	}
	if e = c.PutSecrets(req.InstanceID, r.Key, secretFixture(req)); e != nil {
		t.Fatal(e)
	}
	for _, b := range saved {
		if b != 0 {
			t.Fatal("old credential allocation not cleared")
		}
	}
	c.mu.Lock()
	saved = c.secrets[r.Key].data
	c.secrets[r.Key].expires = time.Now().Add(-time.Second)
	c.expireSecretsLocked()
	ready = c.secretReadyLocked(r.Key)
	c.mu.Unlock()
	if ready {
		t.Fatal("expired secret available")
	}
	for _, b := range saved {
		if b != 0 {
			t.Fatal("expired credential not zeroed")
		}
	}
	if e = c.PutSecrets(req.InstanceID, r.Key, secretFixture(req)); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Cancel(context.Background(), req.InstanceID, r.Key, req.ExecutionEpoch, req.Fence); e != nil {
		t.Fatal(e)
	}
	c.mu.Lock()
	_, exists := c.secrets[r.Key]
	c.mu.Unlock()
	if exists {
		t.Fatal("cancel retained credentials")
	}
}
func TestUploadQueuedWaitsForSecretsAndCheckpointMonotonic(t *testing.T) {
	c, req, r := uploadFixture(t)
	if e := c.tick(context.Background()); e != nil {
		t.Fatal(e)
	}
	latest, _ := c.Get(req.InstanceID, r.Key)
	if latest.State != Queued {
		t.Fatal("secretless task admitted")
	}
	v := UploadCheckpoint{SchemaVersion: 1, InputDigest: req.InputDigest, Identity: "storage-1", Digest: hashBytes([]byte("object")), ObjectKey: "assets/one", UploadID: "multipart-1", Parts: []UploadPart{}}
	if e := c.saveCheckpoint(r.Key, v); e != nil {
		t.Fatal(e)
	}
	v.Parts = []UploadPart{{1, "etag-1"}}
	if e := c.saveCheckpoint(r.Key, v); e != nil {
		t.Fatal(e)
	}
	v.Parts = []UploadPart{{1, "different"}}
	if c.saveCheckpoint(r.Key, v) == nil {
		t.Fatal("old ETag replaced")
	}
	v.Parts = []UploadPart{}
	if c.saveCheckpoint(r.Key, v) == nil {
		t.Fatal("checkpoint rolled back")
	}
	v.Parts = []UploadPart{{1, "etag-1"}, {2, "etag-2"}}
	if e := c.saveCheckpoint(r.Key, v); e != nil {
		t.Fatal(e)
	}
	v.InputDigest = hashBytes(nil)
	if c.saveCheckpoint(r.Key, v) == nil {
		t.Fatal("checkpoint input mismatch")
	}
	var restored Record
	if e := readJSON(filepath.Join(c.cfg.Root, "receipts", r.Key+".json"), &restored); e != nil {
		t.Fatal(e)
	}
	if len(restored.UploadCheckpoint.Parts) != 2 {
		t.Fatal("checkpoint not durably saved")
	}
	if validateFrozenUpload(restored, c.cfg) != nil {
		t.Fatal("valid frozen receipt rejected")
	}
}
func TestUploadSecretHTTPBoundsAndBridgeDestination(t *testing.T) {
	c, req, r := uploadFixture(t)
	call := func(body []byte) *httptest.ResponseRecorder {
		q := httptest.NewRequest("PUT", "/v2/tasks/"+r.Key+"/secrets", bytes.NewReader(body))
		q.Header.Set("Content-Type", "application/json")
		q.Header.Set("X-Sedge-Instance", req.InstanceID)
		q.Header.Set("Authorization", "Bearer "+c.cfg.Tokens[req.InstanceID])
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, q)
		return w
	}
	raw, _ := json.Marshal(secretFixture(req))
	if w := call(raw); w.Code != 200 || strings.Contains(w.Body.String(), "synthetic") {
		t.Fatal(w.Code, w.Body.String())
	}
	huge := bytes.Repeat([]byte(" "), 72<<10)
	if call(append(huge, raw...)).Code == 200 {
		t.Fatal("unbounded secret payload")
	}
	b := &uploadBridge{controller: c, key: r.Key, deadline: time.Now().Add(time.Minute), connections: map[net.Conn]bool{}}
	w := httptest.NewRecorder()
	q := httptest.NewRequest("GET", "http://task/credentials", nil)
	b.ServeHTTP(w, q)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "synthetic") {
		t.Fatal("direct credentials shape")
	}
	for _, authority := range []string{"evil.test:443", "10.23.1.9:443", "169.254.169.254:80"} {
		w = httptest.NewRecorder()
		q = httptest.NewRequest("CONNECT", "http://"+authority, nil)
		q.URL.Scheme = ""
		q.URL.Path = ""
		b.ServeHTTP(w, q)
		if w.Code != 403 {
			t.Fatal(authority, w.Code)
		}
	}
}
func TestUploadTransferQuotaDurableAndShared(t *testing.T) {
	c, _, r := uploadFixture(t)
	c.mu.Lock()
	r.UploadPolicy.MaxBytes = 2 << 20
	c.records[r.Key] = r
	c.mu.Unlock()
	b := &uploadBridge{controller: c, key: r.Key, deadline: time.Now().Add(time.Minute)}
	if b.reserveBytes() != 1<<20 {
		t.Fatal("initial quota reservation")
	}
	// A reconstructed bridge reads the durable receipt counter, not local state.
	second := &uploadBridge{controller: c, key: r.Key, deadline: time.Now().Add(time.Minute)}
	if second.reserveBytes() != 1<<20 || b.reserveBytes() != 0 {
		t.Fatal("quota reused")
	}
	var restored Record
	if e := readJSON(filepath.Join(c.cfg.Root, "receipts", r.Key+".json"), &restored); e != nil {
		t.Fatal(e)
	}
	if restored.UploadBytesUsed != 2<<20 {
		t.Fatal("quota not durable")
	}
	out := new(bytes.Buffer)
	second.copy(out, strings.NewReader("forbidden"))
	if out.Len() != 0 {
		t.Fatal("exhausted quota transferred bytes")
	}
}

func TestUploadSecretAggregateMemoryBound(t *testing.T) {
	c, req, r := uploadFixture(t)
	c.cfg.Resources.Resources.ControllerMemory = 1024
	v := secretFixture(req)
	v.Credentials = json.RawMessage(`{"token":"` + strings.Repeat("x", 200) + `"}`)
	if e := c.PutSecrets(req.InstanceID, r.Key, v); e == nil {
		t.Fatal("secret heap budget exceeded")
	}
	c.mu.Lock()
	n := len(c.secrets)
	c.mu.Unlock()
	if n != 0 {
		t.Fatal("rejected secret retained")
	}
}

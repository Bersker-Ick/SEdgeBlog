package runner

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

type uploadFixtureEngine struct {
	DockerCLI
	t *testing.T
}

func (d uploadFixtureEngine) Create(ctx context.Context, r Record) error {
	args, e := DockerArguments(r)
	if e != nil {
		return e
	}
	out, e := d.command(ctx, args...).CombinedOutput()
	if e != nil {
		d.t.Logf("fixture container create: %s", out)
	}
	return e
}
func TestUploadNoNetworkProbe(t *testing.T) {
	address := os.Getenv("SEDGE_ISOLATION_PROBE_ADDRESS")
	if address == "" {
		t.Skip("container-only network probe")
	}
	c, e := net.DialTimeout("tcp", address, time.Second)
	if e == nil {
		c.Close()
		t.Fatal("network-none executor reached target directly")
	}
	if _, e = exec.LookPath("node"); e == nil {
		t.Fatal("upload image contains Node")
	}
}

// Run inside a Linux controller container with Docker socket, /bridge mounted
// from a dedicated Linux host directory outside Docker's data root, and
// SEDGE_UPLOAD_BRIDGE_HOST_ROOT set to that host directory. The fixed production uploader gets only a fixture CA added.
func TestUploadLinuxIsolationAndRecovery(t *testing.T) {
	if os.Getenv("SEDGE_UPLOAD_LINUX_TEST") != "1" {
		t.Skip("set SEDGE_UPLOAD_LINUX_TEST=1 in isolated Linux controller")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("Linux controller required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	docker := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", args...)
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("docker %s failed: %s", args[0], out)
		}
		return strings.TrimSpace(string(out))
	}
	sourceImage := os.Getenv("SEDGE_UPLOAD_IMAGE")
	if sourceImage == "" {
		sourceImage = "sedge-upload:migration-v2"
	}
	sourceID := docker("image", "inspect", "--format={{.Id}}", sourceImage)
	addrs, e := net.InterfaceAddrs()
	if e != nil {
		t.Fatal(e)
	}
	var ip net.IP
	for _, a := range addrs {
		if v, ok := a.(*net.IPNet); ok && v.IP.To4() != nil && !v.IP.IsLoopback() {
			ip = v.IP.To4()
			break
		}
	}
	if ip == nil {
		t.Fatal("controller IPv4 missing")
	}
	certPEM, keyPEM := uploadTLSFixture(t, ip)
	cert, e := tls.X509KeyPair(certPEM, keyPEM)
	if e != nil {
		t.Fatal(e)
	}
	listener, e := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	if e != nil {
		t.Fatal(e)
	}
	authority := listener.Addr().String()
	endpoint := "https://" + authority
	payload := bytes.Repeat([]byte("upload-bytes-"), 500000) // Two multipart segments.
	digest := hashBytes(payload)
	var mu sync.Mutex
	var stored []byte
	var owner, objectDigest, mime string
	var parts [][]byte
	requests := []string{}
	firstPart := make(chan struct{})
	releasePart := make(chan struct{})
	var first sync.Once
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		if !strings.Contains(r.Header.Get("Authorization"), "SYNTHETIC-AK/") {
			http.Error(w, "signature absent", 403)
			return
		}
		if r.Method == "HEAD" && r.URL.Path == "/fixture" {
			w.WriteHeader(200)
			return
		}
		if r.URL.Path != "/fixture/assets/object.bin" {
			http.Error(w, "wrong key", 404)
			return
		}
		switch {
		case r.Method == "HEAD":
			mu.Lock()
			defer mu.Unlock()
			if stored == nil {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(stored)))
			w.Header().Set("Content-Type", mime)
			w.Header().Set("X-Amz-Meta-Sedgeblog", owner)
			w.Header().Set("X-Amz-Meta-Sha256", objectDigest)
		case r.Method == "POST" && r.URL.Query().Has("uploads"):
			mu.Lock()
			owner = r.Header.Get("X-Amz-Meta-Sedgeblog")
			objectDigest = r.Header.Get("X-Amz-Meta-Sha256")
			mime = r.Header.Get("Content-Type")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>fixture</Bucket><Key>assets/object.bin</Key><UploadId>fixture-upload</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == "PUT" && r.URL.Query().Get("uploadId") == "fixture-upload":
			first.Do(func() {
				close(firstPart)
				select {
				case <-releasePart:
				case <-ctx.Done():
				}
			})
			raw, e := io.ReadAll(io.LimitReader(r.Body, 6<<20))
			if e != nil {
				http.Error(w, "read failed", 500)
				return
			}
			mu.Lock()
			parts = append(parts, raw)
			number := len(parts)
			mu.Unlock()
			w.Header().Set("ETag", fmt.Sprintf("\"part-%d\"", number))
		case r.Method == "POST" && r.URL.Query().Get("uploadId") == "fixture-upload":
			if r.Header.Get("If-None-Match") != "*" {
				http.Error(w, "conditional write absent", 400)
				return
			}
			mu.Lock()
			stored = bytes.Join(parts, nil)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>fixture</Bucket><Key>assets/object.bin</Key><ETag>"complete"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == "GET":
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", mime)
			w.Write(stored)
		default:
			http.Error(w, "unsupported fixture operation", 400)
		}
	})}
	go server.Serve(tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}))
	defer server.Close()
	buildDir := t.TempDir()
	if e = os.WriteFile(filepath.Join(buildDir, "fixture.crt"), certPEM, 0644); e != nil {
		t.Fatal(e)
	}
	exe, _ := os.Executable()
	probe, e := os.ReadFile(exe)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(buildDir, "isolation-test"), probe, 0755); e != nil {
		t.Fatal(e)
	}
	dockerfile := "FROM " + sourceID + "\nUSER 0:0\nCOPY fixture.crt /tmp/fixture.crt\nRUN cat /tmp/fixture.crt >> /etc/ssl/certs/ca-certificates.crt && rm /tmp/fixture.crt\nCOPY isolation-test /usr/local/bin/isolation-test\nUSER 1000:1000\n"
	if e = os.WriteFile(filepath.Join(buildDir, "Dockerfile"), []byte(dockerfile), 0600); e != nil {
		t.Fatal(e)
	}
	tag := "sedge-upload:linux-fixture-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	docker("build", "--network=none", "-q", "-t", tag, buildDir)
	image := docker("image", "inspect", "--format={{.Id}}", tag)
	defer func() { exec.Command("docker", "image", "rm", tag).Run() }()
	cfgResources, e := resources.Resolve([]byte("profile: compact"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	limits := cfgResources.Executors["upload"]
	limits.WorkStorage = "tmpfs"
	limits.WorkBytes = 64 * resources.MiB
	limits.DiskPool = ""
	limits.Timeout = resources.Duration(time.Minute)
	cfgResources.Executors["upload"] = limits
	cfg := Config{Root: filepath.Join(t.TempDir(), "state"), Resources: cfgResources, Templates: map[string]Template{"upload": {Image: image, ExecutorDigest: strings.TrimPrefix(sourceID, "sha256:")}}, Tokens: map[string]string{"site-a": strings.Repeat("x", 32)}, UploadBridgeRoot: "/bridge", UploadBridgeHostRoot: os.Getenv("SEDGE_UPLOAD_BRIDGE_HOST_ROOT"), UploadPolicies: map[string]UploadPolicy{"s3-fixture": {InstanceIDs: []string{"site-a"}, Hosts: []string{authority}, PrivateCIDRs: []string{ip.String() + "/32"}, MaxConnections: 4, MaxBytes: 64 << 20, MaxDuration: resources.Duration(time.Minute)}}}
	c, e := Open(cfg, uploadFixtureEngine{DockerCLI: DockerCLI{}, t: t})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { c.Close() }()
	if e = c.RegisterEpoch("site-a", "epoch-1", ""); e != nil {
		t.Fatal(e)
	}
	identityRaw, _ := json.Marshal([]any{"s3", "fixture", "us-east-1", endpoint, "assets", endpoint, true})
	identity := hashBytes(identityRaw)
	plan := map[string]any{"schemaVersion": 1, "operation": "storage-object", "storage": map[string]any{"driver": "s3", "config": map[string]any{"bucket": "fixture", "region": "us-east-1", "endpoint": endpoint, "publicBaseUrl": endpoint, "prefix": "assets", "forcePathStyle": true, "credentialRef": "fixture"}, "identity": identity, "key": "assets/object.bin", "url": endpoint + "/fixture/assets/object.bin", "expected": map[string]any{"owner": "fixture-owner", "sha256": digest, "size": len(payload), "mime": "application/octet-stream"}, "reconcileOnly": false, "verifyDelivery": false, "download": false}}
	rawPlan, _ := json.Marshal(plan)
	manifest, _ := json.Marshal(map[string]any{"schemaVersion": 2, "kind": "upload", "files": []map[string]any{{"name": "upload.json", "size": len(rawPlan), "sha256": hashBytes(rawPlan)}, {"name": "source.bin", "size": len(payload), "sha256": digest}}})
	input := append(append(append(manifest, '\n'), rawPlan...), payload...)
	inputDigest := hashBytes(input)
	if e = c.PutBlob("site-a", inputDigest, int64(len(input)), bytes.NewReader(input)); e != nil {
		t.Fatal(e)
	}
	req := Request{SchemaVersion: 2, InstanceID: "site-a", ExecutionEpoch: "epoch-1", JobID: "isolation-test", Attempt: 1, Fence: 1, Kind: "upload", InputDigest: inputDigest, ExecutorDigest: strings.TrimPrefix(sourceID, "sha256:"), ResourceRevision: cfgResources.Revision(), UploadPolicyRef: "s3-fixture", SecretRef: "fixture-secret"}
	r, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	defer exec.Command("docker", "rm", "-f", r.Container).Run()
	runctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.Run(runctx) }()
	time.Sleep(300 * time.Millisecond)
	r, _ = c.Get(req.InstanceID, r.Key)
	if r.State != Queued {
		t.Fatal("secretless upload admitted")
	}
	credentials := json.RawMessage(`{"provider":{},"storage":{"accessKeyId":"SYNTHETIC-AK","secretAccessKey":"synthetic-secret-never-production"}}`)
	if e = c.PutSecrets(req.InstanceID, r.Key, SecretRequest{ExecutionEpoch: req.ExecutionEpoch, Fence: req.Fence, SecretRef: req.SecretRef, ExpiresAt: time.Now().Add(time.Minute), Credentials: credentials}); e != nil {
		t.Fatal(e)
	}
	select {
	case <-firstPart:
	case <-time.After(25 * time.Second):
		r, _ = c.Get(req.InstanceID, r.Key)
		f, _, _ := c.Output(req.InstanceID, r.Key)
		var output []byte
		if f != nil {
			output, _ = io.ReadAll(f)
			f.Close()
		}
		mu.Lock()
		seen := append([]string{}, requests...)
		mu.Unlock()
		t.Fatalf("upload did not reach TLS fixture: %s %s output=%s requests=%v", r.State, r.ErrorCode, output, seen)
	}
	if got := docker("inspect", "--format={{.HostConfig.NetworkMode}} {{.HostConfig.ReadonlyRootfs}} {{.Config.User}}", r.Container); got != "none true 1000:1000" {
		t.Fatal("isolation flags", got)
	}
	docker("exec", "--env", "SEDGE_ISOLATION_PROBE_ADDRESS="+authority, r.Container, "/usr/local/bin/isolation-test", "-test.run=^TestUploadNoNetworkProbe$", "-test.v")
	// Non-allowlisted authorities never reach the TLS listener.
	// A raw connection avoids http.Transport's special CONNECT URL formatting.
	conn, e := net.Dial("unix", filepath.Join("/bridge", r.Key, "bridge.sock"))
	if e != nil {
		t.Fatal(e)
	}
	fmt.Fprint(conn, "CONNECT 169.254.169.254:80 HTTP/1.1\r\nHost: 169.254.169.254:80\r\n\r\n")
	buffer := make([]byte, 256)
	n, _ := conn.Read(buffer)
	conn.Close()
	if !strings.Contains(string(buffer[:n]), "403") {
		t.Fatal("metadata CONNECT accepted")
	}
	close(releasePart)
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		r, _ = c.Get(req.InstanceID, r.Key)
		if r.State.terminal() {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if r.State != Succeeded {
		t.Fatalf("upload receipt %s %s", r.State, r.ErrorCode)
	}
	f, _, e := c.Output(req.InstanceID, r.Key)
	if e != nil {
		t.Fatal(e)
	}
	output, _ := io.ReadAll(f)
	f.Close()
	var result struct {
		Verified  bool   `json:"verified"`
		ErrorCode string `json:"errorCode"`
	}
	if json.Unmarshal(output, &result) != nil || !result.Verified {
		t.Fatalf("fixed uploader result: %s", output)
	}
	if r.UploadCheckpoint == nil || len(r.UploadCheckpoint.Parts) != 2 || r.UploadCheckpoint.InputDigest != inputDigest {
		t.Fatal("multipart checkpoint not preserved")
	}
	mu.Lock()
	matches := bytes.Equal(stored, payload)
	count := len(requests)
	mu.Unlock()
	if !matches {
		t.Fatal("uploaded object bytes mismatch")
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, _ = c.Get(req.InstanceID, r.Key)
		if r.ContainerRemoved {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop()
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	c, e = Open(cfg, uploadFixtureEngine{DockerCLI: DockerCLI{}, t: t})
	if e != nil {
		t.Fatal(e)
	}
	replayed, e := c.Submit(req)
	if e != nil || replayed.State != Succeeded {
		t.Fatal("restart replay lost receipt")
	}
	if len(c.secrets) != 0 {
		t.Fatal("credentials survived restart")
	}
	receipt, e := os.ReadFile(filepath.Join(cfg.Root, "receipts", r.Key+".json"))
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(receipt, []byte("synthetic-secret")) {
		t.Fatal("credentials in receipt")
	}
	t.Logf("fixed image %s; isolated upload bytes=%d, HTTPS requests=%d, persisted parts=%d, network=none; restart replay remains succeeded", sourceID, len(payload), count, len(replayed.UploadCheckpoint.Parts))
}
func uploadTLSFixture(t *testing.T, ip net.IP) ([]byte, []byte) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "SEdge synthetic upload fixture"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{ip}}
	der, e := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := x509.MarshalECPrivateKey(key)
	if e != nil {
		t.Fatal(e)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw})
}

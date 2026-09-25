package updatefeed

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDetachedCosignAndIdentity(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	p := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}))
	payload := []byte(`{"critical":{"identity":{"docker-reference":"ghcr.io/sorkai/core"},"image":{"docker-manifest-digest":"sha256:abc"},"type":"cosign container image signature"}}`)
	h := sha256.Sum256(payload)
	sig, _ := ecdsa.SignASN1(rand.Reader, key, h[:])
	encoded := []byte(base64.StdEncoding.EncodeToString(sig))
	if VerifyDetached(payload, encoded, p) != nil || VerifyImageIdentity(payload, "ghcr.io/sorkai/core", "sha256:abc") != nil {
		t.Fatal("valid detached signature rejected")
	}
	if VerifyDetached(append(payload, 'x'), encoded, p) == nil || VerifyImageIdentity(payload, "evil/core", "sha256:abc") == nil {
		t.Fatal("tamper accepted")
	}
}
func TestConnectionPolicyAndRedirectSecrets(t *testing.T) {
	var leaked bool
	dst := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization") != ""
		w.Write([]byte("ok"))
	}))
	defer dst.Close()
	src := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dst.URL, http.StatusFound) }))
	defer src.Close()
	pool := x509.NewCertPool()
	pool.AddCert(src.Certificate())
	pool.AddCert(dst.Certificate())
	c := Config{Network: NetworkPolicy{RootCAs: pool}, Credentials: map[string]Credential{"source": {src.URL, "Bearer secret"}}}
	tr, _ := newTransport(context.Background(), c, []string{src.URL, dst.URL}, &budget{remaining: 100})
	if _, _, e := tr.get(src.URL, "source", 100, nil); e == nil {
		t.Fatal("loopback connected without host permission")
	}
	c.Network.Rules = []NetworkRule{{src.URL, []string{"127.0.0.1/32"}}, {dst.URL, []string{"127.0.0.1/32"}}}
	tr, _ = newTransport(context.Background(), c, []string{src.URL, dst.URL}, &budget{remaining: 100})
	if _, _, e := tr.get(src.URL, "source", 100, nil); e != nil || leaked {
		t.Fatalf("redirect credential isolation failed %v %v", e, leaked)
	}
	c.Network.LookupIP = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}
	tr, _ = newTransport(context.Background(), c, []string{src.URL}, &budget{remaining: 100})
	if _, _, e := tr.get(src.URL, "source", 100, nil); e == nil {
		t.Fatal("DNS rebound connected")
	}
}
func TestMirrorTUFRefreshTamperExpiryReplay(t *testing.T) {
	files := map[string][]byte{}
	root := metadata.Root(time.Now().Add(24 * time.Hour))
	targets := metadata.Targets(time.Now().Add(time.Hour))
	snapshot := metadata.Snapshot(time.Now().Add(time.Hour))
	timestamp := metadata.Timestamp(time.Now().Add(time.Hour))
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := metadata.KeyFromPublicKey(key.Public())
	signer, _ := signature.LoadSigner(key, crypto.Hash(0))
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		root.Signed.AddKey(pub, role)
	}
	root.Signed.ConsistentSnapshot = true
	keyDER, _ := x509.MarshalPKIXPublicKey(key.Public())
	policy, _ := json.Marshal(KeyPolicy{PublisherID: "publisher", Keys: map[string]SigningKey{"key": {string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: keyDER})), []string{"system", "theme", "updater"}}}})
	targetData := map[string][]byte{"trust/artifact-keys.json": policy, "system/catalog.json": []byte("[]"), "theme/catalog.json": []byte("[]"), "updater/catalog.json": []byte("[]")}
	for name, b := range targetData {
		tf, _ := metadata.TargetFile().FromBytes(name, b, "sha256")
		targets.Signed.Targets[name] = tf
		files["/snapshots/"+strings.Repeat("a", 40)+"/targets/"+path.Dir(name)+"/"+SHA256(b)+"."+path.Base(name)] = b
	}
	targets.Sign(signer)
	tb, _ := targets.ToBytes(false)
	snapshot.Signed.Meta["targets.json"] = metadata.MetaFile(1)
	snapshot.Sign(signer)
	sb, _ := snapshot.ToBytes(false)
	timestamp.Signed.Meta["snapshot.json"] = metadata.MetaFile(1)
	timestamp.Sign(signer)
	ts, _ := timestamp.ToBytes(false)
	root.Sign(signer)
	rb, _ := root.ToBytes(false)
	prefix := "/snapshots/" + strings.Repeat("a", 40) + "/metadata/"
	files[prefix+"1.targets.json"] = tb
	files[prefix+"1.snapshot.json"] = sb
	files[prefix+"timestamp.json"] = ts
	files["/index.json"] = []byte(`{"schemaVersion":1,"snapshotId":"` + strings.Repeat("a", 40) + `"}`)
	requests := []string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		if b, ok := files[r.URL.Path]; ok {
			w.Write(b)
		} else {
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	p := SourceProfile{ID: "mirror", Name: "Mirror", Revision: 1, Mode: "sedge-static-v1", PublisherID: "publisher", Enabled: true, Metadata: []Endpoint{{ID: "metadata", Kind: "sedge-static-v1", BaseURL: server.URL}}, Artifacts: []Endpoint{{ID: "artifacts", Kind: "sedge-static-v1", BaseURL: server.URL}}, Policy: SourcePolicy{TimeoutSeconds: 30, MaxDownloadBytes: 1 << 20}}
	service, err := New(Config{TrustDir: t.TempDir(), Root: rb, PublisherID: "publisher", RepositoryID: "12345678901234567890", Repository: "owner/repo", Profile: p, Network: NetworkPolicy{RootCAs: pool, Rules: []NetworkRule{{server.URL, []string{"127.0.0.1/32"}}}}, Platform: "linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.CheckWithBudget(context.Background(), 0); err == nil || len(requests) != 0 {
		t.Fatal("zero-budget metadata check reached the network")
	}
	if _, err = service.CheckWithBudget(context.Background(), 1); err == nil {
		t.Fatal("metadata check exceeded its caller budget")
	}
	if _, err = service.Check(context.Background()); err != nil {
		t.Fatalf("valid TUF chain failed: %v paths=%v", err, requests)
	}
	root.Signed.Version = 2
	root.Signatures = nil
	root.Sign(signer)
	rotated, _ := root.ToBytes(false)
	files[prefix+"2.root.json"] = rotated
	if _, err = service.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	delete(files, prefix+"2.root.json")
	if _, err = service.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	persisted, err := os.ReadFile(filepath.Join(service.cfg.TrustDir, "publisher", "metadata", "root.json"))
	if err != nil {
		t.Fatal(err)
	}
	savedRoot, err := metadata.Root().FromBytes(persisted)
	if err != nil || savedRoot.Signed.Version != 2 {
		t.Fatal("rotated root high-water reset to bootstrap root")
	}
	timestamp.Signed.Version = 2
	timestamp.Signatures = nil
	timestamp.Sign(signer)
	files[prefix+"timestamp.json"], _ = timestamp.ToBytes(false)
	if _, err = service.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	files[prefix+"timestamp.json"] = ts
	if _, err = service.Check(context.Background()); err == nil {
		t.Fatal("timestamp rollback accepted")
	}
	timestamp.Signed.Version = 3
	timestamp.Signed.Expires = time.Now().Add(-time.Hour)
	timestamp.Signatures = nil
	timestamp.Sign(signer)
	files[prefix+"timestamp.json"], _ = timestamp.ToBytes(false)
	if _, err = service.Check(context.Background()); err == nil {
		t.Fatal("expired metadata accepted")
	}
	files[prefix+"timestamp.json"] = []byte(`{"signed":{}}`)
	if _, err = service.Check(context.Background()); err == nil {
		t.Fatal("tampered metadata accepted")
	}
}

func TestQuarantinePersistsAndSeparatesEndpointCategories(t *testing.T) {
	profile := SourceProfile{ID: "source", Name: "Source", Revision: 1, Mode: "sedge-static-v1", PublisherID: "publisher", Enabled: true, Metadata: []Endpoint{{ID: "same", Kind: "sedge-static-v1", BaseURL: "https://metadata.example"}}, Artifacts: []Endpoint{{ID: "same", Kind: "sedge-static-v1", BaseURL: "https://artifacts.example"}}, Images: []ImageEndpoint{{ID: "same", RegistryOrigin: "https://registry.example", RepositoryMappings: []RepositoryMapping{{Logical: "ghcr.io/sorkai/core", Physical: "mirror/core"}}}}, Policy: SourcePolicy{TimeoutSeconds: 30, MaxDownloadBytes: 1 << 20, MaxProbeBytes: 1 << 20}}
	cfg := Config{TrustDir: t.TempDir(), Root: []byte("root"), PublisherID: "publisher", RepositoryID: "123456789", Repository: "owner/repo", Profile: profile, Platform: "linux/amd64"}
	service, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = service.quarantineEndpoint("artifact", "same", "digest_mismatch"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.TrustDir, "publisher", "quarantine.json"))
	if err != nil || !strings.Contains(string(raw), "digest_mismatch") {
		t.Fatalf("quarantine receipt missing: %v", err)
	}
	reloaded, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.isQuarantined("artifact", "same") || reloaded.isQuarantined("metadata", "same") || reloaded.isQuarantined("image", "same") {
		t.Fatal("quarantine category was not isolated")
	}
	cfg.Profile.Revision = 2
	changed, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if changed.isQuarantined("artifact", "same") {
		t.Fatal("quarantine leaked to a different source revision")
	}
}

func TestNativeAndPrefixMetadataPinOneCommit(t *testing.T) {
	for _, kind := range []string{"github-native", "github-prefix"} {
		t.Run(kind, func(t *testing.T) {
			var paths []string
			commit := strings.Repeat("a", 40)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.RequestURI())
				if strings.HasSuffix(r.URL.Path, "/commits/update-metadata") {
					w.Write([]byte(`{"sha":"` + commit + `"}`))
					return
				}
				if r.URL.Query().Get("ref") != commit || r.Header.Get("Accept") != "application/vnd.github.raw+json" {
					w.WriteHeader(400)
					return
				}
				w.Write([]byte("signed-bytes"))
			}))
			defer server.Close()
			pool := x509.NewCertPool()
			pool.AddCert(server.Certificate())
			s := &Service{cfg: Config{Repository: "owner/repo", Network: NetworkPolicy{RootCAs: pool, Rules: []NetworkRule{{server.URL, []string{"127.0.0.1/32"}}}}}}
			meta, _, fetcher, err := s.metadataLocation(context.Background(), Endpoint{Kind: kind, BaseURL: server.URL}, &budget{remaining: 1 << 20})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = fetcher.DownloadFile(meta+"timestamp.json", 100, time.Second); err != nil {
				t.Fatal(err)
			}
			if len(paths) != 2 || !strings.HasSuffix(paths[1], "?ref="+commit) {
				t.Fatalf("metadata commit not pinned: %v", paths)
			}
			if kind == "github-prefix" && !strings.HasPrefix(paths[0], "/https://api.github.com/repos/owner/repo/") {
				t.Fatalf("prefix did not wrap server-generated GitHub locator: %v", paths)
			}
		})
	}
}

func TestOCITokenRealmScopeAndBudgetDenied(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://unregistered.invalid/token",service="registry",scope="repository:evil/repo:pull"`)
		w.WriteHeader(401)
	}))
	defer server.Close()
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	s := &Service{cfg: Config{Network: NetworkPolicy{RootCAs: pool, Rules: []NetworkRule{{server.URL, []string{"127.0.0.1/32"}}}}}}
	tr, _ := newTransport(context.Background(), s.cfg, []string{server.URL}, &budget{remaining: 100})
	_, err := s.ociGet(tr, ImageEndpoint{RegistryOrigin: server.URL}, "owner/repo", "manifests", "sha256:"+strings.Repeat("0", 64), 100)
	if err == nil || requests != 1 {
		t.Fatal("unregistered token realm followed")
	}
	if (&budget{remaining: 3}).take(4) == nil {
		t.Fatal("budget overflow accepted")
	}
}

func TestConfigJSONRoundTripExcludesRuntimeTrustHooks(t *testing.T) {
	c := Config{TrustDir: "/host/trust", Root: []byte("public bootstrap bytes loaded independently"), PublisherID: "publisher", RepositoryID: "9007199254740993", Network: NetworkPolicy{RootCAs: x509.NewCertPool(), LookupIP: func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }, Rules: []NetworkRule{{Origin: "https://mirror.example", CIDRs: []string{"10.20.30.0/24"}}}}}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "LookupIP") || strings.Contains(string(b), "RootCAs") || strings.Contains(string(b), "bootstrap") {
		t.Fatal("runtime trust hook serialized")
	}
	var decoded Config
	if err = json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.RepositoryID != c.RepositoryID || len(decoded.Network.Rules) != 1 || decoded.Root != nil || decoded.Network.LookupIP != nil {
		t.Fatal("configuration identity round trip failed")
	}
}

func TestETagCacheReusesBytesWithoutBudgetAndRateLimitStopsReconnect(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path == "/limited" {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			return
		}
		if r.Header.Get("If-None-Match") == "signed-v1" {
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", "signed-v1")
		w.Write([]byte("signed-payload"))
	}))
	defer server.Close()
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	c := Config{cache: newResponseCache(), Network: NetworkPolicy{RootCAs: pool, Rules: []NetworkRule{{server.URL, []string{"127.0.0.1/32"}}}}}
	b := &budget{remaining: 100}
	tr, _ := newTransport(context.Background(), c, []string{server.URL}, b)
	first, _, err := tr.get(server.URL+"/object", "", 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	used := b.used
	second, _, err := tr.get(server.URL+"/object", "", 100, nil)
	if err != nil || string(first) != string(second) || b.used != used {
		t.Fatal("conditional response did not preserve bytes and traffic accounting")
	}
	if _, _, err = tr.get(server.URL+"/limited", "", 100, nil); err == nil {
		t.Fatal("rate limit ignored")
	}
	before := requests
	if _, _, err = tr.get(server.URL+"/object", "", 100, nil); err == nil || requests != before {
		t.Fatal("rate-limited endpoint reconnected before Retry-After")
	}
}

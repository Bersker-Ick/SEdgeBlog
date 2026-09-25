package updatefeed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestOCIMirrorRealDockerBothArchitectures(t *testing.T) {
	if err := exec.Command("docker", "version", "--format", "{{.Server.Version}}").Run(); err != nil {
		t.Skip("Docker unavailable: OCI import integration requires local Docker")
	}
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			var layer bytes.Buffer
			tw := tar.NewWriter(&layer)
			data := []byte("SEdgeBlog isolated OCI import " + newID())
			tw.WriteHeader(&tar.Header{Name: "update-test.txt", Mode: 0644, Size: int64(len(data))})
			tw.Write(data)
			tw.Close()
			var compressed bytes.Buffer
			gz := gzip.NewWriter(&compressed)
			gz.Write(layer.Bytes())
			gz.Close()
			config, _ := json.Marshal(map[string]any{"architecture": arch, "os": "linux", "created": time.Now().UTC(), "rootfs": map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + SHA256(layer.Bytes())}}, "config": map[string]any{}})
			configDigest := "sha256:" + SHA256(config)
			t.Cleanup(func() {
				exec.Command("docker", "image", "rm", "sedge-update-import:"+strings.TrimPrefix(configDigest, "sha256:")).Run()
			})
			manifest := ociManifest{SchemaVersion: 2, MediaType: "application/vnd.oci.image.manifest.v1+json", Config: ociDescriptor{MediaType: "application/vnd.oci.image.config.v1+json", Digest: configDigest, Size: int64(len(config))}, Layers: []ociDescriptor{{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Digest: "sha256:" + SHA256(compressed.Bytes()), Size: int64(compressed.Len())}}}
			mb, _ := json.Marshal(manifest)
			md := "sha256:" + SHA256(mb)
			desc := ociDescriptor{Digest: md, Size: int64(len(mb)), MediaType: manifest.MediaType}
			desc.Platform.OS = "linux"
			desc.Platform.Architecture = arch
			index := ociManifest{SchemaVersion: 2, MediaType: "application/vnd.oci.image.index.v1+json", Manifests: []ociDescriptor{desc}}
			ib, _ := json.Marshal(index)
			id := "sha256:" + SHA256(ib)
			files := map[string][]byte{"/v2/mirror/core/manifests/" + id: ib, "/v2/mirror/core/manifests/" + md: mb, "/v2/mirror/core/blobs/" + configDigest: config, "/v2/mirror/core/blobs/" + manifest.Layers[0].Digest: compressed.Bytes()}
			key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
			keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
			payload, _ := json.Marshal(map[string]any{"critical": map[string]any{"type": "cosign container image signature", "identity": map[string]string{"docker-reference": "ghcr.io/sorkai/core"}, "image": map[string]string{"docker-manifest-digest": id}}})
			h := sha256.Sum256(payload)
			sig, _ := key.Sign(rand.Reader, h[:], crypto.SHA256)
			encoded := []byte(base64.StdEncoding.EncodeToString(sig))
			files["/objects/sha256/"+SHA256(payload)] = payload
			files["/objects/sha256/"+SHA256(encoded)] = encoded
			requests := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if b, ok := files[r.URL.Path]; ok {
					w.Write(b)
				} else {
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			pool := x509.NewCertPool()
			pool.AddCert(server.Certificate())
			s := &Service{cfg: Config{Platform: "linux/" + arch, DockerBinary: "docker", Network: NetworkPolicy{RootCAs: pool, Rules: []NetworkRule{{server.URL, []string{"127.0.0.1/32"}}}}, Profile: SourceProfile{Artifacts: []Endpoint{{ID: "objects", Kind: "sedge-static-v1", BaseURL: server.URL}}, Images: []ImageEndpoint{{ID: "images", RegistryOrigin: server.URL, RepositoryMappings: []RepositoryMapping{{"ghcr.io/sorkai/core", "mirror/core"}}}}}}, keys: KeyPolicy{Keys: map[string]SigningKey{"test": {keyPEM, []string{"system"}}}}, quarantined: map[string]bool{}}
			image := Image{Role: "core", Repository: "ghcr.io/sorkai/core", IndexDigest: id, Platforms: map[string]ImagePlatform{"linux/" + arch: {ManifestDigest: md, ConfigDigest: configDigest, DownloadBytes: 1 << 20, ExpandedBytes: 1 << 20}}, Signature: Artifact{Name: "signature-payload", SHA256: SHA256(payload), Length: int64(len(payload)), SignatureSHA256: SHA256(encoded), SignatureLength: int64(len(encoded)), KeyID: "test"}}
			directory := t.TempDir()
			got, err := s.fetchImage(context.Background(), image, directory, &budget{remaining: 8 << 20}, true)
			if err != nil || !ociDigest.MatchString(got) {
				tr, _ := newTransport(context.Background(), s.cfg, []string{server.URL}, &budget{remaining: 8 << 20})
				_, cause := s.imageFromEndpoint(tr, s.cfg.Profile.Images[0], "mirror/core", image, image.Platforms["linux/"+arch], t.TempDir(), true)
				t.Fatalf("real image import failed %s %v; cause %v", got, err, cause)
			}
			beforeReuseRequests := requests
			bundle := Bundle{Directory: directory, Release: Release{Images: []Image{image}}, Images: map[string]string{"core": "untrusted-stale-id"}}
			for pass := 0; pass < 2; pass++ {
				if pass == 1 {
					if err := exec.Command("docker", "image", "rm", "sedge-update-import:"+strings.TrimPrefix(configDigest, "sha256:")).Run(); err != nil {
						t.Fatal(err)
					}
				}
				checked, err := s.RevalidateBundle(context.Background(), bundle)
				if err != nil || !ociDigest.MatchString(checked.Images["core"]) || checked.DownloadedBytes != 0 {
					t.Fatalf("offline archive reuse/reload failed: %v", err)
				}
			}
			if requests != beforeReuseRequests {
				t.Fatal("offline cache validation made a network request")
			}
			files["/v2/mirror/core/manifests/"+id] = []byte("tampered")
			if _, err = s.fetchImage(context.Background(), image, t.TempDir(), &budget{remaining: 8 << 20}, true); err == nil || !s.isQuarantined("image", "images") {
				t.Fatal("tampered OCI accepted or not quarantined")
			}
			_ = strings.Builder{}
		})
	}
}

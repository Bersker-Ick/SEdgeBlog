package updatefeed

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReleaseCatalogAndVerifiedAtomicMirror(t *testing.T) {
	dir := t.TempDir()
	root := metadata.Root(time.Now().Add(365 * 24 * time.Hour))
	root.Signed.ConsistentSnapshot = true
	keyFiles := map[string]string{}
	for _, role := range []string{"targets", "snapshot", "timestamp", "system", "theme", "updater"} {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		der, _ := x509.MarshalPKCS8PrivateKey(key)
		file := filepath.Join(dir, role+".pem")
		os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600)
		keyFiles[role] = file
		if role == "targets" || role == "snapshot" || role == "timestamp" {
			pub, _ := metadata.KeyFromPublicKey(&key.PublicKey)
			root.Signed.AddKey(pub, role)
		}
	}
	signers := []signature.Signer{}
	for i := 0; i < 3; i++ {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		pub, _ := metadata.KeyFromPublicKey(&key.PublicKey)
		root.Signed.AddKey(pub, "root")
		signer, _ := signature.LoadSigner(key, crypto.SHA256)
		signers = append(signers, signer)
	}
	root.Signed.Roles["root"].Threshold = 2
	root.Sign(signers[0])
	root.Sign(signers[1])
	rootBytes, _ := root.ToBytes(false)
	rootFile := filepath.Join(dir, "root.json")
	os.WriteFile(rootFile, rootBytes, 0600)
	artifactKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pubDER, _ := x509.MarshalPKIXPublicKey(&artifactKey.PublicKey)
	policy, _ := json.Marshal(KeyPolicy{PublisherID: "publisher", Keys: map[string]SigningKey{"artifact": {string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})), []string{"system", "theme", "updater"}}}})
	policyFile := filepath.Join(dir, "policy.json")
	os.WriteFile(policyFile, policy, 0600)
	output := filepath.Join(dir, "prepared")
	input := CatalogBuild{RootFile: rootFile, PolicyFile: policyFile, OutputDirectory: output, SnapshotID: strings.Repeat("b", 40), Version: 1, KeyFiles: keyFiles}
	if err := BuildCatalog(input); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPreparedMirror(output, rootFile); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "mirror")
	if err := SyncPreparedMirror(output, destination, rootFile); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(destination, "index.json"))
	if err := VerifyPreparedMirror(destination, rootFile); err != nil {
		t.Fatal(err)
	}
	next := input
	next.OutputDirectory = filepath.Join(dir, "next-prepared")
	next.SnapshotID = strings.Repeat("c", 40)
	next.Version = 2
	next.PreviousMetadata = filepath.Join(output, "snapshots", input.SnapshotID, "metadata")
	if err := BuildCatalog(next); err != nil {
		t.Fatal(err)
	}
	if err := SyncPreparedMirror(next.OutputDirectory, destination, rootFile); err != nil {
		t.Fatal(err)
	}
	if err := SyncPreparedMirror(output, destination, rootFile); err == nil {
		t.Fatal("mirror rollback to signed prior version accepted")
	}
	before, _ = os.ReadFile(filepath.Join(destination, "index.json"))
	os.WriteFile(filepath.Join(output, "snapshots", input.SnapshotID, "metadata", "timestamp.json"), []byte("tampered"), 0600)
	if err := SyncPreparedMirror(output, destination, rootFile); err == nil {
		t.Fatal("tampered prepared mirror promoted")
	}
	after, _ := os.ReadFile(filepath.Join(destination, "index.json"))
	if string(before) != string(after) {
		t.Fatal("failed mirror sync replaced active index")
	}
}

func TestFixtureRetainsDistinctExecutorKindIdentities(t *testing.T) {
	binding := map[string]RuntimeBinding{"linux/arm64": {RuntimeDigest: "runtime", ExecutorDigest: strings.Repeat("a", 64)}}
	executor := Image{Role: "executor", Platforms: map[string]ImagePlatform{"linux/arm64": {ConfigDigest: "sha256:" + strings.Repeat("a", 64)}}}
	media := Image{Role: "media", Platforms: map[string]ImagePlatform{"linux/arm64": {ConfigDigest: "sha256:" + strings.Repeat("b", 64)}}}
	if bindFixturePlatforms(&executor, binding) != nil || bindFixturePlatforms(&media, binding) != nil {
		t.Fatal("measured image mapping rejected")
	}
	if executor.Platforms["linux/arm64"].ExecutorDigest == media.Platforms["linux/arm64"].ExecutorDigest {
		t.Fatal("media image inherited build executor identity")
	}
	executor.Platforms["linux/arm64"] = ImagePlatform{ConfigDigest: "sha256:" + strings.Repeat("c", 64)}
	if bindFixturePlatforms(&executor, binding) == nil {
		t.Fatal("mismatched measured executor binding accepted")
	}
}

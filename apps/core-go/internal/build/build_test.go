package build

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func savedArtifact(t *testing.T) (Object, string, Manifest) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "artifact")
	os.Mkdir(dir, 0700)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>checked</html>"), 0600)
	bundle := Object{field("schemaVersion", 2), field("releaseId", "release-1"), field("generation", 1)}
	source, _ := encode(bundle)
	files, e := Inventory(dir)
	if e != nil {
		t.Fatal(e)
	}
	encoded, _ := FilesJSON(files)
	manifest := Manifest{SchemaVersion: 1, ReleaseID: "release-1", Generation: 1, BundleSHA256: hash(source), Files: files, SHA256: hash(encoded)}
	return bundle, dir, manifest
}
func TestRecoverPendingArtifactWithoutRepeatingExecution(t *testing.T) {
	bundle, dir, manifest := savedArtifact(t)
	b, _ := json.Marshal(manifest)
	os.WriteFile(dir+".manifest.pending.json", b, 0600)
	s := &Service{}
	artifact, e := s.Build(context.Background(), bundle, dir)
	if e != nil || artifact.Manifest.SHA256 != manifest.SHA256 {
		t.Fatal("owned pending manifest not recovered", e)
	}
	if _, e = os.Stat(dir + ".manifest.pending.json"); !os.IsNotExist(e) {
		t.Fatal("pending manifest not finalized")
	}
	if _, e = VerifyArtifact(dir, "other-release"); e == nil {
		t.Fatal("wrong release accepted")
	}
	os.WriteFile(filepath.Join(dir, "unexpected.txt"), []byte("extra"), 0600)
	if _, e = VerifyArtifact(dir, "release-1"); e == nil {
		t.Fatal("unlisted file accepted")
	}
}
func TestForeignArtifactAndLinksStayRejected(t *testing.T) {
	bundle, dir, manifest := savedArtifact(t)
	manifest.BundleSHA256 = strings.Repeat("0", 64)
	b, _ := json.Marshal(manifest)
	pending := dir + ".manifest.pending.json"
	os.WriteFile(pending, b, 0600)
	s := &Service{}
	if _, e := s.Build(context.Background(), bundle, dir); e == nil {
		t.Fatal("foreign pending accepted")
	}
	if got, e := os.ReadFile(pending); e != nil || string(got) != string(b) {
		t.Fatal("foreign pending removed")
	}
	if e := os.Symlink(filepath.Join(dir, "index.html"), filepath.Join(dir, "link.html")); e != nil {
		t.Fatal(e)
	}
	if _, e := Inventory(dir); e == nil {
		t.Fatal("artifact symlink accepted")
	}
}
func TestBundledAssetsValidateBeforeExposureAndDeliveryHeaders(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "versions", "v1"), 0700)
	body := []byte("document content")
	os.WriteFile(filepath.Join(root, "versions", "v1", "file.pdf"), body, 0600)
	file := Object{field("path", "/_media/v1/pdf/f1.pdf"), field("versionId", "v1"), field("fileId", "f1"), field("mime", "application/pdf"), field("sha256", hash(body)), field("size", len(body)), field("sourcePath", "versions/v1/file.pdf")}
	dist := t.TempDir()
	if e := MergeBundledAssets(dist, []any{file}, root); e != nil {
		t.Fatal(e)
	}
	if e := WriteDeliveryHeaders(dist); e != nil {
		t.Fatal(e)
	}
	headers, e := os.ReadFile(filepath.Join(dist, "_headers"))
	if e != nil {
		t.Fatal(e)
	}
	text := string(headers)
	if strings.Count(text, "/_media/*.pdf\n") != 1 || !strings.Contains(text, "Content-Disposition: attachment") || !strings.Contains(text, "Content-Security-Policy: default-src 'none'; sandbox") || !strings.Contains(text, "Content-Type: application/pdf") {
		t.Fatal("PDF header policy incomplete")
	}
	public := PublicBundle(Object{field("localAssets", []any{file})})
	encoded, _ := encode(public)
	if strings.Contains(string(encoded), "sourcePath") || strings.Contains(string(encoded), "versions/v1") {
		t.Fatal("private local path sent to theme")
	}
	bad := append(Object{}, file...)
	for i, f := range bad {
		if f.Name == "sourcePath" {
			bad[i].Value = "versions/../../escape"
		}
	}
	if e = MergeBundledAssets(t.TempDir(), []any{bad}, root); e == nil {
		t.Fatal("traversal source accepted")
	}
	os.Remove(filepath.Join(root, "versions", "v1", "file.pdf"))
	os.Symlink(filepath.Join(dist, "_media", "v1", "pdf", "f1.pdf"), filepath.Join(root, "versions", "v1", "file.pdf"))
	if e = MergeBundledAssets(t.TempDir(), []any{file}, root); e == nil {
		t.Fatal("symlink source accepted")
	}
}

package updatefeed

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cachedTestArchive(t *testing.T, mutate string) (string, ImagePlatform) {
	t.Helper()
	dir := t.TempDir()
	layer := []byte("isolated cached image layer")
	config, _ := json.Marshal(map[string]any{"os": "linux", "architecture": "arm64", "rootfs": map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + SHA256(layer)}}})
	p := ImagePlatform{ConfigDigest: "sha256:" + SHA256(config), ExpandedBytes: 1024}
	name := strings.TrimPrefix(p.ConfigDigest, "sha256:") + ".json"
	tag := "sedge-update-import:" + strings.TrimPrefix(p.ConfigDigest, "sha256:")
	manifest, _ := json.Marshal([]archiveManifest{{Config: name, RepoTags: []string{tag}, Layers: []string{"layers/000.tar"}}})
	if mutate == "layer" {
		layer = []byte("changed layer")
	}
	if mutate == "config" {
		config = append(config, ' ')
	}
	path := filepath.Join(dir, "core.docker.tar")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(file)
	for _, entry := range []struct {
		name string
		data []byte
	}{{name, config}, {"layers/000.tar", layer}, {"manifest.json", manifest}} {
		if err := tw.WriteHeader(&tar.Header{Name: entry.name, Mode: 0600, Size: int64(len(entry.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if mutate == "duplicate" {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(config))})
		tw.Write(config)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	file.Close()
	return path, p
}
func TestCachedArchiveRevalidatesConfigurationLayersAndBudget(t *testing.T) {
	for _, mutation := range []string{"", "config", "layer", "duplicate"} {
		t.Run(mutation, func(t *testing.T) {
			path, p := cachedTestArchive(t, mutation)
			_, err := verifyImageArchive(context.Background(), path, "linux/arm64", p)
			if (err == nil) != (mutation == "") {
				t.Fatalf("unexpected verification %v", err)
			}
		})
	}
	path, p := cachedTestArchive(t, "")
	if _, err := verifyImageArchive(context.Background(), path, "linux/amd64", p); err == nil {
		t.Fatal("wrong platform accepted")
	}
	p.ExpandedBytes = 1
	if _, err := verifyImageArchive(context.Background(), path, "linux/arm64", p); err == nil {
		t.Fatal("expansion budget exceeded")
	}
}
func TestCachedArtifactsIgnoreCallerPathsAndRejectTamper(t *testing.T) {
	dir := t.TempDir()
	data := []byte("signed theme bytes")
	path := filepath.Join(dir, "theme.zip")
	os.WriteFile(path, data, 0600)
	bundle := Bundle{Directory: dir, Release: Release{Artifacts: []Artifact{{Name: "theme.zip", SHA256: SHA256(data), Length: int64(len(data))}}}, Artifacts: map[string]string{"theme.zip": "/untrusted/caller/path"}}
	service := &Service{}
	verified, err := service.RevalidateBundle(context.Background(), bundle)
	if err != nil || verified.Artifacts["theme.zip"] != path || verified.DownloadedBytes != 0 {
		t.Fatalf("valid offline bundle rejected %v", err)
	}
	os.WriteFile(path, []byte("changed bytes"), 0600)
	if _, err = service.RevalidateBundle(context.Background(), bundle); err == nil {
		t.Fatal("tampered artifact accepted")
	}
	os.Remove(path)
	os.Symlink("/etc/passwd", path)
	if _, err = service.RevalidateBundle(context.Background(), bundle); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestCachedMissingFileIsAMissNotLocalStorageFailure(t *testing.T) {
	service := &Service{}
	_, err := service.RevalidateBundle(context.Background(), Bundle{Directory: t.TempDir(), Release: Release{Artifacts: []Artifact{{Name: "missing.zip", Length: 1, SHA256: strings.Repeat("0", 64)}}}})
	if err == nil || errors.Is(err, ErrLocalStorage) {
		t.Fatalf("missing cache file classified as host storage fault: %v", err)
	}
}

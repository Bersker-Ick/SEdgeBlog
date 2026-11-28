package build_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/builder"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func sha256Of(t *testing.T, body []byte) string {
	t.Helper()
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func artifactZip(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, body := range map[string]string{
		"index.html":           `<html><head><title>首页</title></head></html>`,
		"404.html":             `<html><head><title>404</title></head></html>`,
		"rss.xml":              `<rss></rss>`,
		"sitemap.xml":          `<urlset></urlset>`,
		"robots.txt":           "User-agent: *",
		"pagefind/pagefind.js": "x",
		"hello/index.html":     `<html><head><title>文章</title><link rel="canonical" href="/hello/"></head></html>`,
	} {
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

func testBundle() build.Object {
	return build.Object{
		{Name: "schemaVersion", Value: 2},
		{Name: "releaseId", Value: "rel-e2e"},
		{Name: "generation", Value: 1},
		{Name: "settings", Value: build.Object{{Name: "enhancements", Value: build.Object{{Name: "pwa", Value: false}}}}},
		{Name: "contents", Value: []any{build.Object{{Name: "path", Value: "/hello/"}}}},
		{Name: "localAssets", Value: []any{}},
		{Name: "theme", Value: build.Object{
			{Name: "id", Value: "dream"},
			{Name: "version", Value: "1.0.0"},
			{Name: "packageDigest", Value: strings.Repeat("a", 64)},
			{Name: "themeApiVersion", Value: "1.0.0"},
			{Name: "settingsSchemaVersion", Value: 1},
			{Name: "configRevision", Value: 0},
			{Name: "options", Value: build.Object{}},
			{Name: "runtimeDigest", Value: strings.Repeat("c", 64)},
		}},
	}
}

// TestDeviceBuildEndToEnd drives the real device channel: pair, claim, download
// both frozen inputs, upload a validated zip, and let Build finalize the same way
// the executor path does.
func TestDeviceBuildEndToEnd(t *testing.T) {
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	theme := filepath.Join(t.TempDir(), "theme.zip")
	if e = os.WriteFile(theme, []byte("theme-package"), 0600); e != nil {
		t.Fatal(e)
	}
	devices := &builder.Service{DB: db, DataDir: t.TempDir(), ServerCommit: "abc1234", RuntimeDigest: strings.Repeat("c", 64), ValidateArtifact: build.ValidateDeviceArtifact, Lease: 5 * time.Minute}
	service := &build.Service{DB: db, Builder: devices, Placement: func(context.Context) (string, error) { return "builder", nil }, ThemeArchive: func(context.Context, string) (string, error) { return theme, nil }, BuilderAwait: 10 * time.Second}

	code, _, e := devices.CreatePairingCode(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	pair, e := devices.Pair(ctx, builder.PairInput{Code: code, Name: "测试设备", Commit: "abc1234", NodeVersion: builder.RuntimeNodeVersion, Platform: "win32", Arch: "x64", RuntimeDigest: strings.Repeat("c", 64), SourceManifestSHA256: strings.Repeat("b", 64)})
	if e != nil {
		t.Fatal(e)
	}
	device, e := devices.Device(ctx, pair.Token)
	if e != nil {
		t.Fatal(e)
	}

	directory := filepath.Join(t.TempDir(), "releases", "rel-e2e")
	built := make(chan *build.Artifact, 1)
	failures := make(chan error, 1)
	go func() {
		artifact, e := service.Build(ctx, testBundle(), directory)
		if e != nil {
			failures <- e
			return
		}
		built <- artifact
	}()

	var task *builder.TaskView
	deadline := time.Now().Add(10 * time.Second)
	for task == nil {
		if time.Now().After(deadline) {
			t.Fatal("no builder task claimed")
		}
		claimed, e := devices.Claim(ctx, device, 1)
		if e != nil {
			t.Fatal(e)
		}
		task = claimed
	}
	if task.ReleaseID != "rel-e2e" || task.RuntimeDigest != strings.Repeat("c", 64) {
		t.Fatalf("task = %+v", task)
	}
	for _, file := range task.Input.Files {
		path, meta, e := devices.InputFile(ctx, device, task.ID, file.Name)
		if e != nil {
			t.Fatal(e)
		}
		body, e := os.ReadFile(path)
		if e != nil || int64(len(body)) != meta.Size || meta.SHA256 != file.SHA256 {
			t.Fatalf("input %s mismatch: %v", file.Name, e)
		}
	}
	payload := artifactZip(t)
	if state, e := devices.Store(ctx, device, task.ID, bytes.NewReader(payload), sha256Of(t, payload)); e != nil || state != builder.TaskVerified {
		t.Fatalf("upload = %q %v", state, e)
	}
	select {
	case artifact := <-built:
		if artifact.Manifest.Theme == nil || artifact.Manifest.Theme.PackageDigest != strings.Repeat("a", 64) {
			t.Fatalf("theme identity lost: %+v", artifact.Manifest)
		}
		if !bytes.Contains(artifact.Manifest.BuiltBy, []byte("测试设备")) {
			t.Fatalf("builtBy missing: %s", artifact.Manifest.BuiltBy)
		}
		for _, name := range []string{"index.html", "_headers", "release.json"} {
			if _, e := os.Stat(filepath.Join(directory, name)); e != nil {
				t.Fatalf("finalized file %s missing: %v", name, e)
			}
		}
	case err := <-failures:
		t.Fatal(err)
	case <-time.After(15 * time.Second):
		t.Fatal("build did not finish after a verified upload")
	}
}

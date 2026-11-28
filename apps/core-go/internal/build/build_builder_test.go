package build

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type fakeBuilder struct {
	input    []byte
	zipPath  string
	requests int
	last     BuilderRequest
}

func (f *fakeBuilder) EnqueueBuild(_ context.Context, request BuilderRequest) (string, error) {
	f.requests++
	f.last = request
	if f.zipPath != "" {
		return "bld-test", nil
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, _ := writer.Create("index.html")
	entry.Write([]byte("<html><head><title>ok</title></head></html>"))
	writer.Close()
	path := filepath.Join(os.TempDir(), "sedge-builder-fake-"+database.MustID()+".zip")
	if e := os.WriteFile(path, buffer.Bytes(), 0600); e != nil {
		return "", e
	}
	f.zipPath = path
	return "bld-test", nil
}

func (f *fakeBuilder) AwaitBuild(context.Context, string) (string, json.RawMessage, error) {
	return f.zipPath, json.RawMessage(`{"type":"builder","deviceId":"dev-1","name":"台式机","platform":"win32","nodeVersion":"24.20.0","arch":"x64"}`), nil
}

func TestBuildFromDeviceArtifactKeepsFinalizeUnchanged(t *testing.T) {
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	theme := filepath.Join(t.TempDir(), "theme.zip")
	if e = os.WriteFile(theme, []byte("theme"), 0600); e != nil {
		t.Fatal(e)
	}
	builder := &fakeBuilder{}
	service := &Service{DB: db, Builder: builder, Placement: func(context.Context) (string, error) { return "builder", nil }, ThemeArchive: func(context.Context, string) (string, error) { return theme, nil }}
	bundle := Object{
		field("schemaVersion", 2),
		field("releaseId", "rel-1"),
		field("generation", 1),
		field("theme", Object{
			field("id", "dream"), field("version", "1.0.0"), field("packageDigest", strings.Repeat("a", 64)),
			field("themeApiVersion", "1.0.0"), field("settingsSchemaVersion", 1), field("configRevision", 0),
			field("runtimeDigest", strings.Repeat("c", 64)),
			field("options", Object{}),
		}),
		field("localAssets", []any{}),
	}
	directory := filepath.Join(t.TempDir(), "releases", "rel-1")
	artifact, e := service.Build(context.Background(), bundle, directory)
	if e != nil {
		t.Fatal(e)
	}
	if builder.requests != 1 {
		t.Fatalf("builder requests = %d", builder.requests)
	}
	if len(builder.last.BundleJSON) == 0 || builder.last.ThemeArchivePath != theme || builder.last.BundleSHA256 == "" {
		t.Fatalf("frozen request incomplete: %+v", builder.last)
	}
	if artifact.Manifest.Theme == nil || artifact.Manifest.Theme.PackageDigest != strings.Repeat("a", 64) {
		t.Fatalf("theme identity lost: %+v", artifact.Manifest.Theme)
	}
	if !bytes.Contains(artifact.Manifest.BuiltBy, []byte(`"deviceId":"dev-1"`)) {
		t.Fatalf("built_by not recorded in manifest: %s", artifact.Manifest.BuiltBy)
	}
	for _, name := range []string{"index.html", "_headers", "release.json"} {
		if _, e := os.Stat(filepath.Join(directory, name)); e != nil {
			t.Fatalf("finalized file %s missing: %v", name, e)
		}
	}
	row, e := db.One(context.Background(), "SELECT builder_task_id,executor_task_id,built_by FROM go_artifact_builds WHERE output_dir=?", directory)
	if e != nil || row == nil {
		t.Fatalf("build receipt missing: %v", e)
	}
	if row.String("builder_task_id") != "bld-test" || row.String("executor_task_id") != "" || !strings.Contains(row.String("built_by"), "dev-1") {
		t.Fatalf("receipt = %v", row)
	}
}

func TestBuildPlacementFailureDoesNotTouchArtifact(t *testing.T) {
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	service := &Service{DB: db, Builder: &fakeBuilder{}, Placement: func(context.Context) (string, error) { return "", os.ErrDeadlineExceeded }, ThemeArchive: func(context.Context, string) (string, error) { return "", nil }}
	bundle := Object{field("schemaVersion", 2), field("releaseId", "rel-2"), field("generation", 1), field("theme", Object{
		field("id", "dream"), field("version", "1.0.0"), field("packageDigest", strings.Repeat("a", 64)),
		field("themeApiVersion", "1.0.0"), field("settingsSchemaVersion", 1), field("configRevision", 0), field("options", Object{}), field("runtimeDigest", strings.Repeat("c", 64)),
	})}
	if _, e = service.Build(context.Background(), bundle, filepath.Join(t.TempDir(), "out")); e == nil {
		t.Fatal("placement failure ignored")
	}
}

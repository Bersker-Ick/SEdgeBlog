package updatefeed

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/theupdateframework/go-tuf/v2/metadata"
)

func TestFixtureOmissionsKeepHistoryAndRejectVersionRewrite(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "theme.zip")
	if err := os.WriteFile(archive, []byte("isolated test archive bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	makeEntry := func(id, version string) FixtureRelease {
		r := Release{SchemaVersion: 1, ID: id, Kind: "theme", Version: version, Channel: "stable", ThemeID: "test-theme", PackageDigest: strings.Repeat("a", 64), Changes: []string{}, Platforms: []string{"linux/amd64"}, FromVersions: []string{}, Images: []Image{}, Artifacts: []Artifact{}, RollbackVersions: []string{}, RuntimeBindings: map[string]RuntimeBinding{}, DatabaseMigration: MigrationSpec{FromFingerprint: strings.Repeat("b", 64), ToFingerprint: strings.Repeat("b", 64)}, ConfigurationMigration: MigrationSpec{FromFingerprint: strings.Repeat("b", 64), ToFingerprint: strings.Repeat("b", 64)}}
		path := filepath.Join(root, id+".json")
		b, _ := json.Marshal(r)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		return FixtureRelease{ManifestFile: path, ArtifactFile: archive}
	}
	first := filepath.Join(root, "first")
	if err := BuildTestFixture(TestFixtureBuild{OutputDirectory: first, Manifests: []FixtureRelease{makeEntry("theme-one", "1.0.0")}}); err != nil {
		t.Fatal(err)
	}
	index, _ := os.ReadFile(filepath.Join(first, "feed", "index.json"))
	var pointer struct {
		SnapshotID string `json:"snapshotId"`
	}
	json.Unmarshal(index, &pointer)
	oldTimestamp := filepath.Join("feed", "snapshots", pointer.SnapshotID, "metadata", "timestamp.json")
	oldBytes, _ := os.ReadFile(filepath.Join(first, oldTimestamp))
	second := filepath.Join(root, "second")
	if err := BuildTestFixture(TestFixtureBuild{PreviousFixtureDirectory: first, OutputDirectory: second, OmitReleaseIDs: []string{"theme-one"}, Manifests: []FixtureRelease{makeEntry("theme-two", "2.0.0")}}); err != nil {
		t.Fatal(err)
	}
	retained, _ := os.ReadFile(filepath.Join(second, oldTimestamp))
	if !bytes.Equal(oldBytes, retained) {
		t.Fatal("historical signed snapshot changed")
	}
	firstRoot, _ := os.ReadFile(filepath.Join(first, "test-trusted-root.json"))
	secondRoot, _ := os.ReadFile(filepath.Join(second, "test-trusted-root.json"))
	if !bytes.Equal(firstRoot, secondRoot) {
		t.Fatal("fixture root changed")
	}
	index, _ = os.ReadFile(filepath.Join(second, "feed", "index.json"))
	json.Unmarshal(index, &pointer)
	newBytes, _ := os.ReadFile(filepath.Join(second, "feed", "snapshots", pointer.SnapshotID, "metadata", "timestamp.json"))
	ts, err := metadata.Timestamp().FromBytes(newBytes)
	if err != nil || ts.Signed.Version != 2 {
		t.Fatal("TUF version did not advance", err)
	}
	catalogs, _ := filepath.Glob(filepath.Join(second, "feed", "snapshots", pointer.SnapshotID, "targets", "theme", "*.catalog.json"))
	if len(catalogs) != 1 {
		t.Fatal("theme catalog missing", catalogs)
	}
	cat, _ := os.ReadFile(catalogs[0])
	if bytes.Contains(cat, []byte("theme-one")) || !bytes.Contains(cat, []byte("theme-two")) {
		t.Fatal("omitted release remained active", string(cat))
	}
	if err := BuildTestFixture(TestFixtureBuild{PreviousFixtureDirectory: second, OutputDirectory: filepath.Join(root, "rewrite"), Manifests: []FixtureRelease{makeEntry("changed-id", "1.0.0")}}); err == nil || !strings.Contains(err.Error(), "kind/theme/version") {
		t.Fatal("omitted version identity could be rewritten", err)
	}
	third := filepath.Join(root, "third")
	if err := BuildTestFixture(TestFixtureBuild{PreviousFixtureDirectory: second, OutputDirectory: third, Manifests: []FixtureRelease{makeEntry("theme-three", "3.0.0")}}); err != nil {
		t.Fatal(err)
	}
	omissions, _ := os.ReadFile(filepath.Join(third, "test-omitted-release-ids.json"))
	if !bytes.Contains(omissions, []byte("theme-one")) {
		t.Fatal("omission did not persist")
	}
}

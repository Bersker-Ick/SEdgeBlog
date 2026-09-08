package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateConfigurationRevisionTracksFilesWithoutEnvironmentClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "executors.json")
	if e := os.WriteFile(path, []byte(`{"version":1}`), 0600); e != nil {
		t.Fatal(e)
	}
	paths := map[string]string{"SEDGE_EXECUTORS_FILE": path, "SEDGE_TARGETS_FILE": ""}
	first, e := updateConfigurationRevision(paths, "resource-a")
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte(`{"version":2}`), 0600); e != nil {
		t.Fatal(e)
	}
	second, e := updateConfigurationRevision(paths, "resource-a")
	if e != nil || first == second {
		t.Fatal("changed file reused old fingerprint", e)
	}
	third, e := updateConfigurationRevision(paths, "resource-b")
	if e != nil || third == second {
		t.Fatal("effective resource change not tracked", e)
	}
	if e = os.Remove(path); e != nil {
		t.Fatal(e)
	}
	if _, e = updateConfigurationRevision(paths, "resource-b"); e == nil {
		t.Fatal("missing configured file silently ignored")
	}
}

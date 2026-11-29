package version

import "testing"

func TestJSONReturnsBuildIdentity(t *testing.T) {
	info := JSON()
	if info["releaseVersion"] != Version || info["commit"] != Commit {
		t.Fatalf("unexpected version JSON: %#v", info)
	}
	info["releaseVersion"] = "mutated"
	if Version == "mutated" {
		t.Fatal("mutating returned map must not alter package variable")
	}
}

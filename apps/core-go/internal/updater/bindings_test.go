package updater

import "testing"

func TestCandidatePublishedRuntimeChecksLegacyBaseline(t *testing.T) {
	for _, tc := range []struct {
		name, baseline, published, runtime string
		history                            []any
		wantError                          bool
	}{
		{"legacy missing history", "", "older", "new", nil, true},
		{"legacy retained history", "", "older", "new", []any{"older"}, false},
		{"legacy current runtime", "", "new", "new", nil, false},
		{"known publication changed", "older", "new", "new", []any{"older"}, true},
		{"known publication missing", "older", "", "new", []any{"older"}, true},
		{"known publication retained", "older", "older", "new", []any{"older"}, false},
		{"runtime missing", "", "older", "", []any{"older"}, true},
		{"runtime mismatch", "", "other", "other", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := Generation{Baseline: Baseline{RuntimeDigest: "new", PublishedThemeRuntime: tc.baseline}}
			err := verifyPublishedRuntime(g, map[string]any{"publishedThemeRuntime": tc.published, "runtimeDigest": tc.runtime, "historicalBuildRuntimes": tc.history})
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected compatibility result: %v", err)
			}
		})
	}
}

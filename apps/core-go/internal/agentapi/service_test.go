package agentapi

import (
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func TestPlanViewHandlesEmptyNullAndCorruptJSON(t *testing.T) {
	cases := []struct {
		name       string
		planJSON   string
		resultJSON string
		state      string
	}{
		{name: "empty", planJSON: "", state: "pending"},
		{name: "json_null", planJSON: "null", state: "failed"},
		{name: "corrupt", planJSON: "{broken", state: "rejected"},
		{name: "valid_with_result", planJSON: `{"id":"p1","title":"Test"}`, resultJSON: `{"ok":true}`, state: "approved"},
		{name: "valid_corrupt_result", planJSON: `{"id":"p2"}`, resultJSON: `{bad`, state: "approved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := database.Row{
				"plan_json":   tc.planJSON,
				"result_json": tc.resultJSON,
				"state":       tc.state,
			}
			view := planView(row)
			if view == nil {
				t.Fatal("planView returned nil map")
			}
			if view["state"] != tc.state {
				t.Fatalf("expected state %q, got %v", tc.state, view["state"])
			}
			if tc.name == "valid_with_result" {
				if view["id"] != "p1" {
					t.Fatalf("expected id p1, got %v", view["id"])
				}
				res, ok := view["result"].(map[string]any)
				if !ok || res["ok"] != true {
					t.Fatalf("expected parsed result, got %#v", view["result"])
				}
			}
			if tc.name == "valid_corrupt_result" {
				if _, exists := view["result"]; exists {
					t.Fatalf("corrupt result_json should not populate result: %#v", view["result"])
				}
			}
		})
	}
}

func TestHelpersAndHashDeterminism(t *testing.T) {
	a := Hash(map[string]any{"b": 2, "a": 1})
	b := Hash(map[string]any{"a": 1, "b": 2})
	if a == "" || a != b {
		t.Fatalf("expected deterministic hash, got %q vs %q", a, b)
	}
	m := map[string]any{
		"s":    "hello",
		"flag": true,
		"list": []any{"x", "y", 123},
	}
	if got := String(m, "s"); got != "hello" {
		t.Fatalf("String = %q", got)
	}
	if got := String(m, "missing"); got != "" {
		t.Fatalf("missing String = %q", got)
	}
	if obj := Object(m); obj["s"] != "hello" {
		t.Fatalf("Object(map) = %#v", obj)
	}
	if obj := Object("not-a-map"); len(obj) != 0 {
		t.Fatalf("Object(non-map) = %#v", obj)
	}
}

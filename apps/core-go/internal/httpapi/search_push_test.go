package httpapi

import (
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/searchsubmit"
)

func TestParseSettingsInputKeepsEveryChannel(t *testing.T) {
	raw := map[string]any{
		"settings": map[string]any{
			"enabled":             true,
			"engines":             map[string]any{"baidu": true, "indexnow": true, "google": false},
			"indexNowKeyLocation": "https://blog.example.com/key.txt",
			"proxy":               "http://127.0.0.1:10881",
			"googleAcknowledged":  true,
		},
		"revision": float64(7),
	}
	input, err := parseSettingsInput(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !input.Settings.Enabled || !input.Settings.Engines[searchsubmit.EngineBaidu] {
		t.Fatalf("settings lost: %+v", input.Settings)
	}
	if input.Settings.Engines[searchsubmit.EngineGoogle] {
		t.Fatal("google must stay off when the client says false")
	}
	if input.Settings.IndexNowKeyLocation != "https://blog.example.com/key.txt" {
		t.Fatalf("key location lost: %q", input.Settings.IndexNowKeyLocation)
	}
	if !input.Settings.GoogleAcknowledged || input.Revision != 7 {
		t.Fatalf("acknowledgement or revision lost: %+v", input)
	}
}

func TestParseSettingsInputRejectsWrongShape(t *testing.T) {
	for _, raw := range []any{
		map[string]any{"settings": "not an object", "revision": 0},
		map[string]any{"settings": map[string]any{"engines": "baidu"}, "revision": 0},
	} {
		if _, err := parseSettingsInput(raw); err == nil {
			t.Fatalf("shape %v should be rejected", raw)
		}
	}
}

func TestParseSettingsInputDefaultsWhenBodyIsEmpty(t *testing.T) {
	input, err := parseSettingsInput(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if input.Settings.Enabled || input.Revision != 0 {
		t.Fatalf("empty body should mean all off at revision 0: %+v", input)
	}
}

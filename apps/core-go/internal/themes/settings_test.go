package themes

import (
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"os"
	"testing"
)

func TestSettingsAgainstNodeOracle(t *testing.T) {
	b, e := os.ReadFile("testdata/settings-oracle.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture struct {
		Cases []struct {
			Name        string
			Schema      json.RawMessage
			Input       json.RawMessage
			Migrate     bool
			Result      json.RawMessage
			ResetFields []string
			Error       string
		}
	}
	if e = json.Unmarshal(b, &fixture); e != nil {
		t.Fatal(e)
	}
	for _, row := range fixture.Cases {
		t.Run(row.Name, func(t *testing.T) {
			schema, e := decode(row.Schema)
			if e != nil {
				t.Fatal(e)
			}
			input, e := decode(row.Input)
			if e != nil {
				t.Fatal(e)
			}
			var result Object
			var reset []string
			if row.Migrate {
				result, reset, e = MigrateOptions(schema, input)
			} else {
				result, e = ValidateOptions(schema, input)
			}
			if row.Error != "" {
				typed, ok := e.(*apierr.Error)
				if !ok || typed.Code != row.Error {
					t.Fatalf("expected %s; got %v", row.Error, e)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			want, e := decode(row.Result)
			if e != nil {
				t.Fatal(e)
			}
			if !same(result, want) {
				t.Fatalf("Node result differs\nGo: %s\nNode: %s", raw(result), raw(want))
			}
			if row.Migrate {
				got, _ := json.Marshal(reset)
				want, _ := json.Marshal(row.ResetFields)
				if string(got) != string(want) {
					t.Fatalf("reset fields %s != %s", got, want)
				}
			}
		})
	}
}

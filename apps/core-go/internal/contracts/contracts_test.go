package contracts

import (
	"bytes"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"os"
	"reflect"
	"testing"
)

func TestNodeGolden(t *testing.T) {
	data, err := os.ReadFile("../../../../tests/fixtures/migration/go-contract-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name       string
		ID         string
		Input      json.RawMessage
		Success    bool
		OutputJSON string
		Issues     []Issue
	}
	if err = json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors {
		t.Run(v.Name+"/"+v.ID, func(t *testing.T) {
			raw, err := DecodeJSON(v.Input)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := Parse(v.Name, raw)
			var mapInput any
			d := json.NewDecoder(bytes.NewReader(v.Input))
			d.UseNumber()
			if e := d.Decode(&mapInput); e != nil {
				t.Fatal(e)
			}
			mapParsed, mapErr := Parse(v.Name, mapInput)
			if (mapErr == nil) != v.Success {
				t.Fatalf("map-input success mismatch wanted %v got %v input=%s", v.Success, mapErr, v.Input)
			}
			if mapErr == nil {
				encoded, e := cryptox.EncodeLegacyJSON(mapParsed)
				if e != nil {
					t.Fatal(e)
				}
				var actual, expected any
				json.Unmarshal(encoded, &actual)
				json.Unmarshal([]byte(v.OutputJSON), &expected)
				if !reflect.DeepEqual(actual, expected) {
					t.Fatalf("map-input value mismatch wanted %s got %s", v.OutputJSON, encoded)
				}
			}
			if (err == nil) != v.Success {
				t.Fatalf("success mismatch: wanted %v got %v input=%s", v.Success, err, v.Input)
			}
			if err == nil {
				output, e := cryptox.EncodeLegacyJSON(parsed)
				if e != nil {
					t.Fatal(e)
				}
				if string(output) != v.OutputJSON {
					t.Fatalf("JSON order/normalization mismatch\nwant %s\ngot  %s", v.OutputJSON, output)
				}
			} else {
				validation, ok := err.(*ValidationError)
				if !ok {
					t.Fatal(err)
				}
				actual, _ := json.Marshal(validation.Issues)
				expected, _ := json.Marshal(v.Issues)
				if string(actual) != string(expected) {
					t.Fatalf("issue mismatch\nwant %s\ngot  %s", expected, actual)
				}
			}
		})
	}
}

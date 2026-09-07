package cryptox

import (
	"encoding/json"
	"errors"
	"math"
	"os/exec"
	"strings"
	"testing"
)

func TestLegacyJSONGolden(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"property order", OrderedObject{{"z", 1}, {"10", "ten"}, {"2", "two"}, {"01", "one"}, {"0", 0}, {"4294967295", "ordinary"}, {"4294967294", "index"}, {"z", 2}}, `{"0":0,"2":"two","10":"ten","4294967294":"index","z":2,"01":"one","4294967295":"ordinary"}`},
		{"undefined and null", OrderedObject{{"omitted", Undefined}, {"nil", nil}, {"array", []any{Undefined, nil, math.NaN(), math.Inf(1), math.Copysign(0, -1)}}}, `{"nil":null,"array":[null,null,null,null,0]}`},
		{"string escaping", "<>&/\b\f\n\r\t\x00\"\\中文🔐\u2028\u2029", "\"<>&/\\b\\f\\n\\r\\t\\u0000\\\"\\\\中文🔐\u2028\u2029\""},
		{"lone surrogate", JSString{0xd800, 'x', 0xdc00, 0xd83d, 0xdd10}, `"\ud800x\udc00🔐"`},
		{"numeric thresholds", []any{1e-7, 1e-6, 1e20, 1e21, 1e23, 1.2345678901234567, json.Number("1000000000000000128")}, `[1e-7,0.000001,100000000000000000000,1e+21,1e+23,1.2345678901234567,1000000000000000100]`},
		{"number overflow", json.Number("1e400"), `null`},
		{"omission retains position", OrderedObject{{"a", 1}, {"b", 2}, {"a", Undefined}, {"a", 3}}, `{"a":3,"b":2}`},
		{"empty object", OrderedObject{}, `{}`},
		{"empty array", []any{}, `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EncodeLegacyJSON(tc.value)
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %s, want %s, err %v", got, tc.want, err)
			}
		})
	}
}

func TestLegacyJSONRejectsAmbiguousTypes(t *testing.T) {
	for _, value := range []any{map[string]any{"a": 1}, struct{ A int }{1}, []byte("abc"), json.RawMessage(`{}`), "\xff", json.Number("NaN")} {
		if _, err := EncodeLegacyJSON(value); !errors.Is(err, ErrLegacyJSONType) {
			t.Fatalf("ambiguous %T accepted: %v", value, err)
		}
	}
	if _, err := EncodeLegacyJSON(Undefined); !errors.Is(err, ErrUndefinedJSON) {
		t.Fatal("undefined became JSON")
	}
	object := OrderedObject{{"cycle", nil}}
	object[0].Value = object
	if _, err := EncodeLegacyJSON(object); !errors.Is(err, ErrLegacyJSONDepth) {
		t.Fatal("cycle not bounded")
	}
}

func TestLegacyJSONNumbersAgainstNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable; fixed vectors still run")
	}
	values := make([]any, 0, 4096)
	// Deterministic finite binary64 values, including subnormal/exponent cases.
	bits := uint64(0x123456789abcdef)
	for range 4096 {
		bits ^= bits << 13
		bits ^= bits >> 7
		bits ^= bits << 17
		n := math.Float64frombits(bits)
		if !math.IsNaN(n) && !math.IsInf(n, 0) {
			values = append(values, n)
		}
	}
	encoded, err := EncodeLegacyJSON(values)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "-e", `const fs=require('node:fs');process.stdout.write(JSON.stringify(JSON.parse(fs.readFileSync(0,'utf8'))));`)
	cmd.Env = []string{}
	cmd.Stdin = strings.NewReader(string(encoded))
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Node: %v", err)
	}
	if string(got) != string(encoded) {
		t.Fatal("binary64 encoding differs from JSON.stringify")
	}
}

func TestHTTPNestedObjectsRemainJSONObjects(t *testing.T) {
	value := map[string]any{"data": []OrderedObject{{{"id", "one"}, {"nested", OrderedObject{{"status", "ready"}}}}}}
	encoded, e := json.Marshal(value)
	if e != nil {
		t.Fatal(e)
	}
	if string(encoded) != `{"data":[{"id":"one","nested":{"status":"ready"}}]}` {
		t.Fatalf("wrong JSON shape %s", encoded)
	}
}

package themes

import (
	"encoding/json"
	"fmt"
	"math"
	"unicode/utf16"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

type Object = cryptox.OrderedObject

func structField(name string, v any) cryptox.Field { return cryptox.Field{Name: name, Value: v} }
func value(o Object, key string) any {
	for _, f := range o {
		if f.Name == key {
			return f.Value
		}
	}
	return nil
}
func exists(o Object, key string) bool {
	for _, f := range o {
		if f.Name == key {
			return true
		}
	}
	return false
}
func text(o Object, key string) string { s, _ := stringOf(value(o, key)); return s }
func object(v any) (Object, bool)      { o, ok := v.(Object); return o, ok }
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, e := n.Float64()
		return f, e == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}
func integer(v any) int64 {
	n, ok := number(v)
	if !ok || n != math.Trunc(n) {
		return -1
	}
	return int64(n)
}
func stringOf(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case cryptox.JSString:
		return string(utf16.Decode(x)), true
	}
	return "", false
}
func units(v any) int {
	switch x := v.(type) {
	case string:
		return len(utf16.Encode([]rune(x)))
	case cryptox.JSString:
		return len(x)
	}
	return -1
}
func kind(v any) string {
	if _, ok := stringOf(v); ok {
		return "string"
	}
	if _, ok := number(v); ok {
		return "number"
	}
	switch v.(type) {
	case bool:
		return "boolean"
	case Object:
		return "object"
	case []any:
		return "array"
	}
	return "null"
}
func raw(v any) json.RawMessage {
	b, e := cryptox.EncodeLegacyJSON(v)
	if e != nil {
		return nil
	}
	return b
}
func decode(b []byte) (Object, error) {
	v, e := contracts.DecodeJSON(b)
	if e != nil {
		return nil, e
	}
	o, ok := object(v)
	if !ok {
		return nil, fmt.Errorf("expected JSON object")
	}
	return o, nil
}
func set(o Object, key string, v any) Object {
	out := append(Object{}, o...)
	for i, f := range out {
		if f.Name == key {
			out[i].Value = v
			return out
		}
	}
	return append(out, cryptox.Field{Name: key, Value: v})
}
func omit(o Object, key string) Object {
	out := Object{}
	for _, f := range o {
		if f.Name != key {
			out = append(out, f)
		}
	}
	return out
}
func errorCode(code, message string) error { return apierr.New(400, code, message) }
func same(a, b any) bool {
	aa, e := cryptox.EncodeLegacyJSON(a)
	bb, e2 := cryptox.EncodeLegacyJSON(b)
	return e == nil && e2 == nil && string(aa) == string(bb)
}

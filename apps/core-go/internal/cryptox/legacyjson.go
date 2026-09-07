package cryptox

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Field is one object property in original JS insertion order. For legacy
// hashes callers must construct the Zod-normalized object in its schema order.
type Field struct {
	Name  string
	Value any
}

type OrderedObject []Field

// MarshalJSON keeps objects as objects at HTTP/SDK boundaries. Historical
// hashes still use EncodeLegacyJSON explicitly for JS property ordering.
func (o OrderedObject) MarshalJSON() ([]byte, error) {
	value := map[string]any{}
	for _, f := range o {
		if _, absent := f.Value.(undefinedValue); !absent {
			value[f.Name] = f.Value
		}
	}
	return json.Marshal(value)
}

// JSString represents a JavaScript UTF-16 string, including lone surrogates.
// Normal Go strings are accepted too, but must contain valid UTF-8.
type JSString []uint16

func (s JSString) MarshalJSON() ([]byte, error) { return EncodeLegacyJSON(s) }

type undefinedValue struct{}

// Undefined properties are omitted from objects and become null in arrays.
// A top-level Undefined returns ErrUndefinedJSON, since JSON.stringify produces
// no JSON text in that case.
var Undefined = undefinedValue{}

var (
	ErrUndefinedJSON   = errors.New("undefined has no top-level JSON encoding")
	ErrLegacyJSONType  = errors.New("unsupported legacy JSON type: use ordered objects and explicit JSON values")
	ErrLegacyJSONDepth = errors.New("legacy JSON nesting exceeds limit")
)

// EncodeLegacyJSON encodes the JSON data subset of JS JSON.stringify. Ordinary
// maps/structs, custom marshalers, toJSON, BigInt and arbitrary Go types are
// rejected rather than guessing JS semantics. Numeric Go values become JS
// Number (float64); use strings for identifiers that must remain exact.
// It preserves object insertion order while sorting array-index properties.
func EncodeLegacyJSON(value any) ([]byte, error) {
	if _, ok := value.(undefinedValue); ok {
		return nil, ErrUndefinedJSON
	}
	var out strings.Builder
	if err := appendLegacyJSON(&out, value, 0); err != nil {
		return nil, err
	}
	return []byte(out.String()), nil
}

func LegacyJSONHash(value any) (string, error) {
	encoded, err := EncodeLegacyJSON(value)
	if err != nil {
		return "", err
	}
	return SHA256(string(encoded)), nil
}

func appendLegacyJSON(out *strings.Builder, value any, depth int) error {
	if depth > 256 {
		return ErrLegacyJSONDepth
	}
	switch v := value.(type) {
	case nil, undefinedValue:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case string:
		if !utf8.ValidString(v) {
			return ErrLegacyJSONType
		}
		appendJSString(out, utf16.Encode([]rune(v)))
	case JSString:
		appendJSString(out, v)
	case OrderedObject:
		return appendLegacyObject(out, v, depth)
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := appendLegacyJSON(out, item, depth+1); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case json.Number:
		// Decoder-like number input follows JSON.parse's binary64 conversion,
		// including overflow to Infinity which stringify then renders as null.
		n, err := strconv.ParseFloat(string(v), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return ErrLegacyJSONType
		}
		if !json.Valid([]byte(v)) {
			return ErrLegacyJSONType
		}
		appendJSNumber(out, n)
	default:
		rv := reflect.ValueOf(value)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			appendJSNumber(out, float64(rv.Int()))
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			appendJSNumber(out, float64(rv.Uint()))
		case reflect.Float32, reflect.Float64:
			appendJSNumber(out, rv.Float())
		default:
			return ErrLegacyJSONType
		}
	}
	return nil
}

func arrayIndex(key string) (uint64, bool) {
	if key == "" || (len(key) > 1 && key[0] == '0') {
		return 0, false
	}
	for _, c := range key {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(key, 10, 32)
	return n, err == nil && n < math.MaxUint32
}

func appendLegacyObject(out *strings.Builder, object OrderedObject, depth int) error {
	// Assignment to an existing JS property changes its value, not its position.
	fields := make(OrderedObject, 0, len(object))
	positions := make(map[string]int, len(object))
	for _, field := range object {
		if !utf8.ValidString(field.Name) {
			return ErrLegacyJSONType
		}
		if pos, exists := positions[field.Name]; exists {
			fields[pos].Value = field.Value
		} else {
			positions[field.Name] = len(fields)
			fields = append(fields, field)
		}
	}
	sort.SliceStable(fields, func(i, j int) bool {
		x, xi := arrayIndex(fields[i].Name)
		y, yi := arrayIndex(fields[j].Name)
		if xi != yi {
			return xi
		}
		return xi && x < y
	})
	out.WriteByte('{')
	first := true
	for _, field := range fields {
		if _, omitted := field.Value.(undefinedValue); omitted {
			continue
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		appendJSString(out, utf16.Encode([]rune(field.Name)))
		out.WriteByte(':')
		if err := appendLegacyJSON(out, field.Value, depth+1); err != nil {
			return err
		}
	}
	out.WriteByte('}')
	return nil
}

func appendJSNumber(out *strings.Builder, n float64) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		out.WriteString("null")
		return
	}
	if n == 0 {
		out.WriteByte('0')
		return
	}
	// encoding/json implements ES6's exponent thresholds and exponent formatting
	// for finite binary64 values. Its HTML escaping is irrelevant to numbers.
	b, _ := json.Marshal(n)
	out.Write(b)
}

func appendJSString(out *strings.Builder, units []uint16) {
	const digits = "0123456789abcdef"
	escape := func(u uint16) {
		out.WriteString("\\u")
		out.WriteByte(digits[(u>>12)&15])
		out.WriteByte(digits[(u>>8)&15])
		out.WriteByte(digits[(u>>4)&15])
		out.WriteByte(digits[u&15])
	}
	out.WriteByte('"')
	for i := 0; i < len(units); i++ {
		u := units[i]
		switch u {
		case '"', '\\':
			out.WriteByte('\\')
			out.WriteByte(byte(u))
		case '\b':
			out.WriteString("\\b")
		case '\f':
			out.WriteString("\\f")
		case '\n':
			out.WriteString("\\n")
		case '\r':
			out.WriteString("\\r")
		case '\t':
			out.WriteString("\\t")
		default:
			if u < 0x20 {
				escape(u)
			} else if u >= 0xd800 && u <= 0xdbff && i+1 < len(units) && units[i+1] >= 0xdc00 && units[i+1] <= 0xdfff {
				out.WriteRune(utf16.DecodeRune(rune(u), rune(units[i+1])))
				i++
			} else if u >= 0xd800 && u <= 0xdfff {
				escape(u)
			} else {
				out.WriteRune(rune(u))
			}
		}
	}
	out.WriteByte('"')
}

// Package contracts executes the generated Zod contract graph in Go. Runtime
// refinements are explicit Go bindings; unknown nodes/checks fail closed.
package contracts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

//go:embed schema.generated.json
var schemaBytes []byte

type field struct {
	Name string `json:"name"`
	Node string `json:"node"`
}
type check struct {
	Kind      string  `json:"kind"`
	Minimum   float64 `json:"minimum"`
	Maximum   float64 `json:"maximum"`
	Value     float64 `json:"value"`
	Inclusive bool    `json:"inclusive"`
	Format    string  `json:"format"`
	Pattern   string  `json:"pattern"`
	Flags     string  `json:"flags"`
	Message   string  `json:"message"`
	Binding   string  `json:"binding"`
}
type node struct {
	Type          string          `json:"type"`
	Location      string          `json:"location"`
	Fields        []field         `json:"fields"`
	Strict        bool            `json:"strict"`
	Coerce        bool            `json:"coerce"`
	Inner         string          `json:"inner"`
	Default       json.RawMessage `json:"default"`
	Element       string          `json:"element"`
	Options       []string        `json:"options"`
	Discriminator string          `json:"discriminator"`
	Values        []any           `json:"values"`
	Input         string          `json:"input"`
	Output        string          `json:"output"`
	Key           string          `json:"key"`
	Value         string          `json:"value"`
	Binding       string          `json:"binding"`
	Checks        []check         `json:"checks"`
}
type graph struct {
	Names map[string]string `json:"names"`
	Nodes map[string]node   `json:"nodes"`
}

var schemas = func() graph {
	var g graph
	if err := json.Unmarshal(schemaBytes, &g); err != nil {
		panic(err)
	}
	return g
}()

type Issue struct {
	Path    []any  `json:"path"`
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
	fatal   bool
}
type ValidationError struct {
	Issues []Issue `json:"issues"`
}

func (e *ValidationError) Error() string { return "contract validation failed" }

type missingValue struct{}

var missing = missingValue{}

func Names() []string {
	out := make([]string, 0, len(schemas.Names))
	for name := range schemas.Names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
func Parse(name string, raw any) (any, error) {
	id, ok := schemas.Names[name]
	if !ok {
		return nil, fmt.Errorf("unknown contract %q", name)
	}
	value, issues := parse(id, raw, nil, 0)
	if len(issues) > 0 {
		return nil, &ValidationError{issues}
	}
	return value, nil
}
func ParseObject(name string, raw any) (cryptox.OrderedObject, error) {
	v, err := Parse(name, raw)
	if err != nil {
		return nil, err
	}
	o, ok := v.(cryptox.OrderedObject)
	if !ok {
		return nil, errors.New("contract output is not an object")
	}
	return o, nil
}
func Get(object any, name string) any {
	v, ok := lookup(object, name)
	if !ok {
		return nil
	}
	return v
}
func Map(value any) map[string]any {
	out := map[string]any{}
	for _, f := range objectFields(value) {
		out[f.Name] = f.Value
	}
	return out
}

// Plain is for response construction only; use EncodeLegacyJSON on the ordered
// value for hashes or historical JSON. Standard JSON marshaling loses JSString
// surrogate fidelity, so encoded RawMessage remains preferable for content.
func Plain(value any) any {
	if isObject(value) {
		out := map[string]any{}
		for _, f := range objectFields(value) {
			out[f.Name] = Plain(f.Value)
		}
		return out
	}
	if a, ok := value.([]any); ok {
		out := []any{}
		for _, v := range a {
			out = append(out, Plain(v))
		}
		return out
	}
	if s, ok := value.(cryptox.JSString); ok {
		encoded, _ := cryptox.EncodeLegacyJSON(s)
		return json.RawMessage(encoded)
	}
	return value
}

// DecodeJSON preserves insertion order for record schemas and rejects trailing
// data. Numbers retain their JSON spelling until Zod-like number validation.
func DecodeJSON(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, e := decode(d, data)
	if e != nil {
		return nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		if e == nil {
			e = errors.New("trailing JSON")
		}
		return nil, e
	}
	return v, nil
}
func decode(d *json.Decoder, data []byte) (any, error) {
	start := d.InputOffset()
	t, e := d.Token()
	if e != nil {
		return nil, e
	}
	switch t {
	case json.Delim('{'):
		o := cryptox.OrderedObject{}
		for d.More() {
			k, e := d.Token()
			if e != nil {
				return nil, e
			}
			v, e := decode(d, data)
			if e != nil {
				return nil, e
			}
			name, ok := k.(string)
			if !ok {
				return nil, errors.New("invalid object key")
			}
			replaced := false
			for i := range o {
				if o[i].Name == name {
					o[i].Value = v
					replaced = true
					break
				}
			}
			if !replaced {
				o = append(o, cryptox.Field{Name: name, Value: v})
			}
		}
		_, e = d.Token()
		return o, e
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, e := decode(d, data)
			if e != nil {
				return nil, e
			}
			a = append(a, v)
		}
		_, e = d.Token()
		return a, e
	}
	if s, ok := t.(string); ok {
		return jsonString(data[start:d.InputOffset()], s), nil
	}
	return t, nil
}
func objectFields(v any) cryptox.OrderedObject {
	switch o := v.(type) {
	case cryptox.OrderedObject:
		return o
	case map[string]any:
		keys := make([]string, 0, len(o))
		for k := range o {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := cryptox.OrderedObject{}
		for _, k := range keys {
			out = append(out, cryptox.Field{Name: k, Value: o[k]})
		}
		return out
	}
	return nil
}
func lookup(v any, k string) (any, bool) {
	switch o := v.(type) {
	case cryptox.OrderedObject:
		for _, f := range o {
			if f.Name == k {
				return f.Value, true
			}
		}
	case map[string]any:
		x, ok := o[k]
		if ok {
			return x, true
		}
	}
	return missing, false
}
func isObject(v any) bool {
	switch v.(type) {
	case cryptox.OrderedObject, map[string]any:
		return true
	}
	return false
}
func at(path []any, p any) []any { return append(append([]any{}, path...), p) }
func issue(path []any, code, message string, fatal bool) Issue {
	return Issue{Path: append([]any{}, path...), Code: code, Message: message, fatal: fatal}
}
func typename(v any) string {
	switch v.(type) {
	case missingValue:
		return "undefined"
	case nil:
		return "null"
	case string, cryptox.JSString:
		return "string"
	case bool:
		return "boolean"
	case []any:
		return "array"
	}
	if isObject(v) {
		return "object"
	}
	if _, ok := number(v); ok {
		return "number"
	}
	return "unknown"
}
func invalid(path []any, want string, got any) []Issue {
	return []Issue{issue(path, "invalid_type", fmt.Sprintf("Invalid input: expected %s, received %s", want, typename(got)), true)}
}
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, e := strconv.ParseFloat(string(n), 64)
		return f, e == nil || errors.Is(e, strconv.ErrRange)
	}
	return 0, false
}
func parse(id string, raw any, path []any, depth int) (any, []Issue) {
	if depth > 256 {
		return nil, []Issue{issue(path, "custom", "输入嵌套过深", true)}
	}
	n, ok := schemas.Nodes[id]
	if !ok {
		return nil, []Issue{issue(path, "custom", "Unknown generated contract node", true)}
	}
	value := raw
	issues := []Issue{}
	_, absent := raw.(missingValue)
	switch n.Type {
	case "unknown":
		return orderedUnknown(raw), nil
	case "optional":
		if absent {
			return missing, nil
		}
		value, issues = parse(n.Inner, raw, path, depth+1)
	case "default":
		if absent {
			v, e := DecodeJSON(n.Default)
			if e != nil {
				return nil, []Issue{issue(path, "custom", "Invalid generated default", true)}
			}
			return v, nil
		}
		value, issues = parse(n.Inner, raw, path, depth+1)
	case "nullable":
		if raw == nil {
			return nil, nil
		}
		value, issues = parse(n.Inner, raw, path, depth+1)
	case "lazy":
		value, issues = parse(n.Inner, raw, path, depth+1)
	case "pipe":
		value, issues = parse(n.Input, raw, path, depth+1)
		if len(issues) > 0 {
			return value, issues
		}
		value, issues = parse(n.Output, value, path, depth+1)
	case "transform":
		value, issues = transform(n.Binding, raw, path)
	case "object":
		if !isObject(raw) {
			return nil, invalid(path, "object", raw)
		}
		out := cryptox.OrderedObject{}
		known := map[string]bool{}
		for _, f := range n.Fields {
			known[f.Name] = true
			v, _ := lookup(raw, f.Name)
			parsed, errs := parse(f.Node, v, at(path, f.Name), depth+1)
			if _, absent := v.(missingValue); absent && len(errs) == 0 && schemas.Nodes[f.Node].Type == "unknown" {
				// Zod 4 unknown accepts undefined as a standalone value but does
				// not opt a containing object property into optional input.
				errs = invalid(at(path, f.Name), "nonoptional", v)
			}
			issues = append(issues, errs...)
			if _, absent := parsed.(missingValue); !absent {
				out = append(out, cryptox.Field{Name: f.Name, Value: parsed})
			}
		}
		if n.Strict {
			unknown := []string{}
			for _, f := range objectFields(raw) {
				if !known[f.Name] {
					unknown = append(unknown, strconv.Quote(f.Name))
				}
			}
			if len(unknown) > 0 {
				word := "key"
				if len(unknown) > 1 {
					word = "keys"
				}
				issues = append(issues, issue(path, "unrecognized_keys", "Unrecognized "+word+": "+strings.Join(unknown, ", "), false))
			}
		}
		value = out
	case "record":
		if !isObject(raw) {
			return nil, invalid(path, "record", raw)
		}
		out := cryptox.OrderedObject{}
		for _, f := range objectFields(raw) {
			_, errs := parse(n.Key, f.Name, at(path, f.Name), depth+1)
			if len(errs) > 0 {
				issues = append(issues, issue(at(path, f.Name), "invalid_key", "Invalid key in record", true))
				continue
			}
			v, errs := parse(n.Value, f.Value, at(path, f.Name), depth+1)
			issues = append(issues, errs...)
			out = append(out, cryptox.Field{Name: f.Name, Value: v})
		}
		value = out
	case "array":
		a, ok := raw.([]any)
		if !ok {
			return nil, invalid(path, "array", raw)
		}
		out := []any{}
		for i, v := range a {
			v, errs := parse(n.Element, v, at(path, i), depth+1)
			out = append(out, v)
			issues = append(issues, errs...)
		}
		value = out
	case "union":
		opts := n.Options
		if n.Discriminator != "" {
			if !isObject(raw) {
				return nil, invalid(path, "object", raw)
			}
			tag, exists := lookup(raw, n.Discriminator)
			opts = nil
			if exists {
				for _, candidate := range n.Options {
					cn := schemas.Nodes[candidate]
					for _, f := range cn.Fields {
						if f.Name == n.Discriminator {
							_, errs := parse(f.Node, tag, path, depth+1)
							if len(errs) == 0 {
								opts = append(opts, candidate)
							}
						}
					}
				}
			}
			if len(opts) == 0 {
				labels := []string{}
				for _, candidate := range n.Options {
					for _, f := range schemas.Nodes[candidate].Fields {
						if f.Name == n.Discriminator {
							for _, v := range schemas.Nodes[f.Node].Values {
								labels = append(labels, "'"+fmt.Sprint(v)+"'")
							}
						}
					}
				}
				return nil, []Issue{issue(at(path, n.Discriminator), "invalid_union", "Invalid discriminator value. Expected "+strings.Join(labels, " | "), true)}
			}
		}
		var continuable []Issue
		var candidateValue any
		for _, option := range opts {
			v, errs := parse(option, raw, path, depth+1)
			if len(errs) == 0 {
				return v, nil
			}
			abort := false
			for _, e := range errs {
				abort = abort || e.fatal
			}
			if !abort && continuable == nil {
				continuable = errs
				candidateValue = v
			}
			if n.Discriminator != "" {
				return v, errs
			}
		}
		if continuable != nil {
			return candidateValue, continuable
		}
		return nil, []Issue{issue(path, "invalid_union", "Invalid input", true)}
	case "literal", "enum":
		matched := false
		for _, v := range n.Values {
			if reflect.DeepEqual(raw, v) {
				matched = true
			}
			a, aok := number(raw)
			b, bok := number(v)
			if aok && bok && a == b {
				matched = true
			}
		}
		if !matched {
			labels := []string{}
			for _, v := range n.Values {
				b, _ := json.Marshal(v)
				labels = append(labels, string(b))
			}
			message := "Invalid input: expected " + strings.Join(labels, "|")
			if len(labels) > 1 {
				message = "Invalid option: expected one of " + strings.Join(labels, "|")
			}
			return nil, []Issue{issue(path, "invalid_value", message, true)}
		}
	case "string":
		if _, ok := stringValue(raw); !ok {
			return nil, invalid(path, "string", raw)
		}
	case "boolean":
		if _, ok := raw.(bool); !ok {
			return nil, invalid(path, "boolean", raw)
		}
	case "number":
		if n.Coerce {
			value = coerceNumber(raw)
		}
		v, ok := number(value)
		if !ok {
			return nil, invalid(path, "number", value)
		}
		if math.IsNaN(v) {
			return nil, []Issue{issue(path, "invalid_type", "Invalid input: expected number, received NaN", true)}
		}
		if math.IsInf(v, 0) {
			value := "Infinity"
			if v < 0 {
				value = "-Infinity"
			}
			return nil, []Issue{issue(path, "invalid_type", "Invalid input: expected number, received "+value, true)}
		}
		value = v
	case "never":
		return nil, invalid(path, "never", raw)
	default:
		return nil, []Issue{issue(path, "custom", "Unsupported generated type "+n.Type, true)}
	}
	for _, c := range n.Checks {
		fatal := false
		for _, i := range issues {
			fatal = fatal || i.fatal
		}
		if fatal && c.Kind != "min_length" && c.Kind != "max_length" {
			continue
		}
		var more []Issue
		value, more = applyCheck(c, value, path)
		issues = append(issues, more...)
	}
	return value, issues
}
func orderedUnknown(v any) any {
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := cryptox.OrderedObject{}
		for _, k := range keys {
			out = append(out, cryptox.Field{Name: k, Value: orderedUnknown(v[k])})
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = orderedUnknown(x)
		}
		return out
	default:
		return v
	}
}
func coerceNumber(v any) float64 {
	if v == nil {
		return 0
	}
	switch x := v.(type) {
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		s := jsTrim(x)
		if s == "" {
			return 0
		}
		if len(s) > 2 && (strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") || strings.HasPrefix(s, "0b") || strings.HasPrefix(s, "0B") || strings.HasPrefix(s, "0o") || strings.HasPrefix(s, "0O")) {
			n, e := strconv.ParseUint(s[2:], map[byte]int{'x': 16, 'X': 16, 'b': 2, 'B': 2, 'o': 8, 'O': 8}[s[1]], 64)
			if e == nil {
				return float64(n)
			}
			return math.NaN()
		}
		f, e := strconv.ParseFloat(s, 64)
		if e != nil {
			return math.NaN()
		}
		return f
	case []any:
		return coerceNumber(arrayString(x, 0))
	}
	if n, ok := number(v); ok {
		return n
	}
	return math.NaN()
}
func arrayString(a []any, depth int) string {
	if depth > 256 {
		return "[invalid]"
	}
	parts := []string{}
	for _, v := range a {
		switch x := v.(type) {
		case nil:
			parts = append(parts, "")
		case []any:
			parts = append(parts, arrayString(x, depth+1))
		case string:
			parts = append(parts, x)
		case bool:
			parts = append(parts, strconv.FormatBool(x))
		default:
			if n, ok := number(x); ok {
				parts = append(parts, strconv.FormatFloat(n, 'g', -1, 64))
			} else {
				parts = append(parts, "[object Object]")
			}
		}
	}
	return strings.Join(parts, ",")
}
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == 0xfeff || r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == ' ' || r == 0xa0 || r == 0x1680 || r >= 0x2000 && r <= 0x200a || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000
	})
}
func length(v any) (int, bool) {
	if n, ok := stringLength(v); ok {
		return n, true
	}
	switch x := v.(type) {
	case []any:
		return len(x), true
	}
	return 0, false
}
func applyCheck(c check, v any, path []any) (any, []Issue) {
	msg := c.Message
	code := "custom"
	failed := false
	fatal := false
	switch c.Kind {
	case "overwrite":
		return transform(c.Binding, v, path)
	case "custom":
		return v, refine(c.Binding, v, path, msg)
	case "min_length", "max_length":
		n, ok := length(v)
		if !ok {
			return v, nil
		}
		min := c.Kind == "min_length"
		bound := c.Maximum
		relation := "<="
		prefix := "Too big: expected "
		code = "too_big"
		if min {
			bound = c.Minimum
			relation = ">="
			prefix = "Too small: expected "
			code = "too_small"
		}
		failed = min && float64(n) < bound || !min && float64(n) > bound
		if msg == "" {
			unit := "characters"
			kind := "string"
			if _, ok := v.([]any); ok {
				unit = "items"
				kind = "array"
			}
			msg = fmt.Sprintf("%s%s to have %s%g %s", prefix, kind, relation, bound, unit)
		}
	case "greater_than", "less_than":
		n, ok := number(v)
		if !ok {
			return v, nil
		}
		greater := c.Kind == "greater_than"
		relation := "<"
		code = "too_big"
		prefix := "Too big: expected number to be "
		failed = n >= c.Value
		if greater {
			relation = ">"
			code = "too_small"
			prefix = "Too small: expected number to be "
			failed = n <= c.Value
		}
		if c.Inclusive {
			relation += "="
			if greater {
				failed = n < c.Value
			} else {
				failed = n > c.Value
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("%s%s%g", prefix, relation, c.Value)
		}
	case "number_format":
		n, ok := number(v)
		if !ok {
			return v, nil
		}
		if c.Format != "safeint" {
			return v, []Issue{issue(path, "custom", "Unsupported number format", true)}
		}
		if n != math.Trunc(n) {
			return v, []Issue{issue(path, "invalid_type", "Invalid input: expected int, received number", true)}
		}
		if math.Abs(n) > 9007199254740991 {
			failed = true
			code = "too_big"
			msg = "Too big: expected int to be <=9007199254740991"
			if n < 0 {
				code = "too_small"
				msg = "Too small: expected int to be >=-9007199254740991"
			}
		}
	case "string_format":
		s, ok := stringValue(v)
		if !ok {
			return v, nil
		}
		match, err := matchPattern(c, s)
		if err != nil {
			return v, []Issue{issue(path, "custom", err.Error(), true)}
		}
		failed = !match
		code = "invalid_format"
		if msg == "" {
			switch c.Format {
			case "uuid":
				msg = "Invalid UUID"
			case "datetime":
				msg = "Invalid ISO datetime"
			case "email":
				msg = "Invalid email address"
			default:
				msg = "Invalid string: must match pattern /" + c.Pattern + "/" + c.Flags
			}
		}
	default:
		return v, []Issue{issue(path, "custom", "Unsupported generated check "+c.Kind, true)}
	}
	if failed {
		return v, []Issue{issue(path, code, msg, fatal)}
	}
	return v, nil
}

var regexCache sync.Map

func matchPattern(c check, s string) (bool, error) {
	pattern := c.Pattern
	if c.Format == "email" {
		if strings.HasPrefix(s, ".") || strings.Contains(s, "..") {
			return false, nil
		}
		pattern = `^([A-Za-z0-9_'+\-\.]*)[A-Za-z0-9_+-]@([A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`
	}
	if pattern == `^\/(?!\/)[^?#]*$` {
		return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.ContainsAny(s, "?#"), nil
	}
	pattern = strings.ReplaceAll(pattern, `\/`, `/`)
	if strings.Contains(c.Flags, "i") {
		pattern = "(?i)" + pattern
	}
	if cached, ok := regexCache.Load(pattern); ok {
		return cached.(*regexp.Regexp).MatchString(s), nil
	}
	r, err := regexp.Compile(pattern)
	if err != nil {
		return false, fmt.Errorf("unbound JavaScript regex %q", c.Pattern)
	}
	regexCache.Store(pattern, r)
	return r.MatchString(s), nil
}

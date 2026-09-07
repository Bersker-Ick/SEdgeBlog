package themes

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var fieldName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,59}$`)
var safePattern = regexp.MustCompile(`^\^[A-Za-z0-9_# .-]*(?:\[[A-Za-z0-9_# -]+\](?:\{\d{1,4}(?:,\d{1,4})?\})?)?[A-Za-z0-9_ .-]*\$$`)
var boundedRepeat = regexp.MustCompile(`\{(\d+)(?:,(\d+))?\}`)
var color = regexp.MustCompile(`^#[a-fA-F0-9]{6}$`)

func forbidden(key string) bool {
	return key == "__proto__" || key == "prototype" || key == "constructor"
}
func fallbackNumber(o Object, key string, def float64) float64 {
	if !exists(o, key) {
		return def
	}
	n, _ := number(value(o, key))
	return n
}
func schemaError(message string) error { return errorCode("THEME_SCHEMA_INVALID", message) }
func optionsError(key string, field Object) error {
	title := text(field, "title")
	if title == "" {
		title = key
	}
	return errorCode("THEME_OPTIONS_INVALID", fmt.Sprintf("配置项“%s”不符合允许的格式或范围", title))
}

// Compile the restricted one-character-class pattern with RE2. Splitting large
// repetitions preserves its accepted language while respecting RE2's 1000 cap.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > 120 || !safePattern.MatchString(pattern) {
		return nil, schemaError("pattern 仅支持首尾锚定、单一字符类及有界重复")
	}
	if m := boundedRepeat.FindStringSubmatchIndex(pattern); m != nil {
		min, _ := strconv.Atoi(pattern[m[2]:m[3]])
		max := min
		if m[4] >= 0 {
			max, _ = strconv.Atoi(pattern[m[4]:m[5]])
		}
		if min > 2000 || max > 2000 || max < min {
			return nil, schemaError("pattern 重复范围无效")
		}
		if max > 1000 {
			close := strings.LastIndex(pattern[:m[0]], "]")
			open := strings.LastIndex(pattern[:close], "[")
			class := pattern[open : close+1]
			low1 := min
			if low1 > 1000 {
				low1 = 1000
			}
			low2 := min - low1
			replacement := fmt.Sprintf("%s{%d,1000}%s{%d,%d}", class, low1, class, low2, max-1000)
			pattern = pattern[:open] + replacement + pattern[m[1]:]
		}
	}
	r, e := regexp.Compile(pattern)
	if e != nil {
		return nil, schemaError("配置 pattern 无效")
	}
	return r, nil
}

func valueFor(key string, field Object, input any, depth int) (any, error) {
	bad := func() (any, error) { return nil, optionsError(key, field) }
	if depth > 5 {
		return bad()
	}
	t := text(field, "type")
	if t == "array" {
		values, ok := input.([]any)
		item, iok := object(value(field, "items"))
		if !ok || !iok || float64(len(values)) < fallbackNumber(field, "minItems", 0) || float64(len(values)) > fallbackNumber(field, "maxItems", 100) {
			return bad()
		}
		out := make([]any, len(values))
		for i, v := range values {
			next, e := valueFor(fmt.Sprintf("%s[%d]", key, i), item, v, depth+1)
			if e != nil {
				return nil, e
			}
			out[i] = next
		}
		return out, nil
	}
	if t == "object" {
		values, ok := object(input)
		properties, pok := object(value(field, "properties"))
		if !ok || !pok {
			return bad()
		}
		for _, f := range values {
			if forbidden(f.Name) || !exists(properties, f.Name) {
				return bad()
			}
		}
		out := Object{}
		for _, f := range properties {
			child, _ := object(f.Value)
			v := value(child, "default")
			if exists(values, f.Name) {
				v = value(values, f.Name)
			}
			next, e := valueFor(key+"."+f.Name, child, v, depth+1)
			if e != nil {
				return nil, e
			}
			out = append(out, structField(f.Name, next))
		}
		return out, nil
	}
	if kind(input) != t {
		return bad()
	}
	if t == "number" {
		n, _ := number(input)
		if n < fallbackNumber(field, "minimum", -1e9) || n > fallbackNumber(field, "maximum", 1e9) {
			return bad()
		}
	}
	if t == "string" {
		v, _ := stringOf(input)
		length := float64(units(input))
		if length < fallbackNumber(field, "minLength", 0) || length > fallbackNumber(field, "maxLength", 2000) {
			return bad()
		}
		if p := text(field, "pattern"); p != "" {
			r, e := compilePattern(p)
			if e != nil || !r.MatchString(v) {
				return bad()
			}
		}
		if text(field, "x-ui") == "color" && !color.MatchString(v) {
			return bad()
		}
		if text(field, "x-ui") == "media" && v != "" {
			if !(strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//") && !strings.ContainsAny(v, "\\\r\n")) {
				u, e := url.Parse(v)
				if e != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
					return bad()
				}
			}
		}
	}
	if enum, ok := value(field, "enum").([]any); ok {
		found := false
		for _, candidate := range enum {
			if same(candidate, input) {
				found = true
				break
			}
		}
		if !found {
			return bad()
		}
	}
	return input, nil
}

// InspectSettingsSchema mirrors the existing bounded theme settings contract.
// It never evaluates theme-supplied code and preserves declared field order.
func InspectSettingsSchema(schema Object) error {
	budget := 0
	return inspectObject(schema, 0, &budget)
}
func inspectObject(schema Object, depth int, budget *int) error {
	if depth > 5 {
		return schemaError("配置嵌套不能超过五层")
	}
	properties, ok := object(value(schema, "properties"))
	extra, isBool := value(schema, "additionalProperties").(bool)
	if text(schema, "type") != "object" || !isBool || extra || !ok || len(properties) > 200 {
		return schemaError("配置 schema 必须是禁止额外字段的受限对象")
	}
	for _, f := range schema {
		if !in(f.Name, "type", "additionalProperties", "properties", "required") {
			return schemaError("配置 schema 必须是禁止额外字段的受限对象")
		}
	}
	for _, entry := range properties {
		field, ok := object(entry.Value)
		if !fieldName.MatchString(entry.Name) || forbidden(entry.Name) || !ok {
			return schemaError("配置字段名称或定义无效")
		}
		*budget++
		if *budget > 200 {
			return schemaError("配置字段总数不能超过200")
		}
		for _, f := range field {
			if !in(f.Name, "type", "title", "description", "default", "enum", "x-enumLabels", "minimum", "maximum", "minLength", "maxLength", "pattern", "x-ui", "x-group", "items", "properties", "additionalProperties", "required", "minItems", "maxItems", "x-visibleWhen") {
				return schemaError("配置字段类型、标题或默认值无效")
			}
		}
		typ := text(field, "type")
		title := text(field, "title")
		if !in(typ, "string", "number", "boolean", "object", "array") || strings.TrimSpace(title) == "" || units(value(field, "title")) > 100 || !exists(field, "default") {
			return schemaError("配置字段类型、标题或默认值无效")
		}
		for _, key := range []string{"description", "x-group"} {
			if exists(field, key) {
				if _, ok := stringOf(value(field, key)); !ok || units(value(field, key)) > 300 {
					return schemaError("配置说明过长或格式无效")
				}
			}
		}
		ui := text(field, "x-ui")
		if exists(field, "x-ui") && !in(ui, "color", "text", "select", "range", "media", "textarea", "content") {
			return schemaError("不支持此配置控件")
		}
		if (in(ui, "color", "text", "media", "textarea", "content") && typ != "string") || (ui == "range" && typ != "number") {
			return schemaError("配置控件与字段类型不匹配")
		}
		for _, key := range []string{"minimum", "maximum", "minLength", "maxLength"} {
			if exists(field, key) {
				n, ok := number(value(field, key))
				if !ok || math.Abs(n) > 1e9 || (strings.HasSuffix(key, "Length") && (n != math.Trunc(n) || n < 0 || n > 2000)) {
					return schemaError("配置范围无效")
				}
			}
		}
		if (exists(field, "minimum") || exists(field, "maximum")) && typ != "number" {
			return schemaError("数值范围只能用于数值字段")
		}
		if (exists(field, "minLength") || exists(field, "maxLength") || exists(field, "pattern")) && typ != "string" {
			return schemaError("文本约束只能用于文本字段")
		}
		if fallbackNumber(field, "minimum", -1e9) > fallbackNumber(field, "maximum", 1e9) || fallbackNumber(field, "minLength", 0) > fallbackNumber(field, "maxLength", 2000) {
			return schemaError("配置下限不能大于上限")
		}
		if exists(field, "pattern") {
			if _, e := compilePattern(text(field, "pattern")); e != nil {
				return e
			}
		}
		enum, eok := value(field, "enum").([]any)
		if exists(field, "enum") {
			if !eok || len(enum) == 0 || len(enum) > 30 || typ == "array" || typ == "object" {
				return schemaError("枚举必须是相同类型的非空列表")
			}
			for _, v := range enum {
				if kind(v) != typ {
					return schemaError("枚举必须是相同类型的非空列表")
				}
			}
		}
		if exists(field, "x-enumLabels") {
			labels, ok := value(field, "x-enumLabels").([]any)
			if !eok || !ok || len(labels) != len(enum) {
				return schemaError("枚举显示名称必须逐项对应且不超过100字符")
			}
			for _, l := range labels {
				s, ok := stringOf(l)
				if !ok || strings.TrimSpace(s) == "" || units(l) > 100 {
					return schemaError("枚举显示名称必须逐项对应且不超过100字符")
				}
			}
		}
		if ui == "select" && !eok {
			return schemaError("选择控件需要枚举")
		}
		if exists(field, "x-visibleWhen") {
			condition, ok := object(value(field, "x-visibleWhen"))
			other, ook := object(value(properties, text(condition, "field")))
			if !ok || !ook || text(condition, "field") == entry.Name || !in(kind(value(condition, "equals")), "string", "boolean", "number") || text(other, "type") != kind(value(condition, "equals")) {
				return schemaError("条件显示必须引用同级标量字段")
			}
			for _, f := range condition {
				if !in(f.Name, "field", "equals") {
					return schemaError("条件显示必须引用同级标量字段")
				}
			}
		}
		if typ == "object" {
			child := Object{structField("type", "object"), structField("additionalProperties", value(field, "additionalProperties")), structField("properties", value(field, "properties"))}
			if exists(field, "required") {
				child = append(child, structField("required", value(field, "required")))
			}
			if e := inspectObject(child, depth+1, budget); e != nil {
				return e
			}
		} else if exists(field, "properties") || exists(field, "additionalProperties") || exists(field, "required") {
			return schemaError("对象字段只能用于对象类型")
		}
		if typ == "array" {
			for _, key := range []string{"minItems", "maxItems"} {
				if exists(field, key) {
					n, ok := number(value(field, key))
					if !ok || n != math.Trunc(n) || n < 0 || n > 100 {
						return schemaError("数组长度范围无效")
					}
				}
			}
			if fallbackNumber(field, "minItems", 0) > fallbackNumber(field, "maxItems", 100) {
				return schemaError("数组长度范围无效")
			}
			if e := inspectObject(Object{structField("type", "object"), structField("additionalProperties", false), structField("properties", Object{structField("item", value(field, "items"))})}, depth+1, budget); e != nil {
				return e
			}
		} else if exists(field, "items") || exists(field, "minItems") || exists(field, "maxItems") {
			return schemaError("数组字段只能用于数组类型")
		}
		if _, e := valueFor(entry.Name, field, value(field, "default"), 0); e != nil {
			return e
		}
		for _, v := range enum {
			if _, e := valueFor(entry.Name, field, v, 0); e != nil {
				return e
			}
		}
	}
	if exists(schema, "required") {
		required, ok := value(schema, "required").([]any)
		if !ok {
			return schemaError("required 引用了不存在的配置字段")
		}
		for _, v := range required {
			k, ok := stringOf(v)
			if !ok || !exists(properties, k) {
				return schemaError("required 引用了不存在的配置字段")
			}
		}
	}
	return nil
}
func in(v string, options ...string) bool {
	for _, option := range options {
		if option == v {
			return true
		}
	}
	return false
}

func ValidateOptions(schema Object, input any) (Object, error) {
	if e := InspectSettingsSchema(schema); e != nil {
		return nil, e
	}
	encoded := raw(input)
	if encoded == nil || len(encoded) > 128<<10 {
		return nil, errorCode("THEME_OPTIONS_INVALID", "主题配置不能超过128KiB")
	}
	options, ok := object(input)
	properties, _ := object(value(schema, "properties"))
	if !ok {
		return nil, errorCode("THEME_OPTIONS_INVALID", "主题配置包含未声明字段")
	}
	for _, f := range options {
		if forbidden(f.Name) || !exists(properties, f.Name) {
			return nil, errorCode("THEME_OPTIONS_INVALID", "主题配置包含未声明字段")
		}
	}
	out := Object{}
	for _, f := range properties {
		field, _ := object(f.Value)
		v := value(field, "default")
		if exists(options, f.Name) {
			v = value(options, f.Name)
		}
		next, e := valueFor(f.Name, field, v, 0)
		if e != nil {
			return nil, e
		}
		out = append(out, structField(f.Name, next))
	}
	if len(raw(out)) > 128<<10 {
		return nil, errorCode("THEME_OPTIONS_INVALID", "主题配置不能超过128KiB")
	}
	return out, nil
}

func MigrateOptions(schema, previous Object) (Object, []string, error) {
	if e := InspectSettingsSchema(schema); e != nil {
		return nil, nil, e
	}
	reset, removed := []string{}, []string{}
	var migrate func(Object, any, bool, string, int) (any, error)
	migrate = func(field Object, v any, present bool, path string, depth int) (any, error) {
		if !present {
			return valueFor(path, field, value(field, "default"), depth)
		}
		if old, ok := object(v); text(field, "type") == "object" && ok {
			properties, _ := object(value(field, "properties"))
			for _, f := range old {
				if !exists(properties, f.Name) {
					removed = append(removed, path+"."+f.Name)
				}
			}
			out := Object{}
			for _, f := range properties {
				child, _ := object(f.Value)
				next, e := migrate(child, value(old, f.Name), exists(old, f.Name), path+"."+f.Name, depth+1)
				if e != nil {
					return nil, e
				}
				out = append(out, structField(f.Name, next))
			}
			return out, nil
		}
		if old, ok := v.([]any); text(field, "type") == "array" && ok && float64(len(old)) >= fallbackNumber(field, "minItems", 0) && float64(len(old)) <= fallbackNumber(field, "maxItems", 100) {
			item, _ := object(value(field, "items"))
			out := make([]any, len(old))
			for i, v := range old {
				next, e := migrate(item, v, true, fmt.Sprintf("%s[%d]", path, i), depth+1)
				if e != nil {
					return nil, e
				}
				out[i] = next
			}
			return out, nil
		}
		next, e := valueFor(path, field, v, depth)
		if e == nil {
			return next, nil
		}
		reset = append(reset, path)
		return valueFor(path, field, value(field, "default"), depth)
	}
	properties, _ := object(value(schema, "properties"))
	for _, f := range previous {
		if !exists(properties, f.Name) {
			removed = append(removed, f.Name)
		}
	}
	out := Object{}
	for _, f := range properties {
		field, _ := object(f.Value)
		next, e := migrate(field, value(previous, f.Name), exists(previous, f.Name), f.Name, 0)
		if e != nil {
			return nil, nil, e
		}
		out = append(out, structField(f.Name, next))
	}
	normalized, e := ValidateOptions(schema, out)
	return normalized, append(reset, removed...), e
}

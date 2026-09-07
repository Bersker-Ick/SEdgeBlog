package contracts

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"golang.org/x/net/idna"
)

var urlIDNA = idna.New(idna.MapForLookup(), idna.StrictDomainName(false), idna.CheckHyphens(false), idna.CheckJoiners(true), idna.VerifyDNSLength(false), idna.BidiRule())

func publicHTTP(s string) bool {
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return false
		}
	}
	start := strings.Index(s, "://") + 3
	authority := strings.TrimLeft(s[start:], "/")
	if i := strings.IndexAny(authority, "/?#"); i >= 0 {
		authority = authority[:i]
	}
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		if authority[:i] != "" && authority[:i] != ":" {
			return false
		}
		authority = authority[i+1:]
	}
	if !strings.HasPrefix(authority, "[") {
		host, port := authority, ""
		if i := strings.LastIndexByte(host, ':'); i >= 0 {
			port = host[i:]
			host = host[:i]
		}
		decoded, err := url.PathUnescape(host)
		if err != nil || strings.ContainsAny(decoded, " #%/:<>?@[\\]^|\x00") {
			return false
		}
		ascii, err := urlIDNA.ToASCII(decoded)
		if err != nil {
			return false
		}
		authority = ascii + port
	}
	u, err := url.Parse(s[:start] + authority)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if p := u.Port(); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n > 65535 {
			return false
		}
	}
	host := u.Hostname()
	if strings.ContainsAny(host, " <>^|\"{}") {
		return false
	}
	if strings.Contains(host, ":") && net.ParseIP(host) == nil {
		return false
	}
	if !strings.Contains(host, ":") && !validIPv4Host(host) {
		return false
	}
	return true
}

// WHATWG special URLs interpret numeric-ending hosts as IPv4, including its
// historical short, octal and hexadecimal spellings. Invalid numeric addresses
// must not be accepted as arbitrary DNS names by net/url.
func validIPv4Host(host string) bool {
	parts := strings.Split(strings.TrimSuffix(host, "."), ".")
	last := parts[len(parts)-1]
	number := func(s string) (uint64, bool) {
		base := 10
		if len(s) > 2 && strings.EqualFold(s[:2], "0x") {
			base = 16
			s = s[2:]
		} else if len(s) > 1 && s[0] == '0' {
			base = 8
			s = s[1:]
		}
		if s == "" {
			return 0, true
		}
		n, e := strconv.ParseUint(s, base, 32)
		return n, e == nil
	}
	_, numeric := number(last)
	digits := last != ""
	for _, r := range last {
		digits = digits && r >= '0' && r <= '9'
	}
	if !numeric && !digits {
		return true
	}
	if len(parts) > 4 {
		return false
	}
	for i, part := range parts {
		if part == "" {
			return false
		}
		n, ok := number(part)
		if !ok {
			return false
		}
		limit := uint64(255)
		if i == len(parts)-1 {
			limit = (uint64(1) << uint(8*(5-len(parts)))) - 1
		}
		if n > limit {
			return false
		}
	}
	return true
}

var bundledRE = regexp.MustCompile(`^/_media/[a-f0-9-]{36}/(?:pdf/)?[a-f0-9-]{36}\.(?:png|jpe?g|gif|webp|avif|mp3|m4a|ogg|oga|opus|wav|mp4|webm|pdf)$`)
var reservedRE = regexp.MustCompile(`^/(api|admin|_media|_astro|_themes|pagefind|release\.json)(/|$)`)
var optionKeyRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,59}$`)

func bundled(s string) bool {
	if !strings.HasPrefix(s, "/_media/") {
		return false
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	return bundledRE.MatchString(s)
}
func truthy(v any) bool {
	switch x := v.(type) {
	case nil, missingValue:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case cryptox.JSString:
		return len(x) > 0
	}
	if n, ok := number(v); ok {
		return n != 0
	}
	return true
}
func transform(name string, v any, path []any) (any, []Issue) {
	switch name {
	case "trim":
		_, ok := stringValue(v)
		if !ok {
			return v, invalid(path, "string", v)
		}
		return stringTransform(v, "trim"), nil
	case "lowercase":
		_, ok := stringValue(v)
		if !ok {
			return v, invalid(path, "string", v)
		}
		return stringTransform(v, "lowercase"), nil
	case "normalize-path":
		s, ok := v.(string)
		if !ok {
			return v, invalid(path, "string", v)
		}
		if s != "/" {
			s = strings.TrimRight(s, "/")
		}
		return s, nil
	case "navigation-budget":
		count := 0
		var visit func(any, int) bool
		visit = func(items any, depth int) bool {
			a, ok := items.([]any)
			if !ok {
				return true
			}
			count += len(a)
			if depth > 3 || count > 100 {
				return false
			}
			for _, item := range a {
				if !visit(Get(item, "children"), depth+1) {
					return false
				}
			}
			return true
		}
		if !visit(Get(v, "navigation"), 1) {
			return nil, []Issue{issue(at(path, "navigation"), "custom", "菜单最多三层、共100项", true)}
		}
		return v, nil
	case "theme-options-budget":
		nodes := 0
		var walk func(any, int) bool
		walk = func(x any, depth int) bool {
			nodes++
			if depth > 6 || nodes > 20000 {
				return false
			}
			switch item := x.(type) {
			case string:
				return len(utf16.Encode([]rune(item))) <= 2000
			case cryptox.JSString:
				return len(item) <= 2000
			case bool:
				return true
			case []any:
				if len(item) > 100 {
					return false
				}
				for _, child := range item {
					if !walk(child, depth+1) {
						return false
					}
				}
				return true
			}
			if _, ok := number(x); ok {
				return true
			}
			if !isObject(x) {
				return false
			}
			for _, f := range objectFields(x) {
				if !optionKeyRE.MatchString(f.Name) || f.Name == "constructor" || f.Name == "prototype" || f.Name == "__proto__" || !walk(f.Value, depth+1) {
					return false
				}
			}
			return true
		}
		encoded, err := cryptox.EncodeLegacyJSON(ordered(v))
		if !isObject(v) || !walk(v, 0) || err != nil || len(encoded) > 128*1024 {
			return nil, []Issue{issue(path, "custom", "主题配置超出限制或含有非法字段", true)}
		}
		return v, nil
	default:
		return nil, []Issue{issue(path, "custom", "Unbound contract transform "+name, true)}
	}
}
func ordered(v any) any {
	if isObject(v) {
		o := cryptox.OrderedObject{}
		for _, f := range objectFields(v) {
			o = append(o, cryptox.Field{Name: f.Name, Value: ordered(f.Value)})
		}
		return o
	}
	if a, ok := v.([]any); ok {
		out := []any{}
		for _, x := range a {
			out = append(out, ordered(x))
		}
		return out
	}
	return v
}
func refine(name string, v any, path []any, message string) []Issue {
	valid := true
	s, _ := stringValue(v)
	switch name {
	case "media-url":
		valid = bundled(s) || publicHTTP(s)
	case "safe-url":
		valid = s == "" || bundled(s) || publicHTTP(s)
	case "optional-public-url":
		valid = s == "" || publicHTTP(s)
	case "public-http-url":
		valid = publicHTTP(s)
	case "truthy":
		valid = truthy(v)
	case "public-path":
		valid = !reservedRE.MatchString(s)
	case "api-url":
		valid = s == "" || publicHTTP(s)
		if valid && s != "" {
			if i := strings.IndexByte(s, '#'); i >= 0 {
				if i+1 < len(s) {
					valid = false
				}
				s = s[:i]
			}
			if i := strings.IndexByte(s, '?'); i >= 0 && i+1 < len(s) {
				valid = false
			}
		}
	case "navigation-url":
		valid = publicHTTP(s)
		if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
			valid = true
			for _, r := range s {
				if r <= 0x20 || r == 0x7f || r == '\\' {
					valid = false
				}
			}
		}
	case "package-path":
		if len(s) < 2 {
			valid = false
		} else {
			for _, part := range strings.Split(s[2:], "/") {
				if part == "" || part == "." || part == ".." {
					valid = false
				}
			}
		}
	case "safe-option-key":
		valid = s != "__proto__" && s != "constructor" && s != "prototype"
	case "media-group-required":
		_, exists := lookup(v, "group")
		valid = Get(v, "action") != "group" || exists
	case "media-patch-nonempty":
		_, a := lookup(v, "name")
		_, b := lookup(v, "alt")
		_, c := lookup(v, "group")
		valid = a || b || c
	case "unique-ids":
		a, _ := v.([]any)
		seen := map[string]bool{}
		for _, item := range a {
			id := stringIdentity(Get(item, "id"))
			if seen[id] {
				valid = false
			}
			seen[id] = true
		}
	case "nonempty-object":
		valid = len(objectFields(v)) > 0
	case "content-consistency":
		out := []Issue{}
		features := Get(v, "features")
		if Get(v, "kind") == "link" && !truthy(Get(Get(features, "link"), "url")) {
			out = append(out, issue(append(append([]any{}, path...), "features", "link", "url"), "custom", "友链需要有效网址", false))
		}
		if truthy(Get(features, "sourceName")) && !truthy(Get(features, "sourceUrl")) {
			out = append(out, issue(append(append([]any{}, path...), "features", "sourceUrl"), "custom", "转载来源需要原文链接", false))
		}
		return out
	case "site-consistency":
		out := []Issue{}
		authors, _ := Get(v, "authors").([]any)
		seen := map[string]bool{}
		duplicate := false
		for _, author := range authors {
			id := stringIdentity(Get(author, "id"))
			if seen[id] {
				duplicate = true
			}
			seen[id] = true
		}
		if duplicate {
			out = append(out, issue(at(path, "authors"), "custom", "作者标识不能重复", false))
		}
		categories, _ := Get(v, "categoryDefinitions").([]any)
		byName := map[string]any{}
		for _, c := range categories {
			name := stringIdentity(Get(c, "name"))
			byName[name] = c
		}
		if len(byName) != len(categories) {
			out = append(out, issue(at(path, "categoryDefinitions"), "custom", "分类名称不能重复", false))
		}
		for _, c := range categories {
			name := stringIdentity(Get(c, "name"))
			seen := map[string]bool{name: true}
			parent := stringIdentity(Get(c, "parent"))
			for parent != "" {
				ancestor, exists := byName[parent]
				if seen[parent] || !exists {
					out = append(out, issue(at(path, "categoryDefinitions"), "custom", "分类父级不存在或形成循环", false))
					break
				}
				seen[parent] = true
				parent = stringIdentity(Get(ancestor, "parent"))
			}
		}
		return out
	case "published-extensions-consistency":
		out := []Issue{}
		plugins, _ := Get(v, "plugins").([]any)
		ids := map[string]bool{}
		for _, p := range plugins {
			id, _ := Get(p, "id").(string)
			ids[id] = true
		}
		if len(ids) != len(plugins) {
			out = append(out, issue(path, "custom", "重复插件快照", false))
		}
		feeds, _ := Get(v, "feeds").([]any)
		music, _ := Get(v, "music").([]any)
		if len(feeds) > 0 && !ids["feeds"] {
			out = append(out, issue(path, "custom", "订阅功能停用时不能发布订阅内容", false))
		}
		if len(music) > 0 && !ids["music"] {
			out = append(out, issue(path, "custom", "音乐功能停用时不能发布曲目", false))
		}
		for _, f := range objectFields(Get(v, "collections")) {
			if !ids[f.Name] {
				out = append(out, issue(path, "custom", "集合未声明对应插件", false))
				break
			}
		}
		return out
	default:
		return []Issue{issue(path, "custom", "Unbound contract refinement "+name, true)}
	}
	if valid {
		return nil
	}
	if message == "" {
		message = "Invalid input"
	}
	return []Issue{issue(path, "custom", message, false)}
}

// String identity preserves lone UTF-16 surrogates admitted by JavaScript.
func stringIdentity(v any) string {
	if !truthy(v) {
		return ""
	}
	b, _ := cryptox.EncodeLegacyJSON(v)
	return string(b)
}

package contracts

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

func pathMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return Map(v)
}
func pathArray(v any) []any {
	switch a := v.(type) {
	case []any:
		return a
	case []map[string]any:
		out := make([]any, len(a))
		for i, v := range a {
			out[i] = v
		}
		return out
	case []string:
		out := make([]any, len(a))
		for i, v := range a {
			out[i] = v
		}
		return out
	}
	return nil
}
func pathString(m map[string]any, k string) string { v, _ := m[k].(string); return v }
func pathInt(v any) int {
	n, ok := number(v)
	if !ok {
		return 0
	}
	return int(n)
}
func NormalizePath(path string) string {
	if path == "/" {
		return path
	}
	return strings.TrimRight(path, "/")
}
func TaxonomyPath(kind, name string) string {
	var b strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "~%x~", r)
		}
	}
	return "/" + kind + "/" + encodeURIComponent(b.String())
}
func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		v := s[i]
		if (v >= 'A' && v <= 'Z') || (v >= 'a' && v <= 'z') || (v >= '0' && v <= '9') || strings.ContainsRune("-_.!~*'()", rune(v)) {
			b.WriteByte(v)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[v>>4])
			b.WriteByte(hex[v&15])
		}
	}
	return b.String()
}

// CategoryEntries returns route membership and counts in deterministic name
// order. Reader-facing zh-CN locale order remains owned by the Astro executor's
// original shared contract; Go does not approximate ICU's pinyin contractions.
func CategoryEntries(contents, definitions []any) []map[string]any {
	byName := map[string]map[string]any{}
	names := []string{}
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	for _, v := range definitions {
		d := pathMap(v)
		name := pathString(d, "name")
		byName[name] = d
		add(name)
	}
	posts := []map[string]any{}
	for _, v := range contents {
		c := pathMap(v)
		if pathString(c, "kind") == "post" {
			posts = append(posts, c)
			for _, name := range pathArray(c["categories"]) {
				add(fmt.Sprint(name))
			}
		}
	}
	sort.Strings(names)
	out := []map[string]any{}
	for _, name := range names {
		paths := []string{}
		for _, post := range posts {
			match := false
			for _, leaf := range pathArray(post["categories"]) {
				visited := map[string]bool{}
				next := fmt.Sprint(leaf)
				for next != "" && !visited[next] {
					if next == name {
						match = true
						break
					}
					visited[next] = true
					next = pathString(byName[next], "parent")
				}
				if match {
					break
				}
			}
			if match {
				paths = append(paths, pathString(post, "path"))
			}
		}
		entry := map[string]any{}
		for k, v := range byName[name] {
			entry[k] = v
		}
		entry["name"], entry["href"], entry["count"], entry["contentPaths"] = name, TaxonomyPath("categories", name), len(paths), paths
		out = append(out, entry)
	}
	return out
}
func CollectionDefinitions(contents []any, extensions map[string]any, pageSize int) []map[string]any {
	out := []map[string]any{}
	for _, config := range []struct{ kind, path, content, title string }{{"links", "/links", "link", "友链"}, {"moments", "/moments", "moment", "瞬间"}, {"photos", "/photos", "album", "相册"}, {"feeds", "/friends", "", "订阅动态"}} {
		enabled := false
		for _, v := range pathArray(extensions["plugins"]) {
			if pathString(pathMap(v), "id") == config.kind {
				enabled = true
			}
		}
		if !enabled {
			continue
		}
		paths := []string{config.path}
		containers := map[string]map[string]any{}
		for _, v := range contents {
			c := pathMap(v)
			if pathString(c, "kind") == "page" && pathString(pathMap(c["features"]), "template") == config.kind {
				path := pathString(c, "path")
				if _, exists := containers[path]; !exists {
					containers[path] = c
				}
				found := false
				for _, p := range paths {
					if p == path {
						found = true
						break
					}
				}
				if !found {
					paths = append(paths, path)
				}
			}
		}
		settings := pathMap(pathMap(extensions["collections"])[config.kind])
		for _, path := range paths {
			container := containers[path]
			title := pathString(container, "title")
			if title == "" {
				title = pathString(settings, "title")
			}
			if title == "" {
				title = config.title
			}
			size := pageSize
			if v, ok := settings["pageSize"]; ok && v != nil {
				size = pathInt(v)
			}
			row := map[string]any{"kind": config.kind, "path": path, "contentKind": config.content, "title": title, "pageSize": size}
			if container != nil {
				row["containerPath"] = pathString(container, "path")
			}
			out = append(out, row)
		}
	}
	return out
}

// ValidatePublicPaths mirrors the frozen Node route contract, including NFC,
// case folding, reserved outputs, collection aliases and redirect ordering.
func ValidatePublicPaths(bundle map[string]any) error {
	contents := pathArray(bundle["contents"])
	settings := pathMap(bundle["settings"])
	extensions := pathMap(bundle["extensions"])
	pageSize := pathInt(settings["pageSize"])
	if pageSize < 1 {
		return fmt.Errorf("invalid page size")
	}
	enhancements := pathMap(settings["enhancements"])
	seen := map[string]bool{}
	key := func(path string) (string, error) {
		decoded, e := url.PathUnescape(NormalizePath(path))
		if e != nil || !utf8.ValidString(decoded) {
			return "", fmt.Errorf("URI malformed")
		}
		return cases.Lower(language.Und).String(norm.NFC.String(decoded)), nil
	}
	add := func(path string) error {
		k, e := key(path)
		if e != nil {
			return e
		}
		if seen[k] {
			return fmt.Errorf("公开路径冲突：%s", path)
		}
		seen[k] = true
		return nil
	}
	postCount := 0
	tags := []string{}
	tagSeen := map[string]bool{}
	for _, v := range contents {
		c := pathMap(v)
		if pathString(c, "kind") == "post" {
			postCount++
			for _, tag := range pathArray(c["tags"]) {
				name := fmt.Sprint(tag)
				if !tagSeen[name] {
					tags = append(tags, name)
					tagSeen[name] = true
				}
			}
		}
	}
	for _, path := range []string{"/", "/archives", "/tags", "/categories", "/search", "/404", "/rss.xml", "/sitemap.xml", "/robots.txt", "/release.json", "/release-version.json"} {
		if e := add(path); e != nil {
			return e
		}
	}
	if enhancements["safeLinks"] == true {
		if e := add("/out"); e != nil {
			return e
		}
	}
	if enhancements["pwa"] == true {
		for _, path := range []string{"/manifest.webmanifest", "/sw.js"} {
			if e := add(path); e != nil {
				return e
			}
		}
	}
	for n := 2; n <= (postCount+pageSize-1)/pageSize; n++ {
		for _, path := range []string{fmt.Sprintf("/page/%d", n), fmt.Sprintf("/index/page/%d", n)} {
			if e := add(path); e != nil {
				return e
			}
		}
	}
	for _, tag := range tags {
		if e := add(TaxonomyPath("tags", tag)); e != nil {
			return e
		}
	}
	for _, category := range CategoryEntries(contents, pathArray(settings["categoryDefinitions"])) {
		if e := add(pathString(category, "href")); e != nil {
			return e
		}
	}
	containers := map[string]bool{}
	for _, collection := range CollectionDefinitions(contents, extensions, pageSize) {
		path := pathString(collection, "path")
		if e := add(path); e != nil {
			return e
		}
		if container := pathString(collection, "containerPath"); container != "" {
			containers[container] = true
		}
		count := 0
		if pathString(collection, "kind") == "feeds" {
			count = len(pathArray(extensions["feeds"]))
		} else {
			for _, v := range contents {
				if pathString(pathMap(v), "kind") == pathString(collection, "contentKind") {
					count++
				}
			}
		}
		size := pathInt(collection["pageSize"])
		if size < 1 {
			return fmt.Errorf("invalid collection page size")
		}
		for page := 2; page <= (count+size-1)/size; page++ {
			if e := add(fmt.Sprintf("%s/page/%d", path, page)); e != nil {
				return e
			}
		}
	}
	for _, v := range contents {
		path := pathString(pathMap(v), "path")
		if !containers[path] {
			if e := add(path); e != nil {
				return e
			}
		}
	}
	if !seen["/ly"] {
		if e := add("/ly"); e != nil {
			return e
		}
	}
	for _, v := range pathArray(bundle["redirects"]) {
		redirect := pathMap(v)
		from, to := pathString(redirect, "from"), pathString(redirect, "to")
		f, e := key(from)
		if e != nil {
			return e
		}
		target, e := key(to)
		if e != nil {
			return e
		}
		if f == target || !seen[target] {
			return fmt.Errorf("跳转目标不存在：%s", from)
		}
		if e = add(from); e != nil {
			return e
		}
	}
	return nil
}

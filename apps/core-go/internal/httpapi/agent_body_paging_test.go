package httpapi

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func TestAgentHTTPUnicodeBodyPagingPinsRevisionAndContentScope(t *testing.T) {
	f := newAgentHTTPFixture(t)
	f.grantID, f.token = f.newGrant([]string{"content.save", "content.get", "content.compare"}, "own", nil)
	original := strings.Repeat("中文🙂🚀e\u0301\n", 2800) + "末尾🧑‍💻"
	updated := "新版🙂\n" + strings.Repeat("修订内容🚀", 1900)
	save := func(id, body string, base int) agentHTTPResult {
		t.Helper()
		input := f.saveInput(database.MustID(), "/unicode-paging")
		content := input["content"].(map[string]any)
		content["body"] = body
		if id != "" {
			input["contentId"] = id
			content["baseRevision"] = base
		}
		return f.invoke("content.save", input, 200)
	}
	created := save("", original, 0)
	id := created.data["id"].(string)
	// The first response supplies the revision used for every continuation.
	first := f.invoke("content.get", map[string]any{"id": id, "includeBody": true}, 200)
	revision := first.data["revision"]
	if revision != float64(1) {
		t.Fatalf("unexpected initial revision: %v", revision)
	}
	assertPage := func(data map[string]any, key, text string, offset, total, limit int) any {
		t.Helper()
		page, ok := data[key].(map[string]any)
		if !ok {
			t.Fatalf("missing %s", key)
		}
		size := min(limit, total-offset)
		if !utf8.ValidString(text) || utf8.RuneCountInString(text) != size || page["offset"] != float64(offset) || page["length"] != float64(size) || page["total"] != float64(total) || page["unit"] != "unicode-code-points" || page["truncated"] != (offset != 0 || offset+size < total) {
			t.Fatalf("invalid Unicode page metadata/text length: %#v", page)
		}
		next := page["nextOffset"]
		if offset+size < total {
			if next != float64(offset+size) {
				t.Fatalf("bad next offset: %#v", page)
			}
		} else if next != nil {
			t.Fatalf("terminal page has cursor: %#v", page)
		}
		return next
	}
	var joined strings.Builder
	firstText := first.data["content"].(map[string]any)["body"].(string)
	next := assertPage(first.data, "bodyPage", firstText, 0, utf8.RuneCountInString(original), 8192)
	joined.WriteString(firstText)
	save(id, updated, 1)
	for next != nil {
		offset := int(next.(float64))
		got := f.invoke("content.get", map[string]any{"id": id, "revision": revision, "includeBody": true, "bodyOffset": offset, "bodyLimit": 127}, 200)
		if got.data["revision"] != revision {
			t.Fatal("continuation changed revision")
		}
		text := got.data["content"].(map[string]any)["body"].(string)
		next = assertPage(got.data, "bodyPage", text, offset, utf8.RuneCountInString(original), 127)
		joined.WriteString(text)
	}
	if joined.String() != original {
		t.Fatal("pinned pages mixed revisions or split Unicode text")
	}
	current := f.invoke("content.get", map[string]any{"id": id, "includeBody": true, "bodyLimit": 16384}, 200)
	if current.data["revision"] != float64(2) || current.data["content"].(map[string]any)["body"] != updated {
		t.Fatal("latest revision not independently readable")
	}
	metadata := f.invoke("content.get", map[string]any{"id": id}, 200)
	if _, exists := metadata.data["content"].(map[string]any)["body"]; exists {
		t.Fatal("metadata-only read exposed body")
	}
	if _, exists := metadata.data["bodyPage"]; exists {
		t.Fatal("metadata-only read included body cursor")
	}
	// Compare both histories page-by-page even after their current revision moved.
	for _, side := range []struct{ value, page, want string }{{"before", "beforeBodyPage", original}, {"after", "afterBodyPage", updated}} {
		var assembled strings.Builder
		offset := 0
		for {
			compared := f.invoke("content.compare", map[string]any{"id": id, "fromRevision": 1, "toRevision": 2, "bodyOffset": offset, "bodyLimit": 511}, 200)
			text := compared.data[side.value].(map[string]any)["body"].(string)
			next := assertPage(compared.data, side.page, text, offset, utf8.RuneCountInString(side.want), 511)
			assembled.WriteString(text)
			if next == nil {
				break
			}
			offset = int(next.(float64))
		}
		if assembled.String() != side.want {
			t.Fatalf("%s compare pages corrupted text", side.value)
		}
	}
	for _, input := range []map[string]any{{"id": id, "includeBody": true, "bodyOffset": -1}, {"id": id, "includeBody": true, "bodyLimit": 16385}} {
		f.invoke("content.get", input, 400)
	}
	// A cursor/revision must never bypass the selected-content grant.
	otherInput := f.saveInput(database.MustID(), "/outside-page-scope")
	other := f.invoke("content.save", otherInput, 200)
	_, limited := f.newGrant([]string{"content.get", "content.compare"}, "selected", []string{id})
	f.token = limited
	f.invoke("content.get", map[string]any{"id": id, "revision": 1, "includeBody": true, "bodyOffset": 8192}, 200)
	f.invoke("content.get", map[string]any{"id": other.data["id"], "revision": 1, "includeBody": true, "bodyOffset": 1}, 403)
	f.invoke("content.compare", map[string]any{"id": other.data["id"], "fromRevision": 1, "toRevision": 1, "bodyOffset": 1}, 403)
}

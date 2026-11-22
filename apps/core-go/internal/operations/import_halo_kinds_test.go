package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func enablePlugin(t *testing.T, db *database.Store, id string) {
	t.Helper()
	if _, e := db.Exec(context.Background(),
		`INSERT INTO plugins(id,version,enabled,revision,settings,updated_at) VALUES(?,'1.0.0',1,1,'{}',?)
ON CONFLICT(id) DO UPDATE SET enabled=1`,
		id, database.Now()); e != nil {
		t.Fatal(e)
	}
}

// The migration used to import everything as a post. Pages, friend links and
// moments now keep their own kind, otherwise the theme collections stay empty
// after a successful import.
func TestHaloImportKeepsContentKinds(t *testing.T) {
	s, p := fixture(t)
	root := t.TempDir()
	source := filepath.Join(root, "input")
	if e := os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	files := map[string]string{
		"post.md":   "---\ntitle: 文章\ntags: [one]\n---\n正文\n",
		"page.md":   "---\ntitle: 关于\n---\n独立页面\n",
		"link.md":   "---\ntitle: 友站\nurl: https://friend.example.com\nlogo: https://friend.example.com/logo.png\ndescription: 一个朋友\n---\n\n",
		"moment.md": "---\ntitle: 傍晚\n---\n随手记\n",
	}
	records := []any{}
	kinds := map[string]string{"post.md": "post", "page.md": "singlepage", "link.md": "links", "moment.md": "moments"}
	for name, body := range files {
		if e := os.WriteFile(filepath.Join(source, name), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
		digest := sha256.Sum256([]byte(body))
		records = append(records, map[string]any{
			"filename": name,
			"sha256":   hex.EncodeToString(digest[:]),
			"format":   "markdown",
			"kind":     kinds[name],
			"metadata": map[string]any{"title": strings.TrimSuffix(name, ".md")},
		})
	}
	inventory := filepath.Join(root, "inventory.json")
	raw, _ := json.Marshal(map[string]any{"source": source, "records": records})
	if e := os.WriteFile(inventory, raw, 0600); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	opts := ImportOptions{InventoryPath: inventory, DB: s.DB, ReportPath: filepath.Join(root, "report.json"), AccountID: p.AccountID, Apply: true}

	// Link and moment content is gated by its extension. Importing while the
	// extension is off reports each record instead of quietly downgrading it.
	report, err := ImportHalo(ctx, opts)
	if err != nil || !report.Blocked {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	got := map[string]string{}
	for _, record := range report.Records {
		got[record.Filename] = record.Status + ":" + record.Reason
	}
	if got["link.md"] != "failed:PLUGIN_DISABLED" || got["moment.md"] != "failed:PLUGIN_DISABLED" {
		t.Fatalf("disabled plugin reasons=%v", got)
	}
	if !strings.HasPrefix(got["post.md"], "draft-imported") || !strings.HasPrefix(got["page.md"], "draft-imported") {
		t.Fatalf("posts and pages must not depend on extensions: %v", got)
	}

	enablePlugin(t, s.DB, "links")
	enablePlugin(t, s.DB, "moments")
	report, err = ImportHalo(ctx, opts)
	if err != nil || report.Blocked {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	want := map[string]string{"post.md": "post", "page.md": "page", "link.md": "link", "moment.md": "moment"}
	for _, record := range report.Records {
		if record.Status != "unchanged" && record.Status != "draft-imported" {
			t.Fatalf("%s status=%s reason=%s", record.Filename, record.Status, record.Reason)
		}
		if record.ID == "" {
			continue
		}
		kind, linkURL := storedKind(t, s.DB, record.ID)
		if kind != want[record.Filename] {
			t.Fatalf("%s kind=%s want %s", record.Filename, kind, want[record.Filename])
		}
		if record.Filename == "link.md" && linkURL != "https://friend.example.com" {
			t.Fatalf("link url=%q", linkURL)
		}
	}
}

func TestHaloImportRejectsUnknownKindAndMissingLinkURL(t *testing.T) {
	s, p := fixture(t)
	root := t.TempDir()
	source := filepath.Join(root, "input")
	if e := os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	enablePlugin(t, s.DB, "links")
	files := map[string]string{
		"odd.md":  "---\ntitle: 未知\n---\n正文\n",
		"bare.md": "---\ntitle: 缺网址\n---\n正文\n",
	}
	records := []any{}
	for name, body := range files {
		if e := os.WriteFile(filepath.Join(source, name), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
		digest := sha256.Sum256([]byte(body))
		kind := "links"
		if name == "odd.md" {
			kind = "quantum"
		}
		records = append(records, map[string]any{
			"filename": name, "sha256": hex.EncodeToString(digest[:]), "format": "markdown", "kind": kind,
		})
	}
	inventory := filepath.Join(root, "inventory.json")
	raw, _ := json.Marshal(map[string]any{"source": source, "records": records})
	if e := os.WriteFile(inventory, raw, 0600); e != nil {
		t.Fatal(e)
	}
	report, err := ImportHalo(context.Background(), ImportOptions{
		InventoryPath: inventory, DB: s.DB, ReportPath: filepath.Join(root, "report.json"), AccountID: p.AccountID, Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, record := range report.Records {
		reasons[record.Filename] = record.Reason
	}
	if reasons["odd.md"] != "UNKNOWN_CONTENT_KIND" || reasons["bare.md"] != "MISSING_LINK_URL" {
		t.Fatalf("reasons=%v", reasons)
	}
	if !report.Blocked {
		t.Fatal("bad records must block the batch")
	}
	count, e := s.DB.One(context.Background(), "SELECT count(*) n FROM contents")
	if e != nil || count.Int("n") != 0 {
		t.Fatalf("bad records leaked into contents: %v", e)
	}
}

// storedKind reads the draft revision, because an import never selects one for
// publication.
func storedKind(t *testing.T, db *database.Store, id string) (string, string) {
	t.Helper()
	ctx := context.Background()
	row, err := db.One(ctx, "SELECT value FROM revisions WHERE content_id=? ORDER BY revision DESC LIMIT 1", id)
	if err != nil || row == nil {
		t.Fatalf("revision for %s: %v", id, err)
	}
	var parsed map[string]any
	if err = json.Unmarshal([]byte(row.String("value")), &parsed); err != nil {
		t.Fatal(err)
	}
	kind, _ := parsed["kind"].(string)
	linkURL := ""
	if features, ok := parsed["features"].(map[string]any); ok {
		if link, ok := features["link"].(map[string]any); ok {
			linkURL, _ = link["url"].(string)
		}
	}
	return kind, linkURL
}

package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
)

func TestHaloDryRunDraftReplayMetadataDeltaAndLocalConflict(t *testing.T) {
	s, p := fixture(t)
	root := t.TempDir()
	source := filepath.Join(root, "input")
	if e := os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	body := []byte("---\ntitle: Ignore frontmatter title\ntags: [one, two]\ncategories: [notes]\n---\n# synthetic article\n")
	if e := os.WriteFile(filepath.Join(source, "post.md"), body, 0600); e != nil {
		t.Fatal(e)
	}
	hash := sha256.Sum256(body)
	record := map[string]any{"filename": "post.md", "sha256": hex.EncodeToString(hash[:]), "format": "markdown", "metadata": map[string]any{"legacyId": "p1", "title": "Mapped title", "permalink": "/post"}}
	inventory := filepath.Join(root, "inventory.json")
	write := func() {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"source": source, "records": []any{record}})
		if e := os.WriteFile(inventory, raw, 0600); e != nil {
			t.Fatal(e)
		}
	}
	write()
	opts := ImportOptions{InventoryPath: inventory, DBPath: filepath.Join(root, "does-not-exist.sqlite"), ReportPath: filepath.Join(root, "report.json"), AccountID: p.AccountID}
	ctx := context.Background()
	r, e := ImportHalo(ctx, opts)
	if e != nil || r.Records[0].Status != "ready" {
		t.Fatalf("dry=%+v %v", r, e)
	}
	if _, e = os.Stat(opts.DBPath); !os.IsNotExist(e) {
		t.Fatal("dry run created database")
	}
	opts.Apply = true
	opts.DB = s.DB
	r, e = ImportHalo(ctx, opts)
	if e != nil || r.Blocked || r.Records[0].Status != "draft-imported" {
		t.Fatalf("apply=%+v %v", r, e)
	}
	id := r.Records[0].ID
	r, e = ImportHalo(ctx, opts)
	if e != nil || r.Records[0].Status != "unchanged" {
		t.Fatalf("replay=%+v %v", r, e)
	}
	record["publicMatch"] = map[string]any{"title": "Corrected public title", "route": "/post", "publishedAt": "2020-01-02T03:04:05Z"}
	write()
	r, e = ImportHalo(ctx, opts)
	if e != nil || r.Records[0].Status != "draft-updated" {
		t.Fatalf("delta=%+v %v", r, e)
	}
	row, _ := s.DB.One(ctx, "SELECT * FROM contents WHERE id=?", id)
	if row["selected_revision"] != nil {
		t.Fatal("import published content")
	}
	cs := &content.Service{DB: s.DB, Parse: contracts.ParseObject}
	raw, e := cs.Revision(ctx, id, row.Int("revision"))
	if e != nil {
		t.Fatal(e)
	}
	decoded, e := contracts.DecodeJSON(raw)
	if e != nil {
		t.Fatal(e)
	}
	input, e := contracts.ParseObject("ContentInputSchema", decoded)
	if e != nil {
		t.Fatal(e)
	}
	input = set(set(input, "title", "Local edit"), "baseRevision", row.Int("revision"))
	if _, e = cs.Save(ctx, input, id, p.AccountID); e != nil {
		t.Fatal(e)
	}
	record["publicMatch"].(map[string]any)["title"] = "Another correction"
	write()
	r, e = ImportHalo(ctx, opts)
	if e != nil || !r.Blocked || r.Records[0].Status != "conflict-local-edits" {
		t.Fatalf("conflict=%+v %v", r, e)
	}
}
func TestHaloRejectsExecutableMetadataAndChecksumBeforeAnyWrite(t *testing.T) {
	if body, _, err := frontmatter("---\r\ntags: [x]\r\n---\r\nline1\r\nline2\r\n"); err != nil || body != "line1\r\nline2\r\n" {
		t.Fatalf("body line endings changed %q %v", body, err)
	}
	if _, _, e := frontmatter("---javascript\nprocess.exit()\n---\nbody"); e == nil {
		t.Fatal("executable metadata accepted")
	}
	body, meta, e := frontmatter("---\ntitle: Broken colon:\ntags: [x]\n---\nbody")
	if e != nil || body != "body" || meta["title"] != "Broken colon:" {
		t.Fatalf("legacy colon=%q %v %v", body, meta, e)
	}
	s, _ := fixture(t)
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "a.md"), []byte("one"), 0600)
	_ = os.WriteFile(filepath.Join(root, "b.md"), []byte("two"), 0600)
	h := sha256.Sum256([]byte("one"))
	raw, _ := json.Marshal(map[string]any{"source": root, "records": []any{map[string]any{"filename": "a.md", "sha256": hex.EncodeToString(h[:]), "format": "markdown"}, map[string]any{"filename": "b.md", "sha256": "wrong", "format": "markdown"}}})
	path := filepath.Join(root, "inventory.json")
	_ = os.WriteFile(path, raw, 0600)
	_, e = ImportHalo(context.Background(), ImportOptions{InventoryPath: path, Apply: true, DB: s.DB, ReportPath: filepath.Join(root, "report.json")})
	if e == nil {
		t.Fatal("checksum mismatch accepted")
	}
	row, _ := s.DB.One(context.Background(), "SELECT count(*) n FROM contents")
	if row.Int("n") != 0 {
		t.Fatal("partial import before checksum validation")
	}
}

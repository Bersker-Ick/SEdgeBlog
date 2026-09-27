package writing

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func fixture(t *testing.T) (*Service, *security.Principal, *security.Principal) {
	t.Helper()
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec(ctx, "INSERT INTO admins VALUES(?,?)", "owner", "disabled-synthetic-password"); err != nil {
		t.Fatal(err)
	}
	sec, err := security.Register(http.NewServeMux(), db, security.Options{})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := sec.ResolveActor(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, "INSERT INTO admins VALUES(?,?)", "author", "disabled-synthetic-password"); err != nil {
		t.Fatal(err)
	}
	authorID := database.MustID()
	if _, err = db.Exec(ctx, "INSERT INTO account_ids VALUES(?,?)", "author", authorID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, "INSERT INTO account_profiles(account_id,role,created_at) VALUES(?,?,?)", authorID, "author", database.Now()); err != nil {
		t.Fatal(err)
	}
	author, err := sec.ResolveActor(ctx, "author")
	if err != nil {
		t.Fatal(err)
	}
	return &Service{DB: db, Security: sec, Content: &content.Service{DB: db, Parse: contracts.ParseObject}}, owner, author
}
func code(t *testing.T, err error, want string) {
	t.Helper()
	var e interface{ ErrorCode() string }
	if !errors.As(err, &e) || e.ErrorCode() != want {
		t.Fatalf("wanted %s got %#v", want, err)
	}
}
func object(t *testing.T, data []byte) any {
	t.Helper()
	out, err := contracts.DecodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func saveRequest(id, path string) map[string]any {
	return map[string]any{"operationId": id, "content": map[string]any{"title": " 保存标题 ", "path": path, "body": "<p>正文</p>"}}
}
func TestSaveIdempotencyAuthorizationAndRevision(t *testing.T) {
	s, owner, author := fixture(t)
	ctx := context.Background()
	op := database.MustID()
	input := saveRequest(op, "/idempotent")
	first, err := s.Save(ctx, author, input)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Save(ctx, author, input)
	if err != nil || string(first) != string(again) {
		t.Fatalf("replay changed receipt: %s %s %v", first, again, err)
	}
	id := text(object(t, first), "id")
	row, err := s.DB.One(ctx, "SELECT count(*) n FROM contents")
	if err != nil || row.Int("n") != 1 {
		t.Fatal("duplicate content")
	}
	input["content"].(map[string]any)["title"] = "different"
	_, err = s.Save(ctx, author, input)
	code(t, err, "OPERATION_CONFLICT")
	receipt, err := s.Receipt(ctx, author, op)
	if err != nil || string(receipt) != string(first) {
		t.Fatal("receipt mismatch", err)
	}
	if _, err = s.DB.Exec(ctx, "UPDATE content_ownership SET account_id=? WHERE content_id=?", owner.AccountID, id); err != nil {
		t.Fatal(err)
	}
	_, err = s.Receipt(ctx, author, op)
	code(t, err, "FORBIDDEN")
	_, err = s.Save(ctx, author, saveRequest(op, "/idempotent"))
	code(t, err, "FORBIDDEN")
	row, _ = s.DB.One(ctx, "SELECT count(*) n FROM writing_operations")
	if row.Int("n") != 1 {
		t.Fatal("failed operation changed receipts")
	}
}
func TestBatchAtomicConflictAndReplay(t *testing.T) {
	s, owner, _ := fixture(t)
	ctx := context.Background()
	var ids []string
	for _, path := range []string{"/a", "/b"} {
		data, err := s.Save(ctx, owner, saveRequest(database.MustID(), path))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, text(object(t, data), "id"))
	}
	req := map[string]any{"operationId": database.MustID(), "action": "update", "selections": []any{map[string]any{"id": ids[0], "revision": 1}, map[string]any{"id": ids[1], "revision": 2}}, "patch": map[string]any{"pinned": true}}
	_, err := s.Batch(ctx, owner, req)
	code(t, err, "REVISION_CONFLICT")
	for _, id := range ids {
		row, _ := s.DB.One(ctx, "SELECT revision FROM contents WHERE id=?", id)
		if row.Int("revision") != 1 {
			t.Fatal("partial batch update")
		}
	}
	req["selections"].([]any)[1].(map[string]any)["revision"] = 1
	first, err := s.Batch(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Batch(ctx, owner, req)
	if err != nil || string(first) != string(again) {
		t.Fatal("batch replay changed", err)
	}
	for _, id := range ids {
		item, err := s.Content.Get(ctx, id)
		if err != nil || item.Revision != 2 {
			t.Fatal(item, err)
		}
		parsed := object(t, item.Content)
		if !boolean(contracts.Get(parsed, "features"), "pinned") {
			t.Fatal("pinned patch lost")
		}
	}
	req["operationId"] = database.MustID()
	req["selections"] = []any{map[string]any{"id": ids[0], "revision": 2}, map[string]any{"id": ids[1], "revision": 2}}
	req["patch"] = map[string]any{"group": "friends"}
	_, err = s.Batch(ctx, owner, req)
	code(t, err, "GROUP_LINK_ONLY")
}
func TestPublishDependencyTransaction(t *testing.T) {
	s, owner, _ := fixture(t)
	ctx := context.Background()
	data, err := s.Save(ctx, owner, saveRequest(database.MustID(), "/publish"))
	if err != nil {
		t.Fatal(err)
	}
	id := text(object(t, data), "id")
	req := map[string]any{"operationId": database.MustID(), "action": "publish", "selections": []any{map[string]any{"id": id, "revision": 1}}}
	_, err = s.Batch(ctx, owner, req)
	code(t, err, "PUBLISH_UNAVAILABLE")
	s.Targets = func(context.Context) ([]string, error) { return []string{"test-target"}, nil }
	req["targets"] = []any{"unknown"}
	_, err = s.Batch(ctx, owner, req)
	code(t, err, "TARGET_UNKNOWN")
	req["targets"] = []any{"test-target"}
	s.QueueRelease = func(ctx context.Context, p *security.Principal, selections []Selection, targets []string, reason string) (any, error) {
		if p.AccountID != owner.AccountID || len(selections) != 1 || selections[0].ID != id || len(targets) != 1 || targets[0] != "test-target" {
			t.Fatal("callback parameters")
		}
		if _, err := s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", database.MustID(), "synthetic-publish-before-failure", id, database.Now()); err != nil {
			return nil, err
		}
		return nil, errors.New("synthetic transaction failure")
	}
	_, err = s.Batch(ctx, owner, req)
	if err == nil {
		t.Fatal("failed publish accepted")
	}
	row, _ := s.DB.One(ctx, "SELECT count(*) n FROM audit WHERE action='synthetic-publish-before-failure'")
	if row.Int("n") != 0 {
		t.Fatal("publication callback escaped transaction")
	}
	row, _ = s.DB.One(ctx, "SELECT 1 FROM writing_operations WHERE operation_id=?", req["operationId"])
	if row != nil {
		t.Fatal("failed publish receipt persisted")
	}
}
func TestNodeOperationHashes(t *testing.T) {
	s, owner, _ := fixture(t)
	ctx := context.Background()
	data, err := os.ReadFile("../../../../tests/fixtures/migration/writing-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		InitialContent struct {
			ID      string
			Content json.RawMessage
		}
		Vectors []struct {
			Kind        string
			Input       json.RawMessage
			RequestHash string
		}
	}
	if err = json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	initial := object(t, golden.InitialContent.Content)
	if _, err = s.DB.Exec(ctx, "INSERT INTO contents(id,path,revision,updated_at) VALUES(?,?,1,?)", golden.InitialContent.ID, text(initial, "path"), database.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(ctx, "INSERT INTO revisions VALUES(?,1,?,?)", golden.InitialContent.ID, string(golden.InitialContent.Content), database.Now()); err != nil {
		t.Fatal(err)
	}
	if err = s.Security.OwnContent(ctx, golden.InitialContent.ID, owner); err != nil {
		t.Fatal(err)
	}
	for _, v := range golden.Vectors {
		input := object(t, v.Input)
		table := "writing_operations"
		switch v.Kind {
		case "save":
			_, err = s.Save(ctx, owner, input)
		case "batch":
			_, err = s.Batch(ctx, owner, input)
		case "template":
			_, err = s.CreateTemplate(ctx, owner, input)
			table = "writing_template_operations"
		}
		if err != nil {
			t.Fatal(v.Kind, err)
		}
		row, err := s.DB.One(ctx, "SELECT request_hash FROM "+table+" WHERE operation_id=?", text(input, "operationId"))
		if err != nil || row.String("request_hash") != v.RequestHash {
			t.Fatalf("Node %s hash differs: %v %v wanted %s", v.Kind, row, err, v.RequestHash)
		}
	}
}

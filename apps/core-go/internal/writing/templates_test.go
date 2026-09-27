package writing

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func TestTemplateLifecycleSharingAndBuiltinRevision(t *testing.T) {
	s, owner, author := fixture(t)
	ctx := context.Background()
	items, err := s.ListTemplates(ctx, author)
	if err != nil || len(items) != 4 {
		t.Fatal(items, err)
	}
	for _, item := range items {
		if !item.Builtin || item.Editable {
			t.Fatal("builtin metadata")
		}
	}
	_, err = s.TemplateSnapshot(ctx, author, "builtin-tutorial", 2)
	code(t, err, "TEMPLATE_CONFLICT")
	raw := map[string]any{"name": " 模板 ", "body": "# 内容", "shared": true, "operationId": database.MustID()}
	_, err = s.CreateTemplate(ctx, author, raw)
	code(t, err, "TEMPLATE_SHARING_DENIED")
	raw["shared"] = false
	created, err := s.CreateTemplate(ctx, author, raw)
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "模板" || created.Builtin || !created.Editable || created.Revision != 1 {
		t.Fatal(created)
	}
	repeated, err := s.CreateTemplate(ctx, author, raw)
	if err != nil || repeated.ID != created.ID {
		t.Fatal("create replay", err)
	}
	raw["name"] = "different"
	_, err = s.CreateTemplate(ctx, author, raw)
	code(t, err, "TEMPLATE_OPERATION_CONFLICT")
	raw["name"] = " 模板 "
	_, err = s.TemplateSnapshot(ctx, owner, created.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	update := map[string]any{"name": "第二版", "body": "<p>HTML</p>", "format": "html", "baseRevision": 1}
	updated, err := s.UpdateTemplate(ctx, author, created.ID, update)
	if err != nil || updated.Revision != 2 {
		t.Fatal(updated, err)
	}
	_, err = s.UpdateTemplate(ctx, author, created.ID, update)
	code(t, err, "TEMPLATE_CONFLICT")
	_, err = s.TemplateSnapshot(ctx, author, created.ID, 1)
	code(t, err, "TEMPLATE_CONFLICT")
	// Replaying create returns the current accessible template, matching Node.
	repeated, err = s.CreateTemplate(ctx, author, raw)
	if err != nil || repeated.Revision != 2 {
		t.Fatal(repeated, err)
	}
	_, err = s.DeleteTemplate(ctx, author, created.ID, map[string]any{"baseRevision": 1})
	code(t, err, "TEMPLATE_CONFLICT")
	deleted, err := s.DeleteTemplate(ctx, owner, created.ID, map[string]any{"baseRevision": 2})
	if err != nil || !deleted["deleted"] {
		t.Fatal(deleted, err)
	}
	_, err = s.CreateTemplate(ctx, author, raw)
	code(t, err, "TEMPLATE_NOT_FOUND")
	shared, err := s.CreateTemplate(ctx, owner, map[string]any{"name": "共享", "body": "", "shared": true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.UpdateTemplate(ctx, author, shared.ID, map[string]any{"name": "尝试覆盖", "body": "", "baseRevision": 1})
	code(t, err, "TEMPLATE_FORBIDDEN")
	_, err = s.DeleteTemplate(ctx, author, shared.ID, map[string]any{"baseRevision": 1})
	code(t, err, "TEMPLATE_FORBIDDEN")
}
func TestTemplateReferencesCheckLegacyMediaAndAssets(t *testing.T) {
	s, owner, author := fixture(t)
	ctx := context.Background()
	mediaID, sourceID, versionID, fileID := database.MustID(), database.MustID(), database.MustID(), database.MustID()
	legacyURL := "https://media.example.org/legacy.png"
	assetURL := "https://media.example.org/asset.webp"
	statements := []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO media(id,object_key,url,original_url,name,mime,size,sha256,created_at) VALUES(?,?,?,?,?,?,?,?,?)", []any{mediaID, "test-key", legacyURL, legacyURL, "private", "image/png", 1, "synthetic", database.Now()}},
		{"INSERT INTO media_ownership VALUES(?,?,0)", []any{mediaID, owner.AccountID}},
		{"INSERT INTO asset_sources(id,account_id,name,mime,kind,size,sha256,path,alt,group_name,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", []any{sourceID, owner.AccountID, "asset", "image/webp", "image", 1, "synthetic", "/unused-synthetic-file", "", "", database.Now()}},
		{"INSERT INTO asset_versions(id,source_id,recipe,processor_version,identity,state,created_at) VALUES(?,?,?,?,?,?,?)", []any{versionID, sourceID, "{}", "synthetic", "synthetic-version", "ready", database.Now()}},
		{"INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,url) VALUES(?,?,?,?,?,?,?,?)", []any{fileID, versionID, "original", "/unused-synthetic-file", "image/webp", 1, "synthetic", assetURL}},
	}
	for _, statement := range statements {
		if _, err := s.DB.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct{ url, code string }{{legacyURL, "FORBIDDEN"}, {assetURL, "ASSET_MISSING"}} {
		_, err := s.CreateTemplate(ctx, author, map[string]any{"name": "private-ref", "body": fmt.Sprintf("![image](%s)", test.url)})
		code(t, err, test.code)
	}
	legacy, err := s.CreateTemplate(ctx, owner, map[string]any{"name": "legacy", "body": "", "defaultMetadata": map[string]any{"cover": legacyURL}, "shared": true})
	if err != nil {
		t.Fatal(err)
	}
	asset, err := s.CreateTemplate(ctx, owner, map[string]any{"name": "asset", "body": "![image](" + assetURL + ")", "shared": true})
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.ListTemplates(ctx, author)
	if err != nil || len(list) != 4 {
		t.Fatal("private reference leaked", len(list), err)
	}
	_, err = s.TemplateSnapshot(ctx, author, asset.ID, 1)
	code(t, err, "ASSET_MISSING")
	_, err = s.TemplateSnapshot(ctx, author, legacy.ID, 1)
	code(t, err, "FORBIDDEN")
	if _, err = s.DB.Exec(ctx, "UPDATE media_ownership SET shared=1 WHERE media_id=?", mediaID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(ctx, "UPDATE asset_sources SET shared=1 WHERE id=?", sourceID); err != nil {
		t.Fatal(err)
	}
	list, err = s.ListTemplates(ctx, author)
	if err != nil || len(list) != 6 {
		t.Fatal("shared media hidden", len(list), err)
	}
	if _, err = s.TemplateSnapshot(ctx, author, asset.ID, 1); err != nil {
		t.Fatal(err)
	}
	// Revocation is checked again at the mutation, not cached from list/snapshot.
	if _, err = s.DB.Exec(ctx, "UPDATE asset_sources SET shared=0 WHERE id=?", sourceID); err != nil {
		t.Fatal(err)
	}
	_, err = s.Save(ctx, author, map[string]any{"operationId": database.MustID(), "templateId": asset.ID, "templateRevision": 1, "content": map[string]any{"title": "ref", "path": "/ref", "body": ""}})
	code(t, err, "ASSET_MISSING")
	row, _ := s.DB.One(ctx, "SELECT count(*) n FROM contents")
	if row.Int("n") != 0 {
		t.Fatal("forbidden template wrote content")
	}
}
func TestConcurrentSaveIsSingleOperation(t *testing.T) {
	s, _, author := fixture(t)
	ctx := context.Background()
	request := saveRequest(database.MustID(), "/concurrent")
	const workers = 8
	var wg sync.WaitGroup
	results := make(chan string, workers)
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := s.Save(ctx, author, request)
			if err != nil {
				errs <- err
				return
			}
			results <- string(result)
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	first := ""
	for result := range results {
		if first != "" && first != result {
			t.Fatal("concurrent receipt diverged")
		}
		first = result
	}
	row, _ := s.DB.One(ctx, "SELECT count(*) n FROM contents")
	if row.Int("n") != 1 {
		t.Fatal("concurrent duplicate")
	}
}

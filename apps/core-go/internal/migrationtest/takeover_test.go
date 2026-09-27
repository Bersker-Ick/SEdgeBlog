// Package migrationtest contains opt-in, isolated cross-runtime acceptance tests.
// It is never linked into a production command and accepts no existing user DB.
package migrationtest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/config"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/httpapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/themes"
)

type input struct {
	AccountID    string `json:"accountId"`
	Username     string `json:"username"`
	LegacyID     string `json:"legacyId"`
	ReleaseID    string `json:"releaseId"`
	DeploymentID string `json:"deploymentId"`
	SessionToken string `json:"sessionToken"`
	TOTPSecret   string `json:"totpSecret"`
	SourceID     string `json:"sourceId"`
	VersionID    string `json:"versionId"`
	AssetPath    string `json:"assetPath"`
	FilePath     string `json:"filePath"`
	AssetSHA256  string `json:"assetSHA256"`
	Original     struct {
		Revisions []struct {
			Value string `json:"value"`
		} `json:"revisions"`
		Release struct {
			Bundle string `json:"bundle"`
		} `json:"release"`
		TOTP struct {
			Encrypted string `json:"encrypted_secret"`
			KeyID     string `json:"key_id"`
		} `json:"totp"`
		Binding struct {
			Binding string `json:"binding"`
		} `json:"binding"`
	} `json:"original"`
}

func readJSON(t *testing.T, path string, out any) {
	t.Helper()
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(b, out); e != nil {
		t.Fatal(e)
	}
}
func row(t *testing.T, db *database.Store, q string, args ...any) database.Row {
	t.Helper()
	r, e := db.One(context.Background(), q, args...)
	if e != nil || r == nil {
		t.Fatalf("query failed: %v", e)
	}
	return r
}
func execute(t *testing.T, db *database.Store, q string, args ...any) {
	t.Helper()
	if _, e := db.Exec(context.Background(), q, args...); e != nil {
		t.Fatal(e)
	}
}

func TestNodeTakeoverAndRestore(t *testing.T) {
	root := os.Getenv("SEDGE_TEST_TAKEOVER_ROOT")
	if root == "" {
		t.Skip("run tools/migration/takeover-rehearsal.ts to create an isolated Node fixture")
	}
	if !filepath.IsAbs(root) || !strings.HasPrefix(filepath.Base(root), "sedge-takeover-rehearsal-") {
		t.Fatal("refusing non-rehearsal root")
	}
	var marker struct {
		Synthetic bool   `json:"syntheticOnly"`
		Purpose   string `json:"purpose"`
	}
	readJSON(t, filepath.Join(root, "synthetic-only.json"), &marker)
	if !marker.Synthetic || marker.Purpose != "migration-takeover" {
		t.Fatal("synthetic marker required")
	}
	var seed input
	readJSON(t, filepath.Join(root, "input.json"), &seed)
	c, e := config.Load()
	if e != nil {
		t.Fatal(e)
	}
	if c.Database != filepath.Join(root, "data", "blog.sqlite") || c.HTTP.DataDir != filepath.Join(root, "data") {
		t.Fatal("database escaped isolated fixture")
	}
	db, e := database.Open(c.Database, database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	app, e := httpapi.New(db, c.HTTP)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	for i, old := range seed.Original.Revisions {
		revision, e := app.Content.Revision(ctx, seed.LegacyID, int64(i+1))
		if e != nil || string(revision) != old.Value {
			t.Fatal("Node revision bytes changed on takeover", e)
		}
	}
	if row(t, db, "SELECT bundle FROM releases WHERE id=?", seed.ReleaseID).String("bundle") != seed.Original.Release.Bundle {
		t.Fatal("frozen release JSON changed")
	}
	if row(t, db, "SELECT state FROM deployments WHERE id=?", seed.DeploymentID).String("state") != "unknown" {
		t.Fatal("unknown provider result changed without reconciliation")
	}
	if row(t, db, "SELECT binding FROM asset_storage_bindings WHERE entity_type='version' AND entity_id=?", seed.VersionID).String("binding") != seed.Original.Binding.Binding {
		t.Fatal("storage binding changed")
	}
	ring, e := config.LoadKeyring(ctx)
	if e != nil {
		t.Fatal(e)
	}
	factor := row(t, db, "SELECT * FROM account_totp WHERE account_id=?", seed.AccountID)
	plain, e := cryptox.OpenSecret(ring.Keys[factor.String("key_id")], seed.AccountID, "totp", factor.String("key_id"), factor.String("encrypted_secret"))
	if e != nil || plain != seed.TOTPSecret {
		t.Fatal("Node TOTP cannot be decrypted by Go", e)
	}
	request := httptest.NewRequest(http.MethodGet, "http://localhost:3000/api/admin/me", nil)
	request.AddCookie(&http.Cookie{Name: "sedge_session", Value: seed.SessionToken})
	principal, e := app.Security.Session(request)
	if e != nil || principal == nil || principal.AccountID != seed.AccountID {
		t.Fatal("Node session rejected by Go", e)
	}
	if e = themes.VerifySnapshot(ctx, db, c.HTTP.DataDir); e != nil {
		t.Fatal("Node themes incompatible", e)
	}
	if e = app.Assets.VerifyBackupFiles(ctx, c.HTTP.Assets.Root); e != nil {
		t.Fatal(e)
	}
	// Exercise the real content and interaction services, including validation,
	// immutable revisions, ownership audit, rate limits, and operation replay.
	updated, e := app.Content.Save(ctx, map[string]any{"title": "Go 接管第三稿", "path": "/synthetic-legacy", "body": "Go 接管后追加的第三稿；保留旧选定修订。", "baseRevision": 2}, seed.LegacyID, principal.AccountID)
	if e != nil || updated.Revision != 3 {
		t.Fatal(updated, e)
	}
	created, e := app.Content.Save(ctx, map[string]any{"title": "Go 新增合成文章", "path": "/synthetic-go-created", "body": "Go 新增文章：数据库回退时必须保留。"}, "", principal.AccountID)
	if e != nil {
		t.Fatal(e)
	}
	token, e := app.Interactions.NewVisitor(ctx)
	if e != nil {
		t.Fatal(e)
	}
	visitor, e := app.Interactions.Actor(ctx, token)
	if e != nil {
		t.Fatal(e)
	}
	commentInput := map[string]any{"operationId": database.MustID(), "name": "合成访客", "email": "synthetic@example.invalid", "body": "Go 接管后新增的合成评论"}
	comment, repeated, e := app.Interactions.AddComment(ctx, seed.LegacyID, visitor, commentInput)
	if e != nil || repeated {
		t.Fatal(e, repeated)
	}
	again, repeated, e := app.Interactions.AddComment(ctx, seed.LegacyID, visitor, commentInput)
	if e != nil || !repeated || string(again) != string(comment) {
		t.Fatal("comment replay lost", e)
	}
	var receipt struct {
		ID string `json:"commentId"`
	}
	if e = json.Unmarshal(comment, &receipt); e != nil || receipt.ID == "" {
		t.Fatal(e)
	}
	// Seed an unresolved executor receipt solely to verify restore fencing.
	task := database.MustID()
	epoch := row(t, db, "SELECT epoch FROM go_execution_state WHERE id=1").String("epoch")
	execute(t, db, `INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,executor_digest,resource_revision,instance_id,epoch,attempt,fence,execution_key,state,created_at,updated_at) VALUES(?,'build','synthetic-input',?,?,?,'synthetic-instance',?,1,1,?,'unknown',?,?)`, task, strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), epoch, task, database.Now(), database.Now())
	execute(t, db, "INSERT INTO go_artifact_builds VALUES(?,?,?,?,?)", filepath.Join(c.HTTP.DataDir, "releases", seed.ReleaseID), cryptox.SHA256(seed.Original.Release.Bundle), seed.ReleaseID, task, database.Now())
	backup, e := app.Operations.CreateFullBackup(ctx, nil)
	if e != nil {
		t.Fatal("full backup failed", e)
	}
	archive := filepath.Join(c.HTTP.DataDir, "backups", backup["id"].(string)+".tar.gz")
	restored := filepath.Join(root, "restored")
	if _, e = app.Operations.RestoreFullBackup(ctx, archive, restored); e != nil {
		t.Fatal("isolated restore failed", e)
	}
	if _, e = app.Operations.RestoreFullBackup(ctx, archive, restored); e == nil {
		t.Fatal("restore overwrote existing destination")
	}
	copy, e := database.Open(filepath.Join(restored, "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer copy.Close()
	if !row(t, copy, "SELECT restore_locked FROM security_state WHERE id=1").Bool("restore_locked") {
		t.Fatal("restore security lock missing")
	}
	if row(t, copy, "SELECT count(*) n FROM sessions").Int("n") != 0 || row(t, copy, "SELECT count(*) n FROM session_security").Int("n") != 0 {
		t.Fatal("restored sessions still active")
	}
	if row(t, copy, "SELECT epoch FROM go_execution_state WHERE id=1").String("epoch") == epoch {
		t.Fatal("execution epoch reused")
	}
	restoredTask := row(t, copy, "SELECT state,acknowledged,error_code FROM go_executor_tasks WHERE id=?", task)
	if restoredTask.String("state") != "released" || !restoredTask.Bool("acknowledged") || restoredTask.String("error_code") != "RESTORE_EPOCH_CHANGED" {
		t.Fatal("old execution receipt not fenced", restoredTask)
	}
	if row(t, copy, "SELECT count(*) n FROM go_artifact_builds").Int("n") != 0 {
		t.Fatal("restored artifact work still linked")
	}
	if row(t, copy, "SELECT value FROM revisions WHERE content_id=? AND revision=1", seed.LegacyID).String("value") != seed.Original.Revisions[0].Value {
		t.Fatal("restore lost old revision")
	}
	if row(t, copy, "SELECT count(*) n FROM revisions WHERE content_id=?", seed.LegacyID).Int("n") != 3 || row(t, copy, "SELECT count(*) n FROM contents WHERE id=?", created.ID).Int("n") != 1 || row(t, copy, "SELECT count(*) n FROM comments WHERE id=?", receipt.ID).Int("n") != 1 {
		t.Fatal("restore lost Go additions")
	}
	if row(t, copy, "SELECT encrypted_secret FROM account_totp WHERE account_id=?", seed.AccountID).String("encrypted_secret") != seed.Original.TOTP.Encrypted {
		t.Fatal("restore lost TOTP ciphertext")
	}
	for _, path := range []string{seed.AssetPath, seed.FilePath} {
		_, digest, e := assets.DigestFile(filepath.Join(restored, "assets", filepath.FromSlash(path)))
		if e != nil || digest != seed.AssetSHA256 {
			t.Fatal("restore asset checksum mismatch", e)
		}
	}
	if e = themes.VerifySnapshot(ctx, copy, restored); e != nil {
		t.Fatal("restored themes invalid", e)
	}
	if row(t, db, "SELECT restore_locked FROM security_state WHERE id=1").Bool("restore_locked") || row(t, db, "SELECT epoch FROM go_execution_state WHERE id=1").String("epoch") != epoch {
		t.Fatal("isolated restore changed live source")
	}
	if row(t, db, "SELECT state FROM go_executor_tasks WHERE id=?", task).String("state") != "unknown" {
		t.Fatal("isolated restore changed live receipt")
	}
	result := map[string]any{"newContentId": created.ID, "commentId": receipt.ID, "oldRevisionBytesPreserved": true, "nodeSessionAccepted": true, "nodeTOTPDecrypted": true, "themePackagesVerified": true, "newRevision": updated.Revision, "commentReplayPreserved": true, "fullBackupSHA256": backup["sha256"], "fullBackupSize": backup["size"], "restoreSecurityLocked": true, "restoreSessionRevocation": true, "restoreEpochRotated": true, "restoreOldExecutorReleased": true, "restoreAssetSHA256": seed.AssetSHA256, "restoreRejectedExistingDestination": true, "sourceUnaffectedByRestore": true, "runtimeRecovery": backup["runtimeRecovery"]}
	_, archiveDigest, e := assets.DigestFile(archive)
	if e != nil {
		t.Fatal(e)
	}
	result["fullBackupSHA256"] = archiveDigest
	if e = copy.Close(); e != nil {
		t.Fatal(e)
	}
	if e = db.Close(); e != nil {
		t.Fatal(e)
	}
	encoded, e := json.MarshalIndent(result, "", "  ")
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(root, "go-result.json"), encoded, 0600); e != nil {
		t.Fatal(e)
	}
}

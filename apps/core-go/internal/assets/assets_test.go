package assets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type controlledExecutor struct {
	s     *Service
	kind  map[string]string
	scan  string
	calls map[string]int
	run   func(context.Context, string, string) (string, error)
}

func (e *controlledExecutor) Enqueue(ctx context.Context, kind, input string) (string, error) {
	return e.EnqueueLinked(ctx, kind, input, nil)
}
func (e *controlledExecutor) EnqueueLinked(ctx context.Context, kind, input string, link func(context.Context, string) error) (string, error) {
	id := database.MustID()
	target := filepath.Join(e.s.Root(), id+"-input")
	b, err := os.ReadFile(input)
	if err != nil {
		return "", err
	}
	if err = os.WriteFile(target, b, 0600); err != nil {
		return "", err
	}
	e.kind[id] = kind
	err = e.s.DB.Tx(ctx, func(ctx context.Context) error {
		_, err := e.s.DB.Exec(ctx, `INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,executor_digest,resource_revision,instance_id,epoch,attempt,fence,execution_key,state,created_at,updated_at) VALUES(?,?,?,'test','test','test','test','test',1,1,?,'queued',?,?)`, id, kind, target, id, database.Now(), database.Now())
		if err != nil {
			return err
		}
		if link != nil {
			return link(ctx, id)
		}
		return nil
	})
	return id, err
}
func (e *controlledExecutor) Await(ctx context.Context, id string) (string, error) {
	kind := e.kind[id]
	e.calls[kind]++
	input := filepath.Join(e.s.Root(), id+"-input")
	if e.run != nil {
		return e.run(ctx, kind, input)
	}
	var result any
	switch kind {
	case "inspect":
		result = protocol.InspectResult{MIME: "application/pdf", Ext: "pdf"}
	case "scan":
		result = protocol.ScanResult{State: e.scan, Version: "synthetic-test-signatures", Message: "受控扫描结果"}
	default:
		return "", fmt.Errorf("unexpected controlled executor %s", kind)
	}
	target := filepath.Join(e.s.Root(), id+"-output")
	return target, os.WriteFile(target, []byte(jsonText(result)), 0600)
}
func newAssetFixture(t *testing.T) (*Service, *security.Principal, *controlledExecutor) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if _, e = db.Exec(ctx, "INSERT INTO admins VALUES('owner','synthetic-unused')"); e != nil {
		t.Fatal(e)
	}
	auth, e := security.Register(http.NewServeMux(), db, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	p, e := auth.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	p.StepUpTime = database.Now()
	tokenHash := sha256.Sum256([]byte("asset-test-session"))
	p.TokenHash = hex.EncodeToString(tokenHash[:])
	if _, e = db.Exec(ctx, "INSERT INTO sessions VALUES(?,?,?,?)", p.TokenHash, p.Username, "csrf", time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO session_security VALUES(?,?,?,?,?,?,?,?)", p.TokenHash, "password", database.Now(), database.Now(), p.SecurityVersion, p.PermissionsVersion, "test", p.AccountID); e != nil {
		t.Fatal(e)
	}
	store := storage.New(db, auth, storage.Options{})
	policy, e := store.Create(ctx, p, map[string]any{"operationId": database.MustID(), "name": "本地", "driver": "local-bundle"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = store.Default(ctx, p, policy["id"].(string), map[string]any{"operationId": database.MustID(), "baseRevision": 1}); e != nil {
		t.Fatal(e)
	}
	ex := &controlledExecutor{kind: map[string]string{}, calls: map[string]int{}, scan: "clean"}
	s := New(db, auth, store, Options{Root: filepath.Join(root, "assets"), ImageProcessorVersion: "controlled-test-image", Executors: ex, Available: func(string) bool { return true }})
	ex.s = s
	return s, p, ex
}
func uploadPDF(t *testing.T, s *Service, p *security.Principal, data []byte) map[string]any {
	t.Helper()
	ctx := context.Background()
	op := database.MustID()
	h := sha256.Sum256(data)
	input := map[string]any{"operationId": op, "name": "test.pdf", "mime": "application/pdf", "size": len(data), "sha256": hex.EncodeToString(h[:])}
	receipt, e := s.CreateUpload(ctx, p, input)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReceivePart(ctx, p, op, 0, hex.EncodeToString(h[:]), io.NopCloser(bytes.NewReader(data))); e != nil {
		t.Fatal(e)
	}
	receipt, e = s.CompleteUpload(ctx, p, op)
	if e != nil {
		t.Fatal(e)
	}
	return receipt
}
func TestUploadDurabilityScanPolicyAndBundle(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	data := []byte("%PDF-1.7\nSynthetic upload bytes\n%%EOF\n")
	r := uploadPDF(t, s, p, data)
	job := r["jobId"].(string)
	if ok, e := s.RunJob(ctx, job); e != nil || !ok {
		t.Fatalf("worker %v %v", ok, e)
	}
	r, e := s.UploadReceipt(ctx, p, r["id"].(string))
	if e != nil || r["state"] != "ready" {
		t.Fatalf("receipt %v %v", r, e)
	}
	if ex.calls["scan"] != 0 || ex.calls["inspect"] != 1 {
		t.Fatalf("policy off calls %v", ex.calls)
	}
	source, e := s.Source(ctx, r["sourceId"].(string))
	if e != nil || source.String("scan_state") != "skipped-policy" {
		t.Fatalf("scan state %v %v", source, e)
	}
	again, e := s.CompleteUpload(ctx, p, r["id"].(string))
	if e != nil || again["sourceId"] != r["sourceId"] {
		t.Fatal("completion not idempotent", e)
	}
	manifest, e := s.MediaManifest(ctx)
	if e != nil || len(manifest["attachments"].([]any)) != 1 {
		t.Fatalf("manifest %v %v", manifest, e)
	}
	files, e := s.BackupFiles(ctx)
	if e != nil || len(files) != 2 {
		t.Fatalf("backup %v %v", files, e)
	}
	if e = s.VerifyBackupFiles(ctx, s.Root()); e != nil {
		t.Fatal(e)
	}
	ready, e := s.Get(ctx, p, source.String("id"))
	if e != nil {
		t.Fatal(e)
	}
	url := ready["url"].(string)
	if !strings.Contains(url, "/pdf/") {
		t.Fatal("pdf path", url)
	}
	token := "asset-test-session"
	mux := http.NewServeMux()
	s.RegisterStreams(mux, func(w http.ResponseWriter, e error) { http.Error(w, e.Error(), 409) })
	req := httptest.NewRequest("GET", url, nil)
	req.AddCookie(&http.Cookie{Name: "sedge_session", Value: token})
	req.Header.Set("Range", "bytes=0-4")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 206 || w.Body.String() != "%PDF-" {
		t.Fatalf("range %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Disposition") != `attachment; filename="document.pdf"` {
		t.Fatal("PDF disposition")
	}
	req = httptest.NewRequest("HEAD", url, nil)
	req.AddCookie(&http.Cookie{Name: "sedge_session", Value: token})
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatalf("HEAD %d", w.Code)
	}
	if e = os.WriteFile(files[1].Source, []byte("corrupt"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = s.VerifyBackupFiles(ctx, s.Root()); e == nil {
		t.Fatal("corrupted backup accepted")
	}
}
func TestMandatoryScanFrozenAndRejectedCannotBypass(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	policy, e := s.ScanPolicy(ctx)
	if e != nil {
		t.Fatal(e)
	}
	input := map[string]any{"operationId": database.MustID(), "baseRevision": policy.Revision, "enabled": true}
	on, e := s.SetScanPolicy(ctx, p, input)
	if e != nil {
		t.Fatal(e)
	}
	again, e := s.SetScanPolicy(ctx, p, input)
	if e != nil || again.Revision != on.Revision {
		t.Fatal("policy replay", e)
	}
	r := uploadPDF(t, s, p, []byte("%PDF-1.7\nblocked fixture\n%%EOF"))
	if _, e = s.SetScanPolicy(ctx, p, map[string]any{"operationId": database.MustID(), "baseRevision": on.Revision, "enabled": false}); e != nil {
		t.Fatal(e)
	}
	ex.scan = "rejected"
	if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	source, e := s.Source(ctx, r["sourceId"].(string))
	if e != nil || source.String("scan_state") != "rejected" || ex.calls["scan"] != 1 {
		t.Fatalf("mandatory frozen lost %v %v", source, e)
	}
	job, e := s.Job(ctx, p, r["jobId"].(string))
	if e != nil || job["state"] != "failed" {
		t.Fatalf("rejected job %v %v", job, e)
	}
	if _, e = s.RetryJob(ctx, p, r["jobId"].(string), false); e != nil {
		t.Fatal(e)
	}
	ex.scan = "clean"
	if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	job, e = s.Job(ctx, p, r["jobId"].(string))
	if e != nil || job["state"] != "failed" || ex.calls["scan"] != 1 {
		t.Fatal("ordinary retry cleared rejection", job, e)
	}
	setAttachmentPolicy(t, s, p, true)
	rescanned, e := s.Rescan(ctx, p, r["sourceId"].(string), scanInput(t, s, r["sourceId"].(string)))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.RunRescan(ctx, rescanned.(map[string]any)["id"].(string)); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RetryJob(ctx, p, r["jobId"].(string), false); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	job, e = s.Job(ctx, p, r["jobId"].(string))
	if e != nil || job["state"] != "ready" || ex.calls["scan"] != 2 {
		t.Fatalf("explicit owner rescan %v %v", job, e)
	}
	if _, e = s.DB.Exec(ctx, "DELETE FROM asset_scan_bindings WHERE entity_type='version'"); e != nil {
		t.Fatal(e)
	}
	historical, e := s.scanBinding(ctx, "version", job["versionId"].(string))
	if e != nil || !historical.Enabled {
		t.Fatal("historical scan bypass", e)
	}
}
func TestUploadCancellationAndSymlinkBoundary(t *testing.T) {
	s, p, _ := newAssetFixture(t)
	ctx := context.Background()
	data := []byte("%PDF-1.7\noriginal\n%%EOF")
	h := sha256.Sum256(data)
	op := database.MustID()
	input := map[string]any{"operationId": op, "name": "test.pdf", "mime": "application/pdf", "size": len(data), "sha256": hex.EncodeToString(h[:])}
	if _, e := s.CreateUpload(ctx, p, input); e != nil {
		t.Fatal(e)
	}
	input["name"] = "changed.pdf"
	if _, e := s.CreateUpload(ctx, p, input); e == nil {
		t.Fatal("conflicting operation accepted")
	}
	if _, e := s.ReceivePart(ctx, p, op, 0, strings.Repeat("0", 64), io.NopCloser(bytes.NewReader(data))); e == nil {
		t.Fatal("bad part hash accepted")
	}
	if _, e := s.CancelUpload(ctx, p, op); e != nil {
		t.Fatal(e)
	}
	if e := s.CleanupUploads(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e := s.ReceivePart(ctx, p, op, 0, hex.EncodeToString(h[:]), io.NopCloser(bytes.NewReader(data))); e == nil {
		t.Fatal("cancelled upload revived")
	}
	if e := os.MkdirAll(s.Root(), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(t.TempDir(), filepath.Join(s.Root(), "versions")); e != nil {
		t.Fatal(e)
	}
	if _, e := s.path("versions/" + database.MustID() + "/file.png"); e == nil {
		t.Fatal("symlink accepted")
	}
}

type actionReader struct {
	io.Reader
	act  func()
	done bool
}

func (r *actionReader) Read(b []byte) (int, error) {
	if !r.done {
		r.done = true
		r.act()
	}
	return r.Reader.Read(b)
}
func (r *actionReader) Close() error { return nil }
func TestPartRevocationAndRestoreStopsPendingWork(t *testing.T) {
	s, p, _ := newAssetFixture(t)
	ctx := context.Background()
	data := []byte("%PDF-1.7\nslow body\n%%EOF")
	sum := sha256.Sum256(data)
	op := database.MustID()
	input := map[string]any{"operationId": op, "name": "test.pdf", "mime": "application/pdf", "size": len(data), "sha256": hex.EncodeToString(sum[:])}
	if _, e := s.CreateUpload(ctx, p, input); e != nil {
		t.Fatal(e)
	}
	body := &actionReader{Reader: bytes.NewReader(data), act: func() {
		if _, e := s.DB.Exec(ctx, "UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?", p.AccountID); e != nil {
			t.Fatal(e)
		}
	}}
	if _, e := s.ReceivePart(ctx, p, op, 0, hex.EncodeToString(sum[:]), body); e == nil {
		t.Fatal("permission change during body accepted")
	}
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM asset_parts WHERE upload_id=?", op)
	if e != nil || row.Int("n") != 0 {
		t.Fatal("revoked part committed", e)
	}
	if e = s.ResetAfterRestore(ctx); e != nil {
		t.Fatal(e)
	}
	row, e = s.DB.One(ctx, "SELECT state FROM asset_uploads WHERE id=?", op)
	if e != nil || row.String("state") != "cancelled" {
		t.Fatal("restore pending work", e)
	}
}
func TestTransferSharingAndFrozenMediaReferences(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	r := uploadPDF(t, s, p, []byte("%PDF-1.7\ntransfer\n%%EOF"))
	if _, e := s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	source := r["sourceId"].(string)
	job, e := s.Job(ctx, p, r["jobId"].(string))
	if e != nil {
		t.Fatal(e)
	}
	policy, e := s.Storage.Create(ctx, p, map[string]any{"operationId": database.MustID(), "name": "另一个随站存储", "driver": "local-bundle"})
	if e != nil {
		t.Fatal(e)
	}
	input := map[string]any{"operationId": database.MustID(), "storagePolicyId": policy["id"]}
	result, e := s.TransferVersion(ctx, p, source, job["versionId"].(string), input)
	if e != nil {
		t.Fatal(e)
	}
	transfer := result.(map[string]any)
	if _, e = s.RunJob(ctx, transfer["id"].(string)); e != nil {
		t.Fatal(e)
	}
	transferred, e := s.Job(ctx, p, transfer["id"].(string))
	if e != nil || transferred["state"] != "ready" || ex.calls["inspect"] != 1 {
		t.Fatalf("transfer %v %v %v", transferred, e, ex.calls)
	}
	again, e := s.TransferVersion(ctx, p, source, job["versionId"].(string), input)
	if e != nil || again.(map[string]any)["id"] != transfer["id"] {
		t.Fatal("transfer replay", e)
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO admins VALUES('author','synthetic-unused')"); e != nil {
		t.Fatal(e)
	}
	if e = s.Security.EnsureAccounts(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE account_profiles SET role='author' WHERE account_id=(SELECT id FROM account_ids WHERE username='author')"); e != nil {
		t.Fatal(e)
	}
	author, e := s.Security.ResolveActor(ctx, "author")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Get(ctx, author, source); e == nil {
		t.Fatal("private asset visible to author")
	}
	src, e := s.Source(ctx, source)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Share(ctx, p, source, map[string]any{"baseRevision": src.Int("revision"), "shared": true}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Get(ctx, author, source); e != nil {
		t.Fatal("shared asset unreadable", e)
	}
	if _, e = s.Patch(ctx, author, source, map[string]any{"baseRevision": src.Int("revision") + 1, "alt": "other"}); e == nil {
		t.Fatal("shared read grants edit")
	}
	original, e := s.DB.One(ctx, "SELECT url FROM asset_files WHERE version_id=? AND role='original'", job["versionId"])
	if e != nil {
		t.Fatal(e)
	}
	s.options.BodyMediaReferences = func(ctx context.Context, format, body string) ([]string, error) {
		if body != "body only" || format != "markdown" {
			t.Fatal("body parser input")
		}
		return []string{original.String("url")}, nil
	}
	bundle := cryptox.OrderedObject{{Name: "contents", Value: []any{cryptox.OrderedObject{{Name: "body", Value: "body only"}, {Name: "format", Value: "markdown"}}}}, {Name: "settings", Value: cryptox.OrderedObject{{Name: "siteUrl", Value: "https://site.example"}}}}
	frozen, e := s.FreezeBundleMedia(ctx, bundle)
	if e != nil {
		t.Fatal(e)
	}
	local := contracts.Get(frozen, "localAssets").([]any)
	if len(local) != 1 {
		t.Fatalf("bundle included unrelated versions: %v", local)
	}
	if _, e = cryptox.EncodeLegacyJSON(frozen); e != nil {
		t.Fatal("bundle ordered JSON", e)
	}
}

func TestLegacyImageUnknownReplayPreservesBytesAndURLs(t *testing.T) {
	s, p, _ := newAssetFixture(t)
	ctx := context.Background()
	data := storage.ProbeBytes()
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	config := storage.Config{Bucket: "fixture", Endpoint: "oss.example", PublicBaseURL: "https://media.example", Prefix: "posts", CredentialRef: "env:legacy-oss"}
	identity := storage.Identity("oss", config)
	if _, e := s.DB.Exec(ctx, "INSERT INTO storage_policies VALUES('legacy-oss','原存储','oss',1,1,'[\"owner\",\"admin\",\"editor\",\"author\"]','[\"image\"]')"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.DB.Exec(ctx, "INSERT INTO storage_policy_revisions VALUES('legacy-oss',1,?,?,?)", jsonText(config), identity, s.now()); e != nil {
		t.Fatal(e)
	}
	storageID, e := cryptox.LegacyJSONHash([]any{config.Bucket, config.Endpoint, config.Prefix, config.PublicBaseURL})
	if e != nil {
		t.Fatal(e)
	}
	op, mediaID := database.MustID(), database.MustID()
	key := "posts/2025-02/" + mediaID + ".png"
	original := "https://media.example/" + key
	url := original + "!webp"
	if _, e = s.DB.Exec(ctx, `INSERT INTO media_upload_operations(operation_id,account_id,media_id,sha256,size,mime,name,alt,group_name,object_key,url,original_url,storage_id,state,created_at,updated_at) VALUES(?,?,?,?,?,'image/png','original.png','旧说明','旧分组',?,?,?,?,'unknown',?,?)`, op, p.AccountID, mediaID, digest, len(data), key, url, original, storageID, s.now(), s.now()); e != nil {
		t.Fatal(e)
	}
	attempts := 0
	s.options.DeliverObject = func(ctx context.Context, r DeliveryRequest, save func(json.RawMessage) error) (DeliveryResult, error) {
		attempts++
		if !r.Legacy || r.AssetJobID != op || r.FileID != mediaID || r.ObjectKey != key || r.Expected.Owner != mediaID || r.URL != original {
			t.Fatal("legacy delivery binding changed")
		}
		body, e := os.ReadFile(r.SourcePath)
		if e != nil || !bytes.Equal(body, data) {
			t.Fatal("legacy bytes changed", e)
		}
		if attempts == 1 {
			return DeliveryResult{}, fmt.Errorf("synthetic interrupted transport")
		}
		return DeliveryResult{Verified: true}, nil
	}
	if _, e = s.replayLegacyImage(ctx, p, op, bytes.NewReader(data), int64(len(data)), digest); e == nil {
		t.Fatal("unknown response reported success")
	}
	receipt, e := s.ImageUploadReceipt(ctx, p, op)
	if e != nil || receipt["state"] != "unknown" {
		t.Fatal("unknown receipt lost", e)
	}
	media, e := s.replayLegacyImage(ctx, p, op, bytes.NewReader(data), int64(len(data)), digest)
	if e != nil {
		t.Fatal(e)
	}
	if media["id"] != mediaID || media["url"] != url || media["originalUrl"] != original || media["alt"] != "旧说明" {
		t.Fatalf("legacy media changed %v", media)
	}
	if _, e = s.replayLegacyImage(ctx, p, op, bytes.NewReader(data), int64(len(data)), digest); e != nil || attempts != 2 {
		t.Fatal("successful legacy replay wrote again", e)
	}
	if _, e = s.replayLegacyImage(ctx, p, op, bytes.NewReader(data), int64(len(data)), strings.Repeat("f", 64)); e == nil {
		t.Fatal("wrong legacy digest accepted")
	}
}

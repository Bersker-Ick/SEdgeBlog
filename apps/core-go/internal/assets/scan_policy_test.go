package assets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func setAttachmentPolicy(t *testing.T, s *Service, p *security.Principal, enabled bool) ScanPolicy {
	t.Helper()
	current, e := s.ScanPolicy(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	policy, e := s.SetScanPolicy(context.Background(), p, map[string]any{"operationId": database.MustID(), "baseRevision": current.Revision, "enabled": enabled})
	if e != nil {
		t.Fatal(e)
	}
	return policy
}
func scanInput(t *testing.T, s *Service, id string) map[string]any {
	t.Helper()
	source, e := s.Source(context.Background(), id)
	if e != nil {
		t.Fatal(e)
	}
	policy, e := s.ScanPolicy(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	return map[string]any{"operationId": database.MustID(), "baseRevision": source.Int("revision"), "basePolicyRevision": policy.Revision}
}
func scanOutput(t *testing.T, s *Service, value any) string {
	t.Helper()
	path := filepath.Join(s.Root(), database.MustID()+"-scan.json")
	if e := os.WriteFile(path, []byte(jsonText(value)), 0600); e != nil {
		t.Fatal(e)
	}
	return path
}
func TestPolicyUpgradeBeforeCompletionAndDuringInspection(t *testing.T) {
	for _, duringInspection := range []bool{false, true} {
		t.Run(map[bool]string{false: "upload acceptance", true: "inspection in flight"}[duringInspection], func(t *testing.T) {
			s, p, ex := newAssetFixture(t)
			ctx := context.Background()
			body := []byte("%PDF-1.7\npolicy race\n%%EOF")
			sum := sha256.Sum256(body)
			op := database.MustID()
			if _, e := s.CreateUpload(ctx, p, map[string]any{"operationId": op, "name": "race.pdf", "mime": "application/pdf", "size": len(body), "sha256": hex.EncodeToString(sum[:])}); e != nil {
				t.Fatal(e)
			}
			if _, e := s.ReceivePart(ctx, p, op, 0, hex.EncodeToString(sum[:]), io.NopCloser(bytes.NewReader(body))); e != nil {
				t.Fatal(e)
			}
			if !duringInspection {
				setAttachmentPolicy(t, s, p, true)
				setAttachmentPolicy(t, s, p, false)
			}
			r, e := s.CompleteUpload(ctx, p, op)
			if e != nil {
				t.Fatal(e)
			}
			if duringInspection {
				ex.run = func(ctx context.Context, kind, input string) (string, error) {
					if kind == "inspect" {
						setAttachmentPolicy(t, s, p, true)
						return scanOutput(t, s, protocol.InspectResult{MIME: "application/pdf", Ext: "pdf"}), nil
					}
					return scanOutput(t, s, protocol.ScanResult{State: "clean", Version: "controlled-policy-race"}), nil
				}
			}
			if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
				t.Fatal(e)
			}
			job, e := s.Job(ctx, p, r["jobId"].(string))
			if e != nil || job["state"] != "ready" || ex.calls["scan"] != 1 {
				t.Fatalf("upgraded file bypassed scan: %v %v calls=%v", job, e, ex.calls)
			}
			binding, e := s.scanBinding(ctx, "version", job["versionId"].(string))
			if e != nil || binding.Enabled {
				t.Fatal("original upload binding was rewritten", e)
			}
		})
	}
}
func TestPolicyUpgradeAtFinalDeliveryTransaction(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	t.Setenv("OSS_ACCESS_KEY_ID", "synthetic-key")
	t.Setenv("OSS_ACCESS_KEY_SECRET", "synthetic-secret")
	policy, e := s.Storage.Create(ctx, p, map[string]any{"operationId": database.MustID(), "name": "受控交付边界", "driver": "oss", "config": map[string]any{"bucket": "fixture", "endpoint": "https://oss.example", "publicBaseUrl": "https://media.example", "prefix": "assets", "credentialRef": "env:legacy-oss"}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Storage.Default(ctx, p, policy["id"].(string), map[string]any{"operationId": database.MustID(), "baseRevision": 1}); e != nil {
		t.Fatal(e)
	}
	r := uploadPDF(t, s, p, []byte("%PDF-1.7\nfinal transaction race\n%%EOF"))
	changed := false
	s.options.DeliverObject = func(ctx context.Context, r DeliveryRequest, save func(json.RawMessage) error) (DeliveryResult, error) {
		if !changed {
			changed = true
			setAttachmentPolicy(t, s, p, true)
		}
		return DeliveryResult{Verified: true}, nil
	}
	if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	job, e := s.Job(ctx, p, r["jobId"].(string))
	if e != nil || job["state"] != "processing" {
		t.Fatalf("unchecked file became ready: %v %v", job, e)
	}
	if ex.calls["scan"] != 0 {
		t.Fatal("race did not occur after file processing")
	}
	if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	job, e = s.Job(ctx, p, r["jobId"].(string))
	if e != nil || job["state"] != "ready" || ex.calls["scan"] != 1 {
		t.Fatalf("recovery did not scan: %v %v %v", job, e, ex.calls)
	}
}
func TestUnavailableWaitRequiresOwnerPolicyRetry(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	r := uploadPDF(t, s, p, []byte("%PDF-1.7\nwaiting\n%%EOF"))
	setAttachmentPolicy(t, s, p, true)
	s.options.Available = func(kind string) bool { return kind != "scan" }
	if _, e := s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	job, e := s.Job(ctx, p, r["jobId"].(string))
	if e != nil || job["state"] != "scanning" {
		t.Fatalf("missing scanner passed %v %v", job, e)
	}
	setAttachmentPolicy(t, s, p, false)
	if _, e = s.RetryJob(ctx, p, r["jobId"].(string), false); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	job, e = s.Job(ctx, p, r["jobId"].(string))
	if e != nil || job["state"] != "scanning" {
		t.Fatal("ordinary retry bypassed remembered requirement", job, e)
	}
	input := scanInput(t, s, r["sourceId"].(string))
	stale := cloneMap(input)
	stale["basePolicyRevision"] = 1
	if _, e = s.RetryScanPolicy(ctx, p, r["jobId"].(string), stale); e == nil {
		t.Fatal("stale policy CAS accepted")
	}
	if _, e = s.DB.Exec(ctx, "UPDATE session_security SET step_up_time='2000-01-01T00:00:00.000Z' WHERE token_hash=?", p.TokenHash); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RetryScanPolicy(ctx, p, r["jobId"].(string), input); e == nil {
		t.Fatal("owner retry without fresh stepup")
	}
	if _, e = s.DB.Exec(ctx, "UPDATE session_security SET step_up_time=? WHERE token_hash=?", database.Now(), p.TokenHash); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RetryScanPolicy(ctx, p, r["jobId"].(string), input); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RetryScanPolicy(ctx, p, r["jobId"].(string), input); e != nil {
		t.Fatal("owner retry replay", e)
	}
	if _, e = s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	job, e = s.Job(ctx, p, r["jobId"].(string))
	source, _ := s.Source(ctx, r["sourceId"].(string))
	if e != nil || job["state"] != "ready" || source.String("scan_state") != "skipped-policy" || ex.calls["scan"] != 0 {
		t.Fatalf("explicit retry result %v %v %v", job, source, e)
	}
}
func TestRescanPreservesVersionsAndBlocksRejectedDelivery(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	r := uploadPDF(t, s, p, []byte("%PDF-1.7\nhistorical\n%%EOF"))
	id := r["sourceId"].(string)
	if _, e := s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	asset, e := s.Get(ctx, p, id)
	if e != nil {
		t.Fatal(e)
	}
	assetURL := asset["url"].(string)
	s.options.BodyMediaReferences = func(context.Context, string, string) ([]string, error) { return []string{assetURL}, nil }
	bundle := cryptox.OrderedObject{{Name: "settings", Value: cryptox.OrderedObject{{Name: "siteUrl", Value: "https://site.example"}}}, {Name: "contents", Value: []any{cryptox.OrderedObject{{Name: "body", Value: "[附件](" + assetURL + ")"}, {Name: "format", Value: "markdown"}}}}}
	frozen, e := s.FreezeBundleMedia(ctx, bundle)
	if e != nil {
		t.Fatal(e)
	}
	setAttachmentPolicy(t, s, p, true)
	input := scanInput(t, s, id)
	out, e := s.Rescan(ctx, p, id, input)
	if e != nil {
		t.Fatal(e)
	}
	jobID := out.(map[string]any)["id"].(string)
	listed, e := s.Get(ctx, p, id)
	if e != nil || listed["rescanJobId"] != jobID {
		t.Fatal("owner cannot recover latest rescan", listed, e)
	}
	again, e := s.Rescan(ctx, p, id, input)
	if e != nil || again.(map[string]any)["id"] != jobID {
		t.Fatal("rescan idempotency", e)
	}
	if _, e = s.Rescan(ctx, p, id, scanInput(t, s, id)); e == nil {
		t.Fatal("concurrent rescan accepted")
	}
	ex.scan = "rejected"
	if _, e = s.RunRescan(ctx, jobID); e != nil {
		t.Fatal(e)
	}
	result, e := s.RescanJob(ctx, p, jobID)
	if e != nil || result["state"] != "rejected" {
		t.Fatal("rescan rejected receipt", result, e)
	}
	v, e := s.DB.One(ctx, "SELECT state FROM asset_versions WHERE source_id=?", id)
	if e != nil || v.String("state") != "ready" {
		t.Fatal("rescan rewrote published version", e)
	}
	manifest, e := s.MediaManifest(ctx)
	if e != nil || len(manifest["attachments"].([]any)) != 0 {
		t.Fatal("rejected attachment advertised", manifest, e)
	}
	if _, e = s.FreezeBundleMedia(ctx, bundle); e == nil {
		t.Fatal("rejected attachment entered new bundle")
	}
	if e = s.CheckBundleScan(ctx, frozen); e == nil {
		t.Fatal("old frozen release bypassed rejection")
	}
	if _, _, _, e = s.SourceDownload(ctx, p, id); e == nil {
		t.Fatal("rejected raw source downloadable")
	}
	mux := http.NewServeMux()
	s.RegisterStreams(mux, func(w http.ResponseWriter, e error) { http.Error(w, e.Error(), 422) })
	for _, method := range []string{"GET", "HEAD"} {
		request := httptest.NewRequest(method, assetURL, nil)
		request.AddCookie(&http.Cookie{Name: "sedge_session", Value: "asset-test-session"})
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != 422 {
			t.Fatal("rejected local bytes served", method, response.Code)
		}
	}
	setAttachmentPolicy(t, s, p, false)
	if _, e = s.RetryScanPolicy(ctx, p, r["jobId"].(string), scanInput(t, s, id)); e == nil {
		t.Fatal("policy disable released rejected source")
	}
}
func TestRescanUnavailableCASAndRestore(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	r := uploadPDF(t, s, p, []byte("%PDF-1.7\nrescan guards\n%%EOF"))
	id := r["sourceId"].(string)
	if _, e := s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	setAttachmentPolicy(t, s, p, true)
	out, e := s.Rescan(ctx, p, id, scanInput(t, s, id))
	if e != nil {
		t.Fatal(e)
	}
	jobID := out.(map[string]any)["id"].(string)
	ex.scan = "unavailable"
	if _, e = s.RunRescan(ctx, jobID); e != nil {
		t.Fatal(e)
	}
	source, _ := s.Source(ctx, id)
	if source.String("scan_state") != "skipped-policy" {
		t.Fatal("unavailable rescan rewrote historical receipt")
	}
	out, e = s.Rescan(ctx, p, id, scanInput(t, s, id))
	if e != nil {
		t.Fatal(e)
	}
	jobID = out.(map[string]any)["id"].(string)
	ex.run = func(ctx context.Context, kind, input string) (string, error) {
		if _, e := s.DB.Exec(ctx, "UPDATE asset_sources SET revision=revision+1 WHERE id=?", id); e != nil {
			t.Fatal(e)
		}
		return scanOutput(t, s, protocol.ScanResult{State: "clean", Version: "controlled-revision-race"}), nil
	}
	if _, e = s.RunRescan(ctx, jobID); e != nil {
		t.Fatal(e)
	}
	result, e := s.RescanJob(ctx, p, jobID)
	if e != nil || result["state"] != "failed" {
		t.Fatal("source CAS race accepted", result, e)
	}
	out, e = s.Rescan(ctx, p, id, scanInput(t, s, id))
	if e != nil {
		t.Fatal(e)
	}
	jobID = out.(map[string]any)["id"].(string)
	if e = s.ResetAfterRestore(ctx); e != nil {
		t.Fatal(e)
	}
	result, e = s.RescanJob(ctx, p, jobID)
	if e != nil || result["state"] != "cancelled" {
		t.Fatal("restored rescan restarted", result, e)
	}
	if worked, e := s.RunRescan(ctx, jobID); e != nil || worked {
		t.Fatal("cancelled rescan executed", worked, e)
	}
}

func TestRescanCancellationResumesDurableExecution(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	r := uploadPDF(t, s, p, []byte("%PDF-1.7\nrescan shutdown\n%%EOF"))
	id := r["sourceId"].(string)
	if _, e := s.RunJob(ctx, r["jobId"].(string)); e != nil {
		t.Fatal(e)
	}
	setAttachmentPolicy(t, s, p, true)
	out, e := s.Rescan(ctx, p, id, scanInput(t, s, id))
	if e != nil {
		t.Fatal(e)
	}
	jobID := out.(map[string]any)["id"].(string)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ex.run = func(ctx context.Context, kind, input string) (string, error) {
		cancel()
		return "", ctx.Err()
	}
	if worked, e := s.RunRescan(runCtx, jobID); (e != nil && !errors.Is(e, context.Canceled)) || !worked {
		t.Fatal("cancelled worker", worked, e)
	}
	row, e := s.DB.One(ctx, "SELECT state,lease_owner,lease_until FROM asset_rescan_jobs WHERE id=?", jobID)
	if e != nil || row.String("state") != "queued" || row["lease_owner"] != nil || row["lease_until"] != nil {
		t.Fatal("shutdown lost queued scan", row, e)
	}
	source, e := s.Source(ctx, id)
	if e != nil || source.String("scan_state") != "skipped-policy" {
		t.Fatal("shutdown rewrote source receipt", source, e)
	}
	ex.run = nil
	if worked, e := s.RunRescan(ctx, jobID); e != nil || !worked {
		t.Fatal("resumed worker", worked, e)
	}
	result, e := s.RescanJob(ctx, p, jobID)
	if e != nil || result["state"] != "clean" {
		t.Fatal("resumed scan result", result, e)
	}
	count, e := s.DB.One(ctx, "SELECT COUNT(*) AS n FROM asset_executor_jobs WHERE asset_job_id=? AND stage='scan'", jobID)
	if e != nil || count.Int("n") != 1 {
		t.Fatal("resumed scan duplicated execution", count, e)
	}
}

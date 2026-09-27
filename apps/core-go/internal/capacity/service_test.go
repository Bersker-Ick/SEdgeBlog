package capacity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func fixture(t *testing.T) (*Service, *security.Principal, string, string, []providers.Target) {
	t.Helper()
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if _, e = db.Exec(ctx, "INSERT INTO admins VALUES('owner','synthetic-disabled-password')"); e != nil {
		t.Fatal(e)
	}
	sec, e := security.Register(http.NewServeMux(), db, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	actor, e := sec.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	id := database.MustID()
	dir := filepath.Join(t.TempDir(), "artifact")
	if e = os.MkdirAll(filepath.Join(dir, "_media", "v"), 0700); e != nil {
		t.Fatal(e)
	}
	for name, body := range map[string]string{"index.html": "<h1>hello</h1>", "release.json": `{"releaseId":"` + id + `"}`, "_media/v/movie.mp4": "synthetic-media"} {
		if e = os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	files, e := build.Inventory(dir)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := build.FilesJSON(files)
	if e != nil {
		t.Fatal(e)
	}
	hash := sha256.Sum256(raw)
	manifest := build.Manifest{SchemaVersion: 1, ReleaseID: id, Generation: 1, BundleSHA256: strings.Repeat("a", 64), Files: files, SHA256: hex.EncodeToString(hash[:])}
	raw, _ = json.Marshal(manifest)
	if e = os.WriteFile(dir+".manifest.json", raw, 0600); e != nil {
		t.Fatal(e)
	}
	targets := []providers.Target{{ID: "cf", Provider: "cloudflare-pages", ProjectName: "site", AccountID: strings.Repeat("a", 32), Environment: "preview"}, {ID: "eo", Provider: "edgeone", ProjectName: "site", ProjectID: "project", Environment: "preview"}}
	if _, e = db.Exec(ctx, "INSERT INTO releases(id,generation,bundle,created_at,state,artifact_dir,targets) VALUES(?,1,?,?,'built',?,?)", id, `{"contents":[]}`, database.Now(), dir, `["cf","eo"]`); e != nil {
		t.Fatal(e)
	}
	for _, target := range targets {
		if _, e = db.Exec(ctx, "INSERT INTO deployments(id,release_id,target,generation) VALUES(?,?,?,1)", database.MustID(), id, target.ID); e != nil {
			t.Fatal(e)
		}
	}
	pub := &publishing.Service{DB: db, Security: sec}
	grant, e := pub.CreatePublicationGrant(ctx, actor, []publishing.Selection{}, []string{"cf", "eo"}, "", nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO release_review_links VALUES(?,?)", id, grant); e != nil {
		t.Fatal(e)
	}
	s := &Service{DB: db, Security: sec, Targets: func(context.Context) ([]providers.Target, error) { return targets, nil }, AvailableDisk: func() (int64, error) { return 1 << 40, nil }}
	return s, actor, id, dir, targets
}
func code(t *testing.T, e error, want string) {
	t.Helper()
	var v interface{ ErrorCode() string }
	if !errors.As(e, &v) || v.ErrorCode() != want {
		t.Fatalf("want %s got %v", want, e)
	}
}
func acknowledgeInput(op string, values ...string) map[string]any {
	a := []any{}
	for _, v := range values {
		a = append(a, v)
	}
	return map[string]any{"operationId": op, "fingerprints": a}
}
func TestAllTargetWarningsMustBeAcknowledgedAndRevocationInvalidates(t *testing.T) {
	s, p, id, _, _ := fixture(t)
	ctx := context.Background()
	page, e := s.Ensure(ctx, id, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	if page.Allowed || len(page.Reports) != 2 {
		t.Fatalf("gate %+v", page)
	}
	for _, r := range page.Reports {
		if !r.NeedsAcknowledgement {
			t.Fatal("expected both target warnings")
		}
	}
	op := database.MustID()
	_, e = s.Acknowledge(ctx, p, id, acknowledgeInput(op, page.Reports[0].Fingerprint))
	code(t, e, "CAPACITY_CHANGED")
	row, _ := s.DB.One(ctx, "SELECT count(*) n FROM release_capacity_acknowledgements")
	if row.Int("n") != 0 {
		t.Fatal("partial acknowledgement committed")
	}
	input := acknowledgeInput(op, page.Reports[0].Fingerprint, page.Reports[1].Fingerprint)
	page, e = s.Acknowledge(ctx, p, id, input)
	if e != nil || !page.Allowed || len(page.Acknowledged) != 2 {
		t.Fatalf("ack %+v %v", page, e)
	}
	if _, e = s.Acknowledge(ctx, p, id, input); e != nil {
		t.Fatal(e)
	}
	row, _ = s.DB.One(ctx, "SELECT count(*) n FROM audit WHERE action='release.capacity.acknowledge'")
	if row.Int("n") != 1 {
		t.Fatal("replay duplicated audit")
	}
	_, e = s.Acknowledge(ctx, p, id, acknowledgeInput(op, strings.Repeat("b", 64)))
	code(t, e, "OPERATION_CONFLICT")
	if _, e = s.DB.Exec(ctx, "UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?", p.AccountID); e != nil {
		t.Fatal(e)
	}
	page, e = s.Page(ctx, id, nil)
	if e != nil || len(page.Acknowledged) != 0 {
		t.Fatalf("revoked confirmation still valid %+v %v", page, e)
	}
	page, e = s.Ensure(ctx, id, false, nil)
	if e != nil || page.Allowed {
		t.Fatalf("revoked allowed %+v %v", page, e)
	}
	fresh, e := s.Security.ResolveActor(ctx, p.Username)
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.Acknowledge(ctx, fresh, id, input)
	code(t, e, "PUBLISH_RECONFIRM")
}
func TestMissingTargetAndChangedIdentityBlockWholeRelease(t *testing.T) {
	s, _, id, _, targets := fixture(t)
	ctx := context.Background()
	s.Targets = func(context.Context) ([]providers.Target, error) { return targets[:1], nil }
	page, e := s.Ensure(ctx, id, true, nil)
	if e != nil || page.Allowed {
		t.Fatalf("missing target %+v %v", page, e)
	}
	row, _ := s.DB.One(ctx, "SELECT count(*) n FROM deployments WHERE release_id=? AND state='blocked'", id)
	if row.Int("n") != 2 {
		t.Fatal("one target left uploadable")
	}
	missing := false
	for _, r := range page.Reports {
		missing = missing || r.Provider == "unknown"
	}
	if !missing {
		t.Fatal("missing target absent from reports")
	}
	s.Targets = func(context.Context) ([]providers.Target, error) { return targets, nil }
	before, e := s.Ensure(ctx, id, true, nil)
	if e != nil {
		t.Fatal(e)
	}
	targets[0].Branch = "different"
	after, e := s.Ensure(ctx, id, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	if before.Reports[0].Fingerprint == after.Reports[0].Fingerprint {
		t.Fatal("changed target reused fingerprint")
	}
}
func TestAcknowledgementRehashesAndCapacityDoesNotUnblockAuthorization(t *testing.T) {
	s, p, id, dir, _ := fixture(t)
	ctx := context.Background()
	page, e := s.Ensure(ctx, id, true, nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='permission revoked' WHERE target='cf'"); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "index.html"), []byte("tampered"), 0600); e != nil {
		t.Fatal(e)
	}
	_, e = s.Acknowledge(ctx, p, id, acknowledgeInput(database.MustID(), page.Reports[0].Fingerprint, page.Reports[1].Fingerprint))
	if e == nil {
		t.Fatal("tampered artifact acknowledged")
	}
	if e = s.Failure(ctx, id, e); e != nil {
		t.Fatal(e)
	}
	row, _ := s.DB.One(ctx, "SELECT error FROM deployments WHERE target='cf'")
	if row.String("error") != "permission revoked" {
		t.Fatal("authorization block overwritten")
	}
}
func TestArtifactCheckRechecksReleaseAndOwnershipBeforeCommit(t *testing.T) {
	s, _, id, _, _ := fixture(t)
	ctx := context.Background()
	s.AvailableDisk = func() (int64, error) {
		_, e := s.DB.Exec(ctx, "UPDATE releases SET revoked=1 WHERE id=?", id)
		return 1 << 40, e
	}
	_, e := s.Ensure(ctx, id, true, nil)
	code(t, e, "CAPACITY_CHANGED")
	row, _ := s.DB.One(ctx, "SELECT count(*) n FROM deployment_preflights")
	if row.Int("n") != 0 {
		t.Fatal("revoked report committed")
	}
	_, _ = s.DB.Exec(ctx, "UPDATE releases SET revoked=0 WHERE id=?", id)
	s.AvailableDisk = func() (int64, error) { return 1 << 40, nil }
	page, e := s.Ensure(ctx, id, true, func() bool { return false })
	if e != nil || page.Allowed {
		t.Fatalf("ownership result %+v %v", page, e)
	}
	row, _ = s.DB.One(ctx, "SELECT count(*) n FROM deployment_preflights")
	if row.Int("n") != 0 {
		t.Fatal("lost owner report committed")
	}
}
func TestInputPreflightBlocksOnlyActualOversizedBundledAssets(t *testing.T) {
	_, _, _, _, targets := fixture(t)
	asset := Object{field("path", "/_media/version/file.mp4"), field("versionId", "version"), field("fileId", "file"), field("mime", "video/mp4"), field("sha256", strings.Repeat("a", 64)), field("size", 30*1024*1024)}
	bundle := Object{field("localAssets", []any{asset})}
	reports, e := PreflightBundle(bundle, targets)
	if e != nil || len(reports) != 2 || !reports[0].Blocked || reports[0].Stage != "input" {
		t.Fatalf("input %v %v", reports, e)
	}
	small := append(Object{}, asset...)
	for i := range small {
		if small[i].Name == "size" {
			small[i] = cryptox.Field{Name: "size", Value: 100}
		}
	}
	reports, e = PreflightBundle(Object{field("localAssets", []any{small})}, targets)
	if e != nil || len(reports) != 0 {
		t.Fatalf("nonblocked input emitted %v %v", reports, e)
	}
}

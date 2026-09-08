package diagnostics

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func fixture(t *testing.T) (*Service, *security.Principal) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "diagnostic.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if _, err = db.Exec(ctx, "INSERT INTO admins VALUES('owner','synthetic-unused')"); err != nil {
		t.Fatal(err)
	}
	sec, err := security.Register(http.NewServeMux(), db, security.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := sec.ResolveActor(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	return &Service{DB: db, Security: sec}, p
}
func exec(t *testing.T, s *Service, query string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}
func TestUnknownDeploymentIsObservedAndNeverRetry(t *testing.T) {
	s, p := fixture(t)
	ctx := context.Background()
	exec(t, s, "INSERT INTO releases(id,generation,bundle,created_at,state,targets,error) VALUES('release',1,'secret-json',?,'failed','[]','Bearer synthetic-secret')", database.Now())
	exec(t, s, "INSERT INTO deployments(id,release_id,target,generation,state,url,error) VALUES('deployment','release','target',1,'unknown','https://example.invalid/?signature=secret','sensitive raw log')")
	value, err := s.Diagnose(ctx, p, "release-failed", "release")
	if err != nil {
		t.Fatal(err)
	}
	r := value.(Report)
	if !contains(r.AllowedRunbooks, "deployment-reconcile-v1") || contains(r.AllowedRunbooks, "release-retry-v1") {
		t.Fatalf("wrong repairs: %v", r.AllowedRunbooks)
	}
	raw, _ := json.Marshal(r)
	for _, secret := range []string{"secret-json", "Bearer", "signature=", "sensitive raw log"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("leaked %s", secret)
		}
	}
	observed := false
	for _, f := range r.Findings {
		if f.Code == "RESULT_UNKNOWN" && f.Classification == "observed" {
			observed = true
		}
	}
	if !observed {
		t.Fatal("unknown deployment not diagnosed")
	}
	if _, err = s.Evidence(ctx, p, r.DiagnosticID); err != nil {
		t.Fatal(err)
	}
}
func TestPartialSourceFailureIsUnverified(t *testing.T) {
	s, p := fixture(t)
	exec(t, s, "ALTER TABLE release_capacity_state RENAME TO unavailable_capacity")
	result, err := s.Diagnose(context.Background(), p, "release-failed", "missing")
	if err != nil {
		t.Fatal(err)
	}
	r := result.(Report)
	if !contains(r.UnavailableChecks, "release_capacity") {
		t.Fatal("missing source was treated as healthy")
	}
	found := false
	for _, f := range r.Findings {
		if f.Code == "CHECK_UNAVAILABLE" && f.Classification == "unverified" {
			found = true
		}
	}
	if !found {
		t.Fatal("no unverified finding")
	}
}
func TestRoleOwnershipAndHistoricalEvidenceAreRechecked(t *testing.T) {
	s, p := fixture(t)
	ctx := context.Background()
	exec(t, s, "INSERT INTO admins VALUES('author','synthetic-unused')")
	author, err := s.Security.ResolveActor(ctx, "author")
	if err != nil {
		t.Fatal(err)
	}
	exec(t, s, "UPDATE account_profiles SET role='author' WHERE account_id=?", author.AccountID)
	author, err = s.Security.ResolveActor(ctx, "author")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Diagnose(ctx, author, "disk-alert", ""); err == nil {
		t.Fatal("author could inspect global diagnosis")
	}
	result, err := s.Diagnose(ctx, p, "disk-alert", "")
	if err != nil {
		t.Fatal(err)
	}
	r := result.(Report)
	if _, err = s.Evidence(ctx, author, r.DiagnosticID); err == nil {
		t.Fatal("other account read evidence")
	}
	exec(t, s, "UPDATE account_profiles SET status='disabled' WHERE account_id=?", p.AccountID)
	if _, err = s.Evidence(ctx, p, r.DiagnosticID); err == nil {
		t.Fatal("disabled owner read evidence")
	}
}
func TestGrantTargetsAndContentScopeFilterEvidence(t *testing.T) {
	s, p := fixture(t)
	ctx := context.Background()
	s.Security.SetAgentOperations([]security.AgentOperationPermission{{Name: "diagnostics.create", Capability: "settings.manage", ReadOnly: true}})
	instance, err := s.DB.One(ctx, "SELECT instance_id FROM ops_settings WHERE id=1")
	if err != nil {
		t.Fatal(err)
	}
	g := security.AgentGrant{ID: "grant", Name: "synthetic", Operations: []string{"diagnostics.create"}, ContentScope: "selected", ContentIDs: []string{"allowed"}, TargetIDs: []string{"allowed-target"}, StoragePolicyIDs: []string{}, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
	raw, _ := json.Marshal(g)
	exec(t, s, "INSERT INTO agent_grants(id,account_id,instance_id,grant_json,security_version,permissions_version,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?)", g.ID, p.AccountID, instance.String("instance_id"), string(raw), p.SecurityVersion, p.PermissionsVersion, database.Now(), g.ExpiresAt)
	p.AgentGrantID = g.ID
	p.AgentOperation = "diagnostics.create"
	exec(t, s, "INSERT INTO contents(id,path,revision,updated_at) VALUES('other','other',1,?)", database.Now())
	exec(t, s, "INSERT INTO content_ownership VALUES('other',?)", p.AccountID)
	if _, err = s.Diagnose(ctx, p, "content-not-visible", "other"); err == nil {
		t.Fatal("selected grant read excluded content")
	}
	exec(t, s, "INSERT INTO releases(id,generation,bundle,created_at,state,targets) VALUES('release',1,'{}',?,'failed','[]')", database.Now())
	exec(t, s, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES('hidden','release','private-target',1,'unknown')")
	value, err := s.Diagnose(ctx, p, "release-failed", "release")
	if err != nil {
		t.Fatal(err)
	}
	r := value.(Report)
	encoded, _ := json.Marshal(r)
	if strings.Contains(string(encoded), "private-target") || contains(r.AllowedRunbooks, "deployment-reconcile-v1") {
		t.Fatal("excluded target affected report")
	}
	exec(t, s, "UPDATE agent_grants SET revoked_at=? WHERE id=?", database.Now(), g.ID)
	if _, err = s.Evidence(ctx, p, r.DiagnosticID); err == nil {
		t.Fatal("revoked grant read evidence")
	}
}
func TestAllRunbooksCollectWithoutSideEffects(t *testing.T) {
	s, p := fixture(t)
	exec(t, s, "INSERT INTO contents(id,path,revision,selected_revision,updated_at) VALUES('content','content',2,1,?)", database.Now())
	exec(t, s, "INSERT INTO content_ownership VALUES('content',?)", p.AccountID)
	exec(t, s, `INSERT INTO asset_uploads(id,account_id,request_hash,name,mime,size,sha256,alt,group_name,state,expires_at,created_at) VALUES('upload',?,'hash','secret filename','image/png',10,'hash','','','failed',?,?)`, p.AccountID, database.Now(), database.Now())
	for book, kind := range runbooks {
		t.Run(book, func(t *testing.T) {
			id := ""
			if kind == "content" {
				id = "content"
			}
			if kind == "asset" {
				id = "upload"
			}
			if book == "release-failed" {
				id = "release"
			}
			value, err := s.Diagnose(context.Background(), p, book, id)
			if err != nil {
				t.Fatal(err)
			}
			r := value.(Report)
			if len(r.Evidence) == 0 {
				t.Fatal("no observed source")
			}
			if len(r.UnavailableChecks) == 0 {
				t.Fatal("external checks must remain explicit")
			}
			for _, f := range r.Findings {
				if f.Code == "CHECK_UNAVAILABLE" {
					t.Fatalf("bad query in %s", book)
				}
			}
		})
	}
	row, err := s.DB.One(context.Background(), "SELECT count(*) n FROM releases")
	if err != nil || row.Int("n") != 0 {
		t.Fatal("diagnosis created release")
	}
	row, err = s.DB.One(context.Background(), "SELECT state FROM asset_uploads WHERE id='upload'")
	if err != nil || row.String("state") != "failed" {
		t.Fatal("diagnosis mutated upload")
	}
}

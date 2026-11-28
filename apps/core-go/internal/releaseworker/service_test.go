package releaseworker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) (*Service, *security.Principal, providers.Target) {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	exec(t, db, "INSERT INTO admins VALUES('owner','synthetic-disabled-password')")
	sec, e := security.Register(http.NewServeMux(), db, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	actor, e := sec.ResolveActor(context.Background(), "owner")
	if e != nil {
		t.Fatal(e)
	}
	target := providers.Target{ID: "cf", Provider: "cloudflare-pages", ProjectName: "site", Branch: "sedge-preview", AccountID: strings.Repeat("a", 32), Environment: "preview"}
	s := &Service{DB: db, DataDir: t.TempDir(), Publishing: &publishing.Service{DB: db, Security: sec}, Targets: func(context.Context) ([]providers.Target, error) { return []providers.Target{target}, nil }, Capacity: func(context.Context, string, []providers.Target, func() bool) (bool, error) { return true, nil }}
	return s, actor, target
}
func exec(t *testing.T, db *database.Store, q string, args ...any) {
	t.Helper()
	if _, e := db.Exec(context.Background(), q, args...); e != nil {
		t.Fatal(e)
	}
}
func release(t *testing.T, s *Service, generation int, state string, job bool) string {
	t.Helper()
	id := database.MustID()
	exec(t, s.DB, "INSERT INTO releases(id,generation,bundle,created_at,state,targets) VALUES(?,?,?, ?,?,?)", id, generation, `{"contents":[]}`, database.Now(), state, `["cf"]`)
	if job {
		exec(t, s.DB, "INSERT INTO jobs(id,release_id) VALUES(?,?)", database.MustID(), id)
	}
	return id
}
func deployment(t *testing.T, s *Service, id string, generation int, state string) string {
	t.Helper()
	d := database.MustID()
	exec(t, s.DB, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,'cf',?,?)", d, id, generation, state)
	return d
}
func state(t *testing.T, s *Service, table, id, want string) {
	t.Helper()
	r, e := s.DB.One(context.Background(), "SELECT state FROM "+table+" WHERE id=?", id)
	if e != nil || r.String("state") != want {
		t.Fatalf("%s expected %s: %v %v", table, want, r, e)
	}
}
func TestBuildPendingResumeFailureAndWithdrawal(t *testing.T) {
	for _, kind := range []string{"pending", "failed", "withdrawn", "lost"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _ := fixture(t)
			id := release(t, s, 1, "queued", true)
			owned := true
			calls := 0
			s.Build = func(ctx context.Context, _ cryptox.OrderedObject, dir string) (*build.Artifact, error) {
				calls++
				switch kind {
				case "pending":
					if calls == 1 {
						return nil, apierr.New(503, "EXECUTOR_UNKNOWN", "pending")
					}
				case "failed":
					return nil, errors.New("private provider trace")
				case "withdrawn":
					exec(t, s.DB, "UPDATE releases SET revoked=1 WHERE id=?", id)
				case "lost":
					owned = false
				}
				return &build.Artifact{Directory: dir}, nil
			}
			worked, e := s.RunOne(context.Background(), "first", func() bool { return owned })
			if e != nil || !worked {
				t.Fatal(worked, e)
			}
			switch kind {
			case "pending":
				state(t, s, "releases", id, "building")
				exec(t, s.DB, "UPDATE jobs SET next_attempt=0 WHERE release_id=?", id)
				if _, e = s.RunOne(context.Background(), "second", func() bool { return true }); e != nil {
					t.Fatal(e)
				}
				state(t, s, "releases", id, "built")
			case "failed", "withdrawn":
				state(t, s, "releases", id, "failed")
			case "lost":
				state(t, s, "releases", id, "building")
			}
			r, _ := s.DB.One(context.Background(), "SELECT error FROM releases WHERE id=?", id)
			if strings.Contains(r.String("error"), "private") {
				t.Fatal("private failure leaked")
			}
		})
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestUnknownIsReadOnlyAndBlocksNewerTarget(t *testing.T) {
	s, _, target := fixture(t)
	old := release(t, s, 1, "built", false)
	d := deployment(t, s, old, 1, "unknown")
	newer := release(t, s, 2, "built", false)
	nd := deployment(t, s, newer, 2, "queued")
	raw, _ := json.Marshal(target)
	exec(t, s.DB, "INSERT INTO deployment_target_bindings VALUES(?,?)", d, string(raw))
	calls := 0
	s.Client = providers.Client{Token: func(string) string { return "synthetic" }, HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" {
			t.Fatal("unknown task submitted write", r.Method)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"success":true,"result":[]}`))}, nil
	})}}
	if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	state(t, s, "deployments", d, "unknown")
	state(t, s, "deployments", nd, "queued")
	target.ProjectName = "other"
	s.Targets = func(context.Context) ([]providers.Target, error) { return []providers.Target{target}, nil }
	if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal("changed identity queried remote")
	}
}
func TestTargetOrderingRevocationAndGrantGate(t *testing.T) {
	for _, kind := range []string{"older-build", "superseded", "revoked", "expired-grant"} {
		t.Run(kind, func(t *testing.T) {
			s, actor, _ := fixture(t)
			if kind == "older-build" {
				release(t, s, 1, "building", false)
			}
			id := release(t, s, 2, "built", false)
			d := deployment(t, s, id, 2, "queued")
			if kind == "expired-grant" {
				grant, e := s.Publishing.CreatePublicationGrant(context.Background(), actor, []publishing.Selection{}, []string{"cf"}, "", nil)
				if e != nil {
					t.Fatal(e)
				}
				exec(t, s.DB, "INSERT INTO release_review_links VALUES(?,?)", id, grant)
				exec(t, s.DB, "UPDATE publication_grants SET state='revoked' WHERE id=?", grant)
			}
			if kind == "superseded" {
				newer := release(t, s, 3, "built", false)
				deployment(t, s, newer, 3, "succeeded")
			}
			if kind == "revoked" {
				exec(t, s.DB, "UPDATE releases SET revoked=1 WHERE id=?", id)
			}
			s.Client.HTTP = &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
				t.Fatal("fenced task reached network")
				return nil, errors.New("no")
			})}
			if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
				t.Fatal(e)
			}
			want := "blocked"
			if kind == "older-build" {
				want = "queued"
			}
			if kind == "superseded" {
				want = "superseded"
			}
			state(t, s, "deployments", d, want)
		})
	}
}
func TestCleanupRequiresReplacementAndVerifiedManifest(t *testing.T) {
	s, _, target := fixture(t)
	id := release(t, s, 1, "built", false)
	d := deployment(t, s, id, 1, "succeeded")
	exec(t, s.DB, "UPDATE deployments SET provider_id='old-provider' WHERE id=?", d)
	raw, _ := json.Marshal(target)
	exec(t, s.DB, "INSERT INTO deployment_target_bindings VALUES(?,?)", d, string(raw))
	cleanup := database.MustID()
	exec(t, s.DB, "INSERT INTO cleanup_jobs(id,deployment_id,release_id,target,updated_at) VALUES(?,?,?,'cf',?)", cleanup, d, id, database.Now())
	s.Client.HTTP = &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
		t.Fatal("cleanup bypassed bounds")
		return nil, errors.New("no")
	})}
	if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "cleanup_jobs", cleanup, "waiting")
	replacement := release(t, s, 2, "built", false)
	deployment(t, s, replacement, 2, "succeeded")
	if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "cleanup_jobs", cleanup, "unknown")
}

func TestGrantInvalidatedBeforeSubmitDoesNotBecomeUnknown(t *testing.T) {
	s, actor, _ := fixture(t)
	id := release(t, s, 1, "built", false)
	d := deployment(t, s, id, 1, "queued")
	grant, e := s.Publishing.CreatePublicationGrant(context.Background(), actor, []publishing.Selection{}, []string{"cf"}, "", nil)
	if e != nil {
		t.Fatal(e)
	}
	exec(t, s.DB, "INSERT INTO release_review_links VALUES(?,?)", id, grant)
	s.Capacity = func(ctx context.Context, _ string, _ []providers.Target, _ func() bool) (bool, error) {
		exec(t, s.DB, "UPDATE publication_grants SET state='revoked' WHERE id=?", grant)
		return true, nil
	}
	s.Client.HTTP = &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
		t.Fatal("expired grant submitted cloud request")
		return nil, errors.New("no")
	})}
	if _, e = s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "deployments", d, "blocked")
}

func TestTransportFailureRetainsRunningDurableBuild(t *testing.T) {
	s, _, _ := fixture(t)
	id := release(t, s, 1, "queued", true)
	task := database.MustID()
	now := database.Now()
	exec(t, s.DB, `INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,executor_digest,resource_revision,instance_id,epoch,attempt,fence,execution_key,state,created_at,updated_at) VALUES(?,'build','input','digest','executor','revision','instance','epoch',1,1,?,'running',?,?)`, task, task, now, now)
	exec(t, s.DB, "INSERT INTO go_artifact_builds(output_dir,bundle_sha256,release_id,executor_task_id,created_at) VALUES(?,?,?,?,?)", filepath.Join(s.DataDir, "releases", id), "bundle-hash", id, task, now)
	s.Build = func(context.Context, cryptox.OrderedObject, string) (*build.Artifact, error) {
		return nil, errors.New("controller response unavailable")
	}
	if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "releases", id, "building")
	state(t, s, "go_executor_tasks", task, "running")
	job, _ := s.DB.One(context.Background(), "SELECT state,next_attempt FROM jobs WHERE release_id=?", id)
	if job.String("state") != "queued" || job.Int("next_attempt") == 0 {
		t.Fatal(job)
	}
}

func TestBuilderPlacementAwaitsDeviceWithoutDeploying(t *testing.T) {
	s, _, _ := fixture(t)
	id := release(t, s, 1, "queued", true)
	s.Builder = &build.Service{Placement: func(context.Context) (string, error) { return "builder", nil }}
	s.Build = func(context.Context, cryptox.OrderedObject, string) (*build.Artifact, error) {
		return nil, apierr.New(409, "BUILDER_PENDING", "等待本机构建器上传产物")
	}
	if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "releases", id, "awaiting_builder")
	job, e := s.DB.One(context.Background(), "SELECT state,next_attempt FROM jobs WHERE release_id=?", id)
	if e != nil || job.String("state") != "queued" || job.Int("next_attempt") == 0 {
		t.Fatalf("job not requeued: %v %v", job, e)
	}
	rows, e := s.DB.Query(context.Background(), "SELECT id FROM deployments WHERE release_id=?", id)
	if e != nil || len(rows) != 0 {
		t.Fatalf("deployment created while awaiting builder: %d %v", len(rows), e)
	}
}

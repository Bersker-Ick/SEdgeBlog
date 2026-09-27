package publishing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func candidateFixture(t *testing.T) (*CandidateService, *security.Principal, *CandidateInput, *int) {
	t.Helper()
	s, owner, _, _ := reviewFixture(t)
	item := saved(t, s, "/candidate")
	builds := 0
	c := &CandidateService{Publishing: s, DataDir: t.TempDir(), Targets: func(context.Context) ([]providers.Target, error) {
		return []providers.Target{{ID: "test", Provider: "cloudflare-pages", ProjectName: "isolated", Environment: "preview"}}, nil
	}, CheckBundleScan: func(context.Context, Object) error { return nil }, CapacityFingerprint: func(context.Context, Object, *build.Artifact, []providers.Target) (string, error) {
		return strings.Repeat("a", 64), nil
	}}
	c.Build = func(ctx context.Context, bundle Object, path string) (*build.Artifact, error) {
		builds++
		// Build happens without a writer transaction and can persist executor state.
		independent := make(chan error, 1)
		go func() {
			_, e := s.DB.Exec(context.Background(), "INSERT INTO audit VALUES(?,?,?,?)", database.MustID(), "test.build", str(bundle, "releaseId"), database.Now())
			independent <- e
		}()
		select {
		case e := <-independent:
			if e != nil {
				return nil, e
			}
		case <-time.After(time.Second):
			return nil, apierr.New(500, "WRITER_HELD", "candidate build held writer")
		}

		if e := os.MkdirAll(path, 0700); e != nil {
			return nil, e
		}
		if e := os.WriteFile(filepath.Join(path, "index.html"), []byte("<h1>Candidate</h1>"), 0600); e != nil {
			return nil, e
		}
		files, e := build.Inventory(path)
		if e != nil {
			return nil, e
		}
		fileJSON, e := build.FilesJSON(files)
		if e != nil {
			return nil, e
		}
		hash := sha256.Sum256(fileJSON)
		bundleHash, e := cryptox.LegacyJSONHash(bundle)
		if e != nil {
			return nil, e
		}
		manifest := build.Manifest{SchemaVersion: 1, ReleaseID: str(bundle, "releaseId"), Generation: num(bundle, "generation"), BundleSHA256: bundleHash, Files: files, SHA256: hex.EncodeToString(hash[:])}
		raw, e := json.Marshal(manifest)
		if e != nil {
			return nil, e
		}
		if e = os.WriteFile(path+".manifest.json", raw, 0600); e != nil {
			return nil, e
		}
		return &build.Artifact{Directory: path, Manifest: manifest}, nil
	}
	return c, owner, &CandidateInput{OperationID: database.MustID(), Selections: []Selection{{ID: item.ID, Revision: 1}}, Targets: []string{"test"}}, &builds
}
func TestCandidatePreparesWithoutDeployAndQueuesExactArtifact(t *testing.T) {
	c, actor, input, builds := candidateFixture(t)
	ctx := context.Background()
	view, e := c.Prepare(ctx, actor, *input)
	if e != nil {
		t.Fatal(e)
	}
	if view.State != "ready" || view.ArtifactSHA256 == "" || view.Fingerprint == "" {
		t.Fatalf("candidate %#v", view)
	}
	for _, table := range []string{"releases", "jobs", "deployments"} {
		row, e := c.Publishing.DB.One(ctx, "SELECT count(*) n FROM "+table)
		if e != nil || row.Int("n") != 0 {
			t.Fatalf("%s: %v %v", table, row, e)
		}
	}
	contentRow, _ := c.Publishing.Content.Row(ctx, input.Selections[0].ID)
	if contentRow["selected_revision"] != nil {
		t.Fatal("prepare changed public selection")
	}
	retry, e := c.Prepare(ctx, actor, *input)
	if e != nil || retry.Fingerprint != view.Fingerprint || *builds != 1 {
		t.Fatalf("prepare replay: %#v %v builds=%d", retry, e, *builds)
	}
	actual, e := c.GetFingerprint(ctx, actor, view.ID)
	if e != nil || actual != view.Fingerprint {
		t.Fatalf("fingerprint %s %v", actual, e)
	}
	deployed, e := c.Deploy(ctx, actor, view.ID, view.Fingerprint)
	if e != nil {
		t.Fatal(e)
	}
	if deployed.State != "deployed" || *builds != 1 {
		t.Fatalf("deploy rebuilt: %#v builds=%d", deployed, *builds)
	}
	if e = c.ValidateRelease(ctx, view.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Deploy(ctx, actor, view.ID, view.Fingerprint); e != nil {
		t.Fatal(e)
	}
	for _, table := range []string{"releases", "jobs", "deployments"} {
		row, _ := c.Publishing.DB.One(ctx, "SELECT count(*) n FROM "+table)
		if row.Int("n") != 1 {
			t.Fatalf("duplicate %s", table)
		}
	}
	release, _ := c.Publishing.DB.One(ctx, "SELECT state,artifact_dir FROM releases WHERE id=?", view.ID)
	if release.String("state") != "built" || release.String("artifact_dir") != filepath.Join(c.DataDir, "releases", view.ID) {
		t.Fatal("wrong artifact queued")
	}
}
func TestCandidateChangedDraftTargetCapacityOrGenerationCannotDeploy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*CandidateService, *CandidateInput) error
	}{
		{"draft", func(c *CandidateService, i *CandidateInput) error {
			_, e := c.Publishing.Content.Save(context.Background(), map[string]any{"path": "/candidate", "title": "changed", "body": "new", "baseRevision": 1}, i.Selections[0].ID, "")
			return e
		}},
		{"target", func(c *CandidateService, _ *CandidateInput) error {
			c.Targets = func(context.Context) ([]providers.Target, error) {
				return []providers.Target{{ID: "test", Provider: "cloudflare-pages", ProjectName: "different", Environment: "preview"}}, nil
			}
			return nil
		}},
		{"capacity", func(c *CandidateService, _ *CandidateInput) error {
			c.CapacityFingerprint = func(context.Context, Object, *build.Artifact, []providers.Target) (string, error) {
				return strings.Repeat("b", 64), nil
			}
			return nil
		}},
		{"generation", func(c *CandidateService, _ *CandidateInput) error {
			_, e := c.Publishing.DB.Exec(context.Background(), "INSERT INTO releases(id,generation,bundle,created_at,targets) VALUES(?,10,'{}',?,'[]')", database.MustID(), database.Now())
			return e
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			c, actor, input, _ := candidateFixture(t)
			ctx := context.Background()
			view, e := c.Prepare(ctx, actor, *input)
			if e != nil {
				t.Fatal(e)
			}
			if e = test.mutate(c, input); e != nil {
				t.Fatal(e)
			}
			actual, e := c.GetFingerprint(ctx, actor, view.ID)
			if e == nil && actual == view.Fingerprint {
				t.Fatal("plan fingerprint did not change")
			}
			_, e = c.Deploy(ctx, actor, view.ID, view.Fingerprint)
			reviewCode(t, e, "CANDIDATE_CHANGED")
			rows, _ := c.Publishing.DB.One(ctx, "SELECT count(*) n FROM deployments")
			if rows.Int("n") != 0 {
				t.Fatal("changed candidate deployed")
			}
		})
	}
}
func TestCandidateTamperUnknownAndWorkerDelayedChange(t *testing.T) {
	t.Run("tamper", func(t *testing.T) {
		c, actor, input, _ := candidateFixture(t)
		ctx := context.Background()
		view, e := c.Prepare(ctx, actor, *input)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(c.DataDir, "releases", view.ID, "index.html"), []byte("tampered"), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e = c.Deploy(ctx, actor, view.ID, view.Fingerprint); e == nil {
			t.Fatal("tampered artifact accepted")
		}
	})
	t.Run("unknown", func(t *testing.T) {
		c, actor, input, _ := candidateFixture(t)
		ctx := context.Background()
		// An unresolved target can predate preparation; no second submission is queued.
		oldID := database.MustID()
		_, e := c.Publishing.DB.Exec(ctx, "INSERT INTO releases(id,generation,bundle,created_at,targets) VALUES(?,1,'{}',?,'[\"test\"]')", oldID, database.Now())
		if e != nil {
			t.Fatal(e)
		}
		_, e = c.Publishing.DB.Exec(ctx, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,'test',1,'unknown')", database.MustID(), oldID)
		if e != nil {
			t.Fatal(e)
		}
		view, e := c.Prepare(ctx, actor, *input)
		if e != nil {
			t.Fatal(e)
		}
		_, e = c.Deploy(ctx, actor, view.ID, view.Fingerprint)
		reviewCode(t, e, "DEPLOYMENT_UNKNOWN")
		rows, _ := c.Publishing.DB.One(ctx, "SELECT count(*) n FROM deployments")
		if rows.Int("n") != 1 {
			t.Fatal("unknown retransmitted")
		}
	})
	t.Run("delayed-worker", func(t *testing.T) {
		c, actor, input, _ := candidateFixture(t)
		ctx := context.Background()
		view, e := c.Prepare(ctx, actor, *input)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = c.Deploy(ctx, actor, view.ID, view.Fingerprint); e != nil {
			t.Fatal(e)
		}
		_, e = c.Publishing.Content.Save(ctx, map[string]any{"path": "/candidate", "title": "later", "body": "later", "baseRevision": 1}, input.Selections[0].ID, "")
		if e != nil {
			t.Fatal(e)
		}
		reviewCode(t, c.ValidateRelease(ctx, view.ID), "CANDIDATE_CHANGED")
	})
}

func TestCandidateActorRevocationAndOwnership(t *testing.T) {
	c, actor, input, _ := candidateFixture(t)
	ctx := context.Background()
	view, e := c.Prepare(ctx, actor, *input)
	if e != nil {
		t.Fatal(e)
	}
	other, e := c.Publishing.Security.ResolveActor(ctx, "editor")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.Get(ctx, other, view.ID); e == nil {
		t.Fatal("candidate disclosed to another account")
	}
	if _, e = c.Deploy(ctx, actor, view.ID, view.Fingerprint); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Publishing.DB.Exec(ctx, "UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?", actor.AccountID); e != nil {
		t.Fatal(e)
	}
	if e = c.ValidateRelease(ctx, view.ID); e == nil {
		t.Fatal("revoked publication actor accepted")
	}
	if e = c.ValidatePreview(ctx, view.ID); e == nil {
		t.Fatal("revoked actor kept candidate preview")
	}
}

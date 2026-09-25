package updater

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
)

type diskCacheFeed struct {
	release   updatefeed.Release
	data      []byte
	downloads int
}

func (f *diskCacheFeed) Check(context.Context) (updatefeed.Catalog, error) {
	return updatefeed.Catalog{Releases: []updatefeed.Release{f.release}}, nil
}
func (f *diskCacheFeed) Probe(context.Context, updatefeed.SourceProfile, int64) (updatefeed.ProbeResult, error) {
	return updatefeed.ProbeResult{}, nil
}
func (f *diskCacheFeed) Download(_ context.Context, _ string, dir string) (updatefeed.Bundle, error) {
	f.downloads++
	if err := os.MkdirAll(dir, 0700); err != nil {
		return updatefeed.Bundle{}, err
	}
	path := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(path, f.data, 0600); err != nil {
		return updatefeed.Bundle{}, err
	}
	return updatefeed.Bundle{Release: f.release, Directory: dir, Artifacts: map[string]string{"payload.bin": path}, DownloadedBytes: int64(len(f.data))}, nil
}
func cacheFixture(t *testing.T) (*Engine, *diskCacheFeed, updateprotocol.Actor) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("verified disk payload")
	f := &diskCacheFeed{data: data, release: updatefeed.Release{ID: "release", Kind: "system", Version: "1.0.1", ManifestDigest: strings.Repeat("d", 64), Platforms: []string{"linux/amd64"}, FromVersions: []string{"1.0.0"}, Artifacts: []updatefeed.Artifact{{Name: "payload.bin", Length: int64(len(data)), SHA256: digest(data)}}}}
	r := &testRuntime{base: Baseline{InstanceID: "instance", Epoch: "epoch", Generation: "original", Version: "1.0.0", Platform: "linux/amd64"}}
	e := &Engine{Store: store, Feed: f, Runtime: r, Profile: updatefeed.SourceProfile{ID: "direct", Revision: 1, Enabled: true}}
	if err := store.Put("active.json", Generation{Baseline: r.base}); err != nil {
		t.Fatal(err)
	}
	return e, f, updateprotocol.Actor{ID: "owner"}
}
func cacheDownload(t *testing.T, e *Engine, a updateprotocol.Actor) (Plan, Operation) {
	t.Helper()
	p, err := e.Plan(context.Background(), a, "release", "original")
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err = e.Download(context.Background(), id, p.PlanID, p.Digest, a); err != nil {
		t.Fatal(err)
	}
	waitFinished(t, e)
	o, err := e.Operation(id, a)
	if err != nil {
		t.Fatal(err)
	}
	if o.Phase != "prepared" {
		t.Fatalf("download failed: %+v", o.Error)
	}
	return p, o
}
func TestCacheReusesVerifiedBundleAcrossPlansAndRestart(t *testing.T) {
	e, f, a := cacheFixture(t)
	p1, _ := cacheDownload(t, e, a)
	b1, err := e.loadBundle(p1)
	if err != nil {
		t.Fatal(err)
	}
	// A newly created daemon must use the durable index, not process memory.
	e = &Engine{Store: e.Store, Feed: f, Runtime: e.Runtime, Profile: e.Profile}
	p2, _ := cacheDownload(t, e, a)
	b2, err := e.loadBundle(p2)
	if err != nil {
		t.Fatal(err)
	}
	if f.downloads != 1 || b1.Directory != b2.Directory || b2.DownloadedBytes != 0 {
		t.Fatal("identical signed release was downloaded twice")
	}
	if err = os.WriteFile(b1.Artifacts["payload.bin"], []byte(strings.Repeat("x", len(f.data))), 0600); err != nil {
		t.Fatal(err)
	}
	p3, _ := cacheDownload(t, e, a)
	b3, err := e.loadBundle(p3)
	if err != nil {
		t.Fatal(err)
	}
	if f.downloads != 2 || b3.Directory == b1.Directory {
		t.Fatal("corrupt cached bytes were reused")
	}
	e.Profile.Revision++
	cacheDownload(t, e, a)
	if f.downloads != 3 {
		t.Fatal("source revision change reused old cache")
	}
	e.Profile.ID = "different-source"
	cacheDownload(t, e, a)
	if f.downloads != 4 {
		t.Fatal("source identity change reused old cache")
	}
}
func TestCacheRechecksCurrentTrustBeforeReuse(t *testing.T) {
	e, f, a := cacheFixture(t)
	p, _ := cacheDownload(t, e, a)
	f.release.Revoked = true
	id := uuid.NewString()
	if _, err := e.Download(context.Background(), id, p.PlanID, p.Digest, a); err != nil {
		t.Fatal(err)
	}
	waitFinished(t, e)
	o, err := e.Operation(id, a)
	if err != nil {
		t.Fatal(err)
	}
	if o.Phase != "failed" || f.downloads != 1 {
		t.Fatal("revoked release was reused or redownloaded")
	}
}
func createCacheOperation(t *testing.T, e *Engine, phase string, size int) (string, string) {
	t.Helper()
	id := uuid.NewString()
	dir := filepath.Join(e.Store.root, "staging", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cached"), make([]byte, size), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.save(&Operation{OperationID: id, Kind: "download", Phase: phase}); err != nil {
		t.Fatal(err)
	}
	return id, dir
}
func TestCacheQuotaEvictsOnlyUnreferencedTerminalStaging(t *testing.T) {
	e, _, _ := cacheFixture(t)
	_, dead := createCacheOperation(t, e, "failed", 10)
	_, active := createCacheOperation(t, e, "downloading", 10)
	_, planned := createCacheOperation(t, e, "prepared", 10)
	_, reserved := createCacheOperation(t, e, "prepared", 10)
	_, checkpoint := createCacheOperation(t, e, "succeeded", 10)
	planID := uuid.NewString()
	reservedID := uuid.NewString()
	for id, dir := range map[string]string{planID: planned, reservedID: reserved} {
		expires := time.Now().Add(-time.Hour)
		if id == planID {
			expires = time.Now().Add(time.Hour)
		}
		if err := e.Store.Put("plans/"+id+"/plan.json", Plan{PlanID: id, ExpiresAt: expires.UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.Put("plans/"+id+"/bundle.json", savedBundle{Bundle: updatefeed.Bundle{Directory: dir}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Store.Put("reservations/"+uuid.NewString()+".json", reservation{PlanID: reservedID, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Put("checkpoints/retained/config/cache.json", map[string]string{"archive": filepath.Join(checkpoint, "cached")}); err != nil {
		t.Fatal(err)
	}
	if err := e.ensureCacheSpace(40, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatal("unreferenced terminal cache not reclaimed")
	}
	for _, path := range []string{active, planned, reserved, checkpoint} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal("protected cache was removed", path)
		}
	}
	if err := e.ensureCacheSpace(39, 0, nil); !errors.Is(err, errCacheBudget) {
		t.Fatal("protected cache did not block insufficient quota", err)
	}
	if err := e.cleanupStaging(planned); err == nil {
		t.Fatal("manual repair deleted a valid plan bundle")
	}
}
func TestCacheQuotaBlocksDownloadBeforeNetworkAndPolicyReduction(t *testing.T) {
	e, f, a := cacheFixture(t)
	policy := defaultPolicy()
	policy.MaxCacheBytes = int64(len(f.data) - 1)
	if err := e.Store.Put("policy.json", policy); err != nil {
		t.Fatal(err)
	}
	p, err := e.Plan(context.Background(), a, "release", "original")
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err = e.Download(context.Background(), id, p.PlanID, p.Digest, a); err != nil {
		t.Fatal(err)
	}
	waitFinished(t, e)
	o, err := e.Operation(id, a)
	if err != nil {
		t.Fatal(err)
	}
	if f.downloads != 0 || o.Error == nil || o.Error.Code != "CACHE_BUDGET_EXCEEDED" {
		t.Fatal("cache budget was not enforced before download")
	}
	createCacheOperation(t, e, "downloading", 20)
	policy.MaxCacheBytes = 0
	raw, _ := json.Marshal(map[string]any{"operationId": uuid.NewString(), "baseRevision": policy.Revision, "policy": policy})
	if _, err = e.SetPolicy(a, raw); !errors.Is(err, errCacheBudget) {
		t.Fatal("policy accepted unenforceable cache quota", err)
	}
	if e.Policy().MaxCacheBytes == 0 {
		t.Fatal("failed policy reduction was persisted")
	}
}
func TestCacheCleanupRejectsSymlinksAndPreservesNoncacheState(t *testing.T) {
	e, _, _ := cacheFixture(t)
	id, dir := createCacheOperation(t, e, "failed", 10)
	outside := filepath.Join(e.Store.root, "generations", "keep")
	if err := os.MkdirAll(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if err := e.cleanupStaging(filepath.Join(e.Store.root, "staging", id)); err == nil {
		t.Fatal("symlink cleanup accepted")
	}
	if err := e.ensureCacheSpace(0, 0, nil); err == nil {
		t.Fatal("symlink cache ignored during quota check")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("generation touched")
	}
}

type interruptedCacheFeed struct {
	*diskCacheFeed
	directories []string
}

func (f *interruptedCacheFeed) Download(ctx context.Context, id, dir string) (updatefeed.Bundle, error) {
	f.directories = append(f.directories, dir)
	if len(f.directories) == 1 {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return updatefeed.Bundle{}, err
		}
		if err := os.WriteFile(filepath.Join(dir, "completed-role.docker.tar"), []byte("verified previous role"), 0600); err != nil {
			return updatefeed.Bundle{}, err
		}
		return updatefeed.Bundle{}, errors.New("interrupted after one verified image")
	}
	if _, err := os.Stat(filepath.Join(dir, "completed-role.docker.tar")); err != nil {
		return updatefeed.Bundle{}, errors.New("completed role was discarded")
	}
	return f.diskCacheFeed.Download(ctx, id, dir)
}
func TestCacheResumesFailedDownloadDirectoryAfterRestart(t *testing.T) {
	e, base, a := cacheFixture(t)
	feed := &interruptedCacheFeed{diskCacheFeed: base}
	e.Feed = feed
	p, err := e.Plan(context.Background(), a, "release", "original")
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err = e.Download(context.Background(), id, p.PlanID, p.Digest, a); err != nil {
		t.Fatal(err)
	}
	waitFinished(t, e)
	failed, err := e.Operation(id, a)
	if err != nil || failed.Phase != "failed" {
		t.Fatal("interrupted fixture did not fail")
	}
	e = &Engine{Store: e.Store, Feed: feed, Runtime: e.Runtime, Profile: e.Profile}
	next, _ := cacheDownload(t, e, a)
	bundle, err := e.loadBundle(next)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.directories) != 2 || feed.directories[0] != feed.directories[1] || bundle.Directory != feed.directories[0] {
		t.Fatal("restart did not preserve completed download roles")
	}
}

func TestDownloadPlanThenNewApplyPlanBindsPreparedCache(t *testing.T) {
	e, feed, actor := cacheFixture(t)
	downloadPlan, _ := cacheDownload(t, e, actor)
	prepared, err := e.loadBundle(downloadPlan)
	if err != nil {
		t.Fatal(err)
	}
	applyPlan, err := e.Plan(context.Background(), actor, "release", "original")
	if err != nil {
		t.Fatal(err)
	}
	if applyPlan.PlanID == downloadPlan.PlanID {
		t.Fatal("fixture needs distinct plans")
	}
	if _, err = e.loadBundle(applyPlan); !os.IsNotExist(err) {
		t.Fatal("new plan unexpectedly already bound")
	}
	id := uuid.NewString()
	if _, err = e.Apply(context.Background(), id, applyPlan.PlanID, applyPlan.Digest, actor); err != nil {
		t.Fatal(err)
	}
	waitFinished(t, e)
	o, err := e.Operation(id, actor)
	if err != nil || o.Phase != "succeeded" {
		t.Fatalf("new apply plan did not complete: %+v %v", o, err)
	}
	bound, err := e.loadBundle(applyPlan)
	if err != nil {
		t.Fatal(err)
	}
	var lease cacheLease
	if err = e.Store.Read("cache-leases/"+id+".json", &lease); err != nil {
		t.Fatal(err)
	}
	if bound.Directory != prepared.Directory || lease.Directory != prepared.Directory || feed.downloads != 1 {
		t.Fatal("apply copied/redownloaded or failed to protect prepared cache")
	}
}

func TestNewApplyPlanRequiresMatchingPreparedDownload(t *testing.T) {
	for _, condition := range []string{"not-downloaded", "changed-source", "changed-platform", "corrupted", "revoked", "foreign-owner"} {
		t.Run(condition, func(t *testing.T) {
			e, feed, actor := cacheFixture(t)
			feed.release.Platforms = []string{"linux/amd64", "linux/arm64"}
			if condition != "not-downloaded" {
				p, _ := cacheDownload(t, e, actor)
				if condition == "corrupted" {
					b, err := e.loadBundle(p)
					if err != nil {
						t.Fatal(err)
					}
					if err = os.WriteFile(b.Artifacts["payload.bin"], []byte("bad"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if condition == "changed-source" {
				e.Profile.Revision++
			}
			if condition == "changed-platform" {
				e.Runtime.(*testRuntime).base.Platform = "linux/arm64"
				if err := e.Store.Put("active.json", Generation{Baseline: e.Runtime.(*testRuntime).base}); err != nil {
					t.Fatal(err)
				}
			}
			p, err := e.Plan(context.Background(), actor, "release", "original")
			if err != nil {
				t.Fatal(err)
			}
			if condition == "revoked" {
				feed.release.Revoked = true
			}
			if condition == "foreign-owner" {
				actor.ID = "foreign"
			}
			_, err = e.Apply(context.Background(), uuid.NewString(), p.PlanID, p.Digest, actor)
			if err == nil {
				t.Fatal("apply accepted without authorized matching prepared cache")
			}
			var public *updateprotocol.Error
			if !errors.As(err, &public) {
				t.Fatalf("missing actionable failure: %v", err)
			}
			if condition != "revoked" && condition != "foreign-owner" && public.Code != "DOWNLOAD_REQUIRED" {
				t.Fatal("missing DOWNLOAD_REQUIRED", public.Code)
			}
			want := 1
			if condition == "not-downloaded" {
				want = 0
			}
			if feed.downloads != want {
				t.Fatal("apply initiated a network artifact download")
			}
			r := e.Runtime.(*testRuntime)
			if len(r.stopped) != 0 || len(r.started) != 0 {
				t.Fatal("service changed before cache requirement satisfied")
			}
		})
	}
}

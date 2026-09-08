package updater

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestOldRecoveryCannotReplaceLaterGeneration(t *testing.T) {
	e, r, a, p := fixture(t)
	old, _, err := e.begin(uuid.NewString(), "apply", p, a)
	if err != nil {
		t.Fatal(err)
	}
	old.Previous = Generation{Baseline: r.base}
	old.Candidate = old.Previous
	old.Candidate.Generation = "interrupted"
	old.Phase = "recovery_required"
	if err = e.save(&old); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"operationId": uuid.NewString(), "failedOperationId": old.OperationID, "mode": "resume-precommit-recovery"})
	if _, err = e.RecoveryPlan(context.Background(), a, data); err != nil {
		t.Fatal(err)
	}
	later := old.Previous
	later.Generation = "later-with-new-writes"
	if err = e.Store.Put("active.json", later); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RecoveryPlan(context.Background(), a, data); err == nil {
		t.Fatal("historical recovery accepted over later live generation")
	}
	if e.canResumeRecovery(old) {
		t.Fatal("execution guard accepted obsolete recovery")
	}
}
func TestActionReceiptSurvivesRevisionChange(t *testing.T) {
	e, _, a, _ := fixture(t)
	payload, _ := json.Marshal(map[string]any{"operationId": uuid.NewString()})
	p, err := e.ActionPlan(context.Background(), "source", a, payload)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	o, _, err := e.begin(id, "source", Plan{PlanID: p.PlanID, Digest: p.Digest}, a)
	if err != nil {
		t.Fatal(err)
	}
	o.Phase = "succeeded"
	if err = e.save(&o); err != nil {
		t.Fatal(err)
	}
	e.Profile.Revision++
	got, err := e.ExecuteAction(context.Background(), id, p.PlanID, p.Digest, a)
	if err != nil {
		t.Fatal(err)
	}
	if got.(Operation).OperationID != id {
		t.Fatal("original receipt lost")
	}
}
func TestRestoredEpochInvalidatesPreviousProgress(t *testing.T) {
	e, r, a, _ := fixture(t)
	progress := &Progress{Engine: e, Epoch: r.base.Epoch}
	result, err := progress.Grant(uuid.NewString(), a, "agent")
	if err != nil {
		t.Fatal(err)
	}
	token := result.(map[string]any)["capability"].(string)
	if _, err = progress.get(token, "agent"); err != nil {
		t.Fatal(err)
	}
	next := Generation{Baseline: r.base}
	next.Epoch = uuid.NewString()
	if err = e.Store.Put("active.json", next); err != nil {
		t.Fatal(err)
	}
	if _, err = progress.get(token, "agent"); err == nil {
		t.Fatal("restored generation accepted old capability")
	}
	fresh, err := progress.Grant(uuid.NewString(), a, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = progress.get(fresh.(map[string]any)["capability"].(string), "agent"); err != nil {
		t.Fatal("running progress service did not follow new epoch", err)
	}
}

type failedLiveRuntime struct{ *testRuntime }

func (r *failedLiveRuntime) VerifyOnline(context.Context, Generation) error {
	return errors.New("service stopped")
}
func TestVerifyDoesNotTreatOldSuccessAsCurrentHealth(t *testing.T) {
	e, r, a, p := fixture(t)
	o, _, err := e.begin(uuid.NewString(), "apply", p, a)
	if err != nil {
		t.Fatal(err)
	}
	o.Candidate = Generation{Baseline: r.base}
	o.Committed = true
	o.Phase = "succeeded"
	if err = e.save(&o); err != nil {
		t.Fatal(err)
	}
	e.Runtime = &failedLiveRuntime{r}
	result, err := e.VerifyOperation(context.Background(), o.OperationID, a)
	if err != nil {
		t.Fatal(err)
	}
	if result.(map[string]any)["verified"] != false {
		t.Fatal("stopped service reported verified")
	}
}

type budgetCatalogFeed struct {
	*testFeed
	calls int
	limit int64
}

func (f *budgetCatalogFeed) CheckWithBudget(ctx context.Context, limit int64) (updatefeed.Catalog, error) {
	f.calls++
	f.limit = limit
	return f.Check(ctx)
}
func TestAgentCatalogRefreshBudgetAndCache(t *testing.T) {
	e, _, a, _ := fixture(t)
	feed := &budgetCatalogFeed{testFeed: e.Feed.(*testFeed)}
	e.Feed = feed
	e.Profile.Policy.MaxProbeBytes = 1024
	a.GrantID = "catalog-grant"
	a.UpdateScope = &updateprotocol.UpdateScope{SourceIDs: []string{"direct"}, MaxProbeBytes: 512}
	if _, err := e.checkedCatalog(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := e.checkedCatalog(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if feed.calls != 1 || feed.limit != 512 {
		t.Fatal("refresh not bounded or cache ignored")
	}
	var cache catalogDisk
	if err := e.Store.Read("trusted-catalog.json", &cache); err != nil {
		t.Fatal(err)
	}
	cache.Catalog.ObservedAt = time.Now().Add(-time.Minute * 2)
	e.Store.Put("trusted-catalog.json", cache)
	if _, err := e.checkedCatalog(context.Background(), a); err == nil {
		t.Fatal("refresh interval bypass")
	}
	if feed.calls != 1 {
		t.Fatal("blocked request performed network")
	}
}

type compatibleRecoveryRuntime struct {
	*testRuntime
	checkpointSource string
}

func (r *compatibleRecoveryRuntime) RecoveryCandidate(_ context.Context, current, program Generation, checkpoint, id string, restore bool) (Generation, error) {
	if restore {
		return Generation{}, errors.New("test requires compatible current-data rollback")
	}
	r.checkpointSource = checkpoint
	g := program
	g.Generation = "recovered-program-with-current-data"
	g.Previous = current.Generation
	return g, nil
}
func TestCompatibleRecoveryKeepsCurrentCheckpointAndOriginalReceipt(t *testing.T) {
	e, r, a, p := fixture(t)
	p.Release.RollbackVersions = []string{"1.0.0"}
	data, _ := json.Marshal(p)
	if err := e.Store.PutBytes("plans/"+p.PlanID+"/plan.json", data); err != nil {
		t.Fatal(err)
	}
	old, _, err := e.begin(uuid.NewString(), "apply", p, a)
	if err != nil {
		t.Fatal(err)
	}
	old.Previous = Generation{Baseline: r.base}
	old.Candidate = old.Previous
	old.Candidate.Generation = "current-with-new-writes"
	old.Candidate.Version = "1.0.1"
	old.Committed = true
	old.Phase = "succeeded"
	if err = e.save(&old); err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Put("active.json", old.Candidate); err != nil {
		t.Fatal(err)
	}
	r.base = old.Candidate.Baseline
	runtime := &compatibleRecoveryRuntime{testRuntime: r}
	e.Runtime = runtime
	input, _ := json.Marshal(map[string]any{"operationId": uuid.NewString(), "failedOperationId": old.OperationID, "mode": "rollback-compatible-program"})
	plan, err := e.RecoveryPlan(context.Background(), a, input)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	id := uuid.NewString()
	if _, err = e.ExecuteAction(ctx, id, plan.PlanID, plan.Digest, a); err != nil {
		t.Fatal(err)
	}
	cancel()
	waitFinished(t, e)
	result, err := e.Operation(id, a)
	if err != nil || result.Phase != "succeeded" {
		t.Fatalf("recovery failed after caller disconnected: %#v %v", result, err)
	}
	if runtime.checkpointSource != "verified-checkpoint" {
		t.Fatal("compatible rollback selected historical database")
	}
	original, err := e.Operation(old.OperationID, a)
	if err != nil || original.Phase != "succeeded" || original.Sequence != old.Sequence {
		t.Fatal("recovery rewrote historical operation")
	}
}

func TestOwnerCanRecoverRevokedMachineOperationWithoutGrantLeak(t *testing.T) {
	e, r, owner, p := fixture(t)
	machine := owner
	machine.GrantID = "revoked-original-grant"
	old, _, err := e.begin(uuid.NewString(), "apply", p, machine)
	if err != nil {
		t.Fatal(err)
	}
	old.Phase = "recovery_required"
	old.Previous = Generation{Baseline: r.base}
	if err = e.save(&old); err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(map[string]any{"operationId": uuid.NewString(), "failedOperationId": old.OperationID, "mode": "resume-precommit-recovery"})
	if _, err = e.RecoveryPlan(context.Background(), owner, request); err != nil {
		t.Fatal("owner cannot recover revoked machine operation", err)
	}
	if _, err = e.Operation(old.OperationID, owner); err == nil {
		t.Fatal("ordinary query crossed grant scope")
	}
	different := owner
	different.ID = "different-owner"
	if _, err = e.RecoveryPlan(context.Background(), different, request); err == nil {
		t.Fatal("unrelated owner recovery allowed")
	}
}
func TestHistoricalBuildPlanRequiresSignedSupportAndPinnedOrigin(t *testing.T) {
	e, r, a, _ := fixture(t)
	old := strings.Repeat("a", 64)
	next := strings.Repeat("b", 64)
	r.base.RuntimeDigest = old
	r.base.PublishedThemeRuntime = old
	feed := e.Feed.(*testFeed)
	feed.release.RuntimeBindings = map[string]updatefeed.RuntimeBinding{r.base.Platform: {RuntimeDigest: next}}
	p, err := e.Plan(context.Background(), a, feed.release.ID, r.base.Generation)
	if err != nil || len(p.Blockers) == 0 {
		t.Fatal("unsigned historical capability allowed")
	}
	feed.release.RuntimeBindings[r.base.Platform] = updatefeed.RuntimeBinding{RuntimeDigest: next, HistoricalBuild: true}
	p, err = e.Plan(context.Background(), a, feed.release.ID, r.base.Generation)
	if err != nil || len(p.Blockers) != 0 {
		t.Fatalf("pinned current runtime not retained: %#v %v", p.Blockers, err)
	}
	r.base.PublishedThemeRuntime = strings.Repeat("c", 64)
	p, err = e.Plan(context.Background(), a, feed.release.ID, r.base.Generation)
	if err != nil || len(p.Blockers) == 0 {
		t.Fatal("unregistered historical theme runtime allowed")
	}
	r.base.HistoricalBuildRuntimes = []string{r.base.PublishedThemeRuntime}
	p, err = e.Plan(context.Background(), a, feed.release.ID, r.base.Generation)
	if err != nil || len(p.Blockers) != 0 {
		t.Fatal("registered historical runtime not recognized")
	}
}

func TestCommittedEnableResumesSameIdentityWithoutOldDatabase(t *testing.T) {
	e, r, _, _ := fixture(t)
	reg := Registration{InstanceID: r.base.InstanceID, Epoch: r.base.Epoch}
	state := enableRecoveryState{Phase: "committed", Generation: r.base.Generation, OperationID: uuid.NewString()}
	if err := e.Store.Put("enable-state.json", state); err != nil {
		t.Fatal(err)
	}
	if err := resumeCommittedEnable(context.Background(), e.Store, reg, r, state); err != nil {
		t.Fatal(err)
	}
	var saved enableRecoveryState
	if err := e.Store.Read("enable-state.json", &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Phase != "succeeded" || saved.Generation != state.Generation || saved.OperationID != state.OperationID || len(r.opened) != 1 || r.opened[0] != state.Generation {
		t.Fatal("committed enable did not reopen same generation")
	}
	reg.Epoch = "wrong-epoch"
	if err := resumeCommittedEnable(context.Background(), e.Store, reg, r, state); err == nil {
		t.Fatal("enable recovery accepted a different installation epoch")
	}
}

func TestStartupRecoversCommittedEnable(t *testing.T) {
	e, r, _, _ := fixture(t)
	reg := Registration{InstanceID: r.base.InstanceID, Epoch: r.base.Epoch}
	state := enableRecoveryState{Phase: "committed", Generation: r.base.Generation, OperationID: uuid.NewString()}
	for name, value := range map[string]any{"registration.json": reg, "enable-state.json": state, "startup-recovery-required.json": map[string]any{"resolved": false}} {
		if err := e.Store.Put(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.RecoverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.pendingRecovery() {
		t.Fatal("successful enable startup recovery remained blocked")
	}
	var saved enableRecoveryState
	if err := e.Store.Read("enable-state.json", &saved); err != nil || saved.Phase != "succeeded" || saved.OperationID != state.OperationID || saved.Generation != state.Generation {
		t.Fatal("startup did not complete original committed enable")
	}
}

func TestCommittedRecoverySuccessClearsFailureAndCompletesReceipt(t *testing.T) {
	for _, kind := range []string{"apply", "recovery"} {
		t.Run(kind, func(t *testing.T) {
			e, r, actor, plan := fixture(t)
			o, _, err := e.begin(uuid.NewString(), kind, plan, actor)
			if err != nil {
				t.Fatal(err)
			}
			o.Previous = Generation{Baseline: r.base}
			o.Candidate = o.Previous
			o.Candidate.Generation = "committed-with-new-writes"
			o.Candidate.Version = "1.0.1"
			o.Committed = true
			o.Phase = "recovery_required"
			o.Error = &updateprotocol.Error{Code: "RECOVERY_REQUIRED", Message: "open acknowledgement lost"}
			o.RecoveryActions = []string{"reconcile-update"}
			original := uuid.NewString()
			if kind == "recovery" {
				o.Result = map[string]any{"preservedCurrentData": true, "previousOperationId": original, "version": "stale", "generation": "stale"}
			}
			if err = e.save(&o); err != nil {
				t.Fatal(err)
			}
			if err = e.Store.Put("active.json", o.Candidate); err != nil {
				t.Fatal(err)
			}
			if err = e.Store.Put("operations/"+o.OperationID+"/committed.json", map[string]string{"generation": o.Candidate.Generation}); err != nil {
				t.Fatal(err)
			}
			if err = e.RecoverPending(context.Background()); err != nil {
				t.Fatal(err)
			}
			got, err := e.Operation(o.OperationID, actor)
			if err != nil {
				t.Fatal(err)
			}
			if got.Phase != "succeeded" || got.Error != nil || len(got.RecoveryActions) != 0 || !got.Committed {
				t.Fatalf("recovered operation retained failure: %+v", got)
			}
			result, ok := got.Result.(map[string]any)
			if !ok || result["version"] != o.Candidate.Version || result["generation"] != o.Candidate.Generation {
				t.Fatal("recovered receipt has no current result", got.Result)
			}
			if kind == "recovery" && (result["preservedCurrentData"] != true || result["previousOperationId"] != original) {
				t.Fatal("compatible recovery result was discarded")
			}
			if contains(r.started, o.Previous.Generation) {
				t.Fatal("committed receipt recovery restarted old generation")
			}
		})
	}
}

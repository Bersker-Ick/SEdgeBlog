package updater

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"log/slog"
	"os"
	"path/filepath"

	"time"
)

func sourceProfileDigest(profile updatefeed.SourceProfile) string {
	raw, _ := json.Marshal(profile)
	return digest(raw)
}

type ActionPlan struct {
	PlanID                string               `json:"planId"`
	Digest                string               `json:"digest"`
	ReleaseID             string               `json:"releaseId,omitempty"`
	Version               string               `json:"version,omitempty"`
	Kind                  string               `json:"kind"`
	SourceProfileRevision int64                `json:"sourceProfileRevision"`
	BaseGeneration        string               `json:"baseGeneration"`
	ExpiresAt             string               `json:"expiresAt"`
	Blockers              []string             `json:"blockers"`
	Changes               string               `json:"changes"`
	BackupImpact          string               `json:"backupImpact"`
	Maintenance           string               `json:"maintenance"`
	Actor                 updateprotocol.Actor `json:"actor"`
	Payload               json.RawMessage      `json:"payload"`
}

func (e *Engine) ActionPlan(ctx context.Context, kind string, a updateprotocol.Actor, payload json.RawMessage) (ActionPlan, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.actionPlanLocked(ctx, kind, a, payload)
}
func (e *Engine) actionPlanLocked(ctx context.Context, kind string, a updateprotocol.Actor, payload json.RawMessage) (ActionPlan, error) {
	var input struct {
		ReleaseID             string   `json:"releaseId"`
		Version               string   `json:"version"`
		Changes               string   `json:"changes"`
		BackupImpact          string   `json:"backupImpact"`
		Maintenance           string   `json:"maintenance"`
		Blockers              []string `json:"blockers"`
		OperationID           string   `json:"operationId"`
		BaseRevision          int64    `json:"baseRevision"`
		SourceProfileRevision int64    `json:"sourceProfileRevision"`
	}
	if json.Unmarshal(payload, &input) != nil {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	if _, err := uuid.Parse(input.OperationID); err != nil {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	if input.BaseRevision != 0 && input.BaseRevision != e.Profile.Revision || input.SourceProfileRevision != 0 && input.SourceProfileRevision != e.Profile.Revision {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	b, err := e.Runtime.Baseline(ctx)
	if err != nil {
		return ActionPlan{}, err
	}
	authority := a
	authority.AgentPlanID = ""
	authority.AgentOperationID = ""
	raw, _ := json.Marshal([]any{kind, authority, payload})
	fingerprint := digest(raw)
	key := "action-plan-requests/" + input.OperationID + ".json"
	var existing struct {
		Fingerprint string     `json:"fingerprint"`
		Plan        ActionPlan `json:"plan"`
	}
	err = e.Store.Read(key, &existing)
	if err == nil {
		if existing.Fingerprint != fingerprint {
			return ActionPlan{}, fault("IDEMPOTENCY_CONFLICT")
		}
		if !validActionExpiry(existing.Plan) || existing.Plan.BaseGeneration != b.Generation || existing.Plan.SourceProfileRevision != e.Profile.Revision {
			return ActionPlan{}, fault("PLAN_STALE")
		}
		return existing.Plan, nil
	}
	if !os.IsNotExist(err) {
		return ActionPlan{}, err
	}
	p := ActionPlan{ReleaseID: input.ReleaseID, Version: input.Version, PlanID: uuid.NewString(), Kind: kind, SourceProfileRevision: e.Profile.Revision, BaseGeneration: b.Generation, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), Blockers: []string{}, Changes: "按确认的维护计划执行", BackupImpact: "保留当前数据库", Maintenance: "仅操作已登记的更新记录", Actor: a, Payload: payload}
	if input.BackupImpact != "" {
		p.BackupImpact = input.BackupImpact
	}
	if input.Maintenance != "" {
		p.Maintenance = input.Maintenance
	}
	if input.Changes != "" {
		p.Changes = input.Changes
	}
	if input.Blockers != nil {
		p.Blockers = input.Blockers
	}
	raw, _ = json.Marshal(p)
	p.Digest = digest(raw)
	if err = e.Store.PutBytes("action-plans/"+p.PlanID+".json", raw); err != nil {
		return p, err
	}
	existing.Fingerprint = fingerprint
	existing.Plan = p
	return p, e.Store.Put(key, existing)
}
func (e *Engine) actionPlan(id, hash string, a updateprotocol.Actor) (ActionPlan, error) {
	var p ActionPlan
	if _, err := uuid.Parse(id); err != nil {
		return p, fault("PLAN_STALE")
	}
	raw, err := e.Store.Bytes("action-plans/" + id + ".json")
	if err != nil {
		return p, err
	}
	if digest(raw) != hash || json.Unmarshal(raw, &p) != nil || !sameAuthority(p.Actor, a) || p.SourceProfileRevision != e.Profile.Revision {
		return p, fault("PLAN_STALE")
	}
	t, err := time.Parse(time.RFC3339, p.ExpiresAt)
	if err != nil || time.Now().After(t) {
		return p, fault("PLAN_STALE")
	}
	p.Digest = hash
	return p, nil
}
func (e *Engine) budgetLocked(a updateprotocol.Actor, r updatefeed.Release, amount int64, probe bool) error {
	if a.GrantID == "" {
		return nil
	}
	scope := a.UpdateScope
	if scope == nil || !contains(scope.SourceIDs, e.Profile.ID) || r.Kind != "" && (!contains(scope.ReleaseKinds, r.Kind) || !contains(scope.Channels, r.Channel)) {
		return fault("AUTH_STALE")
	}
	var used struct {
		Download int64 `json:"download"`
		Probe    int64 `json:"probe"`
	}
	key := "budgets/" + digest([]byte(a.GrantID)) + ".json"
	if err := e.Store.Read(key, &used); err != nil && !os.IsNotExist(err) {
		return err
	}
	if amount < 0 {
		return fault("AUTH_STALE")
	}
	if probe {
		if amount > scope.MaxProbeBytes-used.Probe {
			return fault("AUTH_STALE")
		}
		used.Probe += amount
	} else {
		if amount > scope.MaxDownloadBytes-used.Download {
			return fault("AUTH_STALE")
		}
		used.Download += amount
	}
	return e.Store.Put(key, used)
}
func releaseBytes(r updatefeed.Release, platform string) int64 {
	var n int64
	for _, a := range r.Artifacts {
		n += a.Length + a.SignatureLength
	}
	for _, image := range r.Images {
		n += image.Platforms[platform].DownloadBytes
	}
	return n
}
func (e *Engine) SourcePlan(ctx context.Context, a updateprotocol.Actor, raw json.RawMessage) (ActionPlan, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var p struct {
		BaseRevision int64                    `json:"baseRevision"`
		Candidate    updatefeed.SourceProfile `json:"candidate"`
	}
	if json.Unmarshal(raw, &p) != nil || p.BaseRevision != e.Profile.Revision || p.Candidate.PublisherID != e.Profile.PublisherID {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	f, ok := e.Feed.(*updatefeed.Service)
	if !ok {
		return ActionPlan{}, errors.New("source replacement unavailable")
	}
	if _, err := f.WithProfile(p.Candidate); err != nil {
		return ActionPlan{}, err
	}
	return e.actionPlanLocked(ctx, "source", a, raw)
}
func (e *Engine) ExecuteAction(ctx context.Context, id, planID, hash string, a updateprotocol.Actor) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if validOperationID(planID) {
		data, readErr := e.Store.Bytes("action-plans/" + planID + ".json")
		var saved ActionPlan
		if readErr == nil && digest(data) == hash && json.Unmarshal(data, &saved) == nil && sameAuthority(saved.Actor, a) {
			prior, exists, err := e.existing(id, saved.Kind, planID, hash, a)
			if err != nil || exists {
				return prior, err
			}
		}
	}
	p, err := e.actionPlan(planID, hash, a)
	if err != nil {
		return nil, err
	}
	if e.active != "" || len(e.downloads) > 0 {
		return nil, fault("UPDATE_BUSY")
	}
	lock, err := e.Store.Lock()
	if err != nil {
		return nil, fault("UPDATE_BUSY")
	}
	handedOff := false
	defer func() {
		if !handedOff {
			lock.Close()
		}
	}()
	b, err := e.Runtime.Baseline(ctx)
	if err != nil || b.Generation != p.BaseGeneration {
		return nil, fault("PLAN_STALE")
	}
	if err = e.Runtime.Revalidate(ctx, a, b); err != nil {
		return nil, fault("AUTH_STALE")
	}
	fake := Plan{PlanID: p.PlanID, Digest: p.Digest}
	o, exists, err := e.begin(id, p.Kind, fake, a)
	if err != nil || exists {
		return o, err
	}
	o.Phase = "validating"
	if err = e.save(&o); err != nil {
		return nil, err
	}
	defer func() {
		if o.Phase == "validating" {
			o.Phase = "failed"
			o.Error = &updateprotocol.Error{Code: "UPDATE_FAILED", Message: "维护操作未完成，请重新诊断"}
			if saveErr := e.save(&o); saveErr != nil {
				slog.Error("updater: failed to persist failed action state", "operationId", o.OperationID, "error", saveErr)
			}
		}
	}()
	var recoveryMode, oldID, evidence, checkpointHash string
	if p.Kind == "recovery" {
		var input recoveryInput
		if json.Unmarshal(p.Payload, &input) != nil {
			return nil, fault("PLAN_STALE")
		}
		recoveryMode = input.Mode
		oldID = input.FailedOperationID
		evidence = input.EvidenceDigest
		checkpointHash = input.CheckpointDigest
	}
	if p.Kind == "repair" {
		var input struct {
			Action          string `json:"action"`
			HostOperationID string `json:"hostOperationId"`
			EvidenceDigest  string `json:"evidenceDigest"`
		}
		if json.Unmarshal(p.Payload, &input) == nil && contains([]string{"resume-precommit-recovery", "rollback-compatible-program"}, input.Action) {
			recoveryMode = input.Action
			oldID = input.HostOperationID
			evidence = input.EvidenceDigest
		}
	}
	if recoveryMode != "" {
		old, er := e.Operation(oldID, a)
		if p.Kind == "recovery" {
			old, er = e.recoveryOperation(oldID, a)
		}
		if er != nil {
			return nil, er
		}
		raw, _ := json.Marshal(old)
		if digest(raw) != evidence {
			return nil, fault("PLAN_STALE")
		}
		if a.GrantID != "" && (p.Kind == "recovery" || a.UpdateScope == nil || !contains(a.UpdateScope.AllowedRepairActions, recoveryMode)) {
			return nil, fault("AUTH_STALE")
		}
		if recoveryMode == "resume-precommit-recovery" && !e.canResumeRecovery(old) {
			return nil, fault("RECOVERY_REQUIRED")
		}
		if er = e.Store.Read("active.json", &o.Previous); er != nil {
			return nil, er
		}
		o.Phase = "awaiting_approval"
		if er = e.save(&o); er != nil {
			return nil, er
		}
		e.active = id
		handedOff = true
		accepted := o
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			defer lock.Close()
			defer func() {
				e.mu.Lock()
				e.active = ""
				e.mu.Unlock()
			}()
			er := e.runRecovery(context.Background(), &accepted, old, recoveryMode, checkpointHash)
			if er != nil {
				if accepted.Committed {
					accepted.Phase = "recovery_required"
					accepted.Error = &updateprotocol.Error{Code: "RECOVERY_REQUIRED", Message: "请在服务器核对恢复结果"}
					if saveErr := e.save(&accepted); saveErr != nil {
						slog.Error("updater: failed to persist recovery_required state", "operationId", accepted.OperationID, "error", saveErr)
					}
				} else if accepted.Previous.Generation != "" {
					if accepted.Phase == "draining" {
						if rErr := e.restoreUnstopped(context.Background(), &accepted); rErr != nil {
							slog.Error("updater: restoreUnstopped failed during recovery", "operationId", accepted.OperationID, "error", rErr)
						}
					} else {
						if rErr := e.rollback(context.Background(), &accepted); rErr != nil {
							slog.Error("updater: rollback failed during recovery", "operationId", accepted.OperationID, "error", rErr)
						}
					}
				} else {
					accepted.Phase = "failed"
					accepted.Error = &updateprotocol.Error{Code: "RECOVERY_REQUIRED", Message: "恢复前置检查未通过"}
					if saveErr := e.save(&accepted); saveErr != nil {
						slog.Error("updater: failed to persist failed recovery state", "operationId", accepted.OperationID, "error", saveErr)
					}
				}
			}
		}()
		return o, nil
	}
	switch p.Kind {
	case "source":
		var input struct {
			Candidate updatefeed.SourceProfile `json:"candidate"`
		}
		if json.Unmarshal(p.Payload, &input) != nil {
			return nil, fault("PLAN_STALE")
		}
		f, ok := e.Feed.(*updatefeed.Service)
		if !ok {
			return nil, fault("PLAN_STALE")
		}
		candidate, er := f.WithProfile(input.Candidate)
		if er != nil {
			return nil, er
		}
		limit := input.Candidate.Policy.MaxProbeBytes
		if limit > 64<<20 {
			limit = 64 << 20
		}
		if err = e.reserveProbe(a, e.Profile.ID, limit); err != nil {
			return nil, err
		}
		probe, er := candidate.Probe(ctx, input.Candidate, limit)
		if er != nil || !probe.Metadata.Available || !probe.Artifacts.Available || !probe.Images.Available {
			o.Phase = "failed"
			o.Error = &updateprotocol.Error{Code: "SOURCE_UNAVAILABLE", Message: "候选来源未通过检查，继续使用原来源"}
			e.save(&o)
			return o, nil
		}
		input.Candidate.Revision = e.Profile.Revision + 1
		o.Result = map[string]any{
			"fromProfileRevision": e.Profile.Revision,
			"fromProfileDigest":   sourceProfileDigest(e.Profile),
			"toProfileRevision":   input.Candidate.Revision,
			"toProfileDigest":     sourceProfileDigest(input.Candidate),
		}
		o.Phase = "committing_source"
		if err = e.save(&o); err != nil {
			return nil, err
		}
		if err = e.Store.Put("sources/"+e.Profile.ID+".json", e.Profile); err != nil {
			return nil, err
		}
		if err = e.Store.Put("sources/"+input.Candidate.ID+".json", input.Candidate); err != nil {
			return nil, err
		}
		if err = e.Store.Put("source-profile.json", input.Candidate); err != nil {
			return nil, err
		}
		rawCandidate, _ := json.Marshal(input.Candidate)
		if err = e.Store.Put("source-profile-state.json", map[string]any{"revision": input.Candidate.Revision, "digest": updatefeed.SHA256(rawCandidate)}); err != nil {
			return nil, err
		}
		e.Profile = input.Candidate
		e.Feed, err = f.WithProfile(input.Candidate)
		if err != nil {
			return nil, err
		}
		result, _ := o.Result.(map[string]any)
		if result == nil {
			result = map[string]any{}
		}
		result["sourceProfileRevision"] = input.Candidate.Revision
		o.Result = result
	case "repair":
		var input struct {
			HostOperationID string `json:"hostOperationId"`
			Action          string `json:"action"`
			EvidenceDigest  string `json:"evidenceDigest"`
		}
		if json.Unmarshal(p.Payload, &input) != nil {
			return nil, fault("PLAN_STALE")
		}
		old, er := e.Operation(input.HostOperationID, a)
		if er != nil {
			return nil, er
		}
		raw, _ := json.Marshal(old)
		if digest(raw) != input.EvidenceDigest {
			return nil, fault("PLAN_STALE")
		}
		if a.GrantID != "" && (a.UpdateScope == nil || !contains(a.UpdateScope.AllowedRepairActions, input.Action)) {
			return nil, fault("AUTH_STALE")
		}
		switch input.Action {
		case "reconcile-update":
			o.Result = old
		case "cleanup-operation-staging":
			if !contains([]string{"failed", "cancelled"}, old.Phase) || old.Kind != "download" {
				return nil, fault("UPDATE_BUSY")
			}
			root := filepath.Join(e.Store.root, "staging", old.OperationID)
			if err = e.cleanupStaging(root); err != nil {
				return nil, err
			}
			o.Result = map[string]any{"cleaned": true}
		case "retry-download":
			var stored Plan
			raw, er := e.Store.Bytes("plans/" + old.PlanID + "/plan.json")
			if er != nil || json.Unmarshal(raw, &stored) != nil {
				return nil, fault("PLAN_STALE")
			}
			if !e.Profile.Enabled {
				return nil, fault("SOURCE_DISABLED")
			}
			if stored.SourceProfileRevision != e.Profile.Revision {
				return nil, fault("PLAN_STALE")
			}
			bundle, er := e.boundedDownload(ctx, stored.Release, filepath.Join(e.Store.root, "staging", id), a)
			if er != nil {
				return nil, er
			}
			if bundle.Release.ManifestDigest != stored.ManifestDigest {
				return nil, fault("PLAN_STALE")
			}
			if err = e.saveBundle(old.PlanID, bundle); err != nil {
				return nil, err
			}
			o.Result = map[string]any{"prepared": true}
		default:
			return nil, fault("RECOVERY_REQUIRED")
		}
	default:
		return nil, fault("PLAN_STALE")
	}
	o.Phase = "succeeded"
	return o, e.save(&o)
}

func (e *Engine) PlanFor(ctx context.Context, a updateprotocol.Actor, id, release, base string) (Plan, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := uuid.Parse(id); err != nil {
		return Plan{}, fault("PLAN_STALE")
	}
	raw, _ := json.Marshal([]any{a.ID, a.SecurityVersion, a.PermissionsVersion, a.GrantID, release, base, e.Profile.Revision})
	fingerprint := digest(raw)
	key := "plan-requests/" + id + ".json"
	var saved struct {
		Fingerprint string `json:"fingerprint"`
		Plan        Plan   `json:"plan"`
	}
	err := e.Store.Read(key, &saved)
	if err == nil {
		if saved.Fingerprint != fingerprint {
			return Plan{}, fault("IDEMPOTENCY_CONFLICT")
		}
		return saved.Plan, nil
	}
	if !os.IsNotExist(err) {
		return Plan{}, err
	}
	p, err := e.Plan(ctx, a, release, base)
	if err != nil {
		return p, err
	}
	saved.Fingerprint = fingerprint
	saved.Plan = p
	return p, e.Store.Put(key, saved)
}
func (e *Engine) AgentReconcile(a updateprotocol.Actor) (any, error) {
	entries, err := os.ReadDir(filepath.Join(e.Store.root, "operations"))
	if os.IsNotExist(err) {
		return map[string]bool{"found": false}, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		o, err := e.load(entry.Name())
		if err != nil {
			return nil, err
		}
		if o.Actor.GrantID == a.GrantID && o.Actor.ID == a.ID && ((a.AgentOperationID != "" && o.Actor.AgentOperationID == a.AgentOperationID) || (a.AgentPlanID != "" && o.Actor.AgentPlanID == a.AgentPlanID)) {
			return map[string]any{"found": true, "operation": o}, nil
		}
	}
	return map[string]bool{"found": false}, nil
}

func (e *Engine) budget(a updateprotocol.Actor, r updatefeed.Release, amount int64, probe bool) error {
	e.budgetMu.Lock()
	defer e.budgetMu.Unlock()
	return e.budgetLocked(a, r, amount, probe)
}
func (e *Engine) reserveDownload(a updateprotocol.Actor, r updatefeed.Release) (int64, error) {
	e.budgetMu.Lock()
	defer e.budgetMu.Unlock()
	limit := e.Profile.Policy.MaxDownloadBytes
	if limit <= 0 {
		limit = e.Policy().MaxDownloadBytes
	}
	if a.GrantID != "" {
		var used struct {
			Download int64 `json:"download"`
			Probe    int64 `json:"probe"`
		}
		if err := e.Store.Read("budgets/"+digest([]byte(a.GrantID))+".json", &used); err != nil && !os.IsNotExist(err) {
			return 0, err
		}
		if a.UpdateScope == nil {
			return 0, fault("AUTH_STALE")
		}
		remaining := a.UpdateScope.MaxDownloadBytes - used.Download
		if remaining < limit {
			limit = remaining
		}
		if limit <= 0 {
			return 0, fault("AUTH_STALE")
		}
	}
	return limit, e.budgetLocked(a, r, limit, false)
}
func (e *Engine) networkDownload(ctx context.Context, r updatefeed.Release, dest string, a updateprotocol.Actor) (updatefeed.Bundle, error) {
	limit, err := e.reserveDownload(a, r)
	if err != nil {
		return updatefeed.Bundle{}, err
	}
	bounded, ok := e.Feed.(interface {
		DownloadWithBudget(context.Context, string, string, int64) (updatefeed.Bundle, error)
	})
	var bundle updatefeed.Bundle
	if expected, exact := e.Feed.(interface {
		DownloadExpectedWithBudget(context.Context, string, string, string, int64) (updatefeed.Bundle, error)
	}); exact {
		bundle, err = expected.DownloadExpectedWithBudget(ctx, r.ID, r.ManifestDigest, dest, limit)
	} else if ok {
		bundle, err = bounded.DownloadWithBudget(ctx, r.ID, dest, limit)
	} else if a.GrantID == "" {
		bundle, err = e.Feed.Download(ctx, r.ID, dest)
	} else {
		return bundle, fault("AUTH_STALE")
	}
	if err == nil && a.GrantID != "" && bundle.DownloadedBytes >= 0 && bundle.DownloadedBytes <= limit {
		e.budgetMu.Lock()
		defer e.budgetMu.Unlock()
		var used struct {
			Download int64 `json:"download"`
			Probe    int64 `json:"probe"`
		}
		key := "budgets/" + digest([]byte(a.GrantID)) + ".json"
		if e.Store.Read(key, &used) == nil {
			used.Download -= limit - bundle.DownloadedBytes
			if saveErr := e.Store.Put(key, used); saveErr != nil {
				return bundle, saveErr
			}
		}
	}
	return bundle, err
}

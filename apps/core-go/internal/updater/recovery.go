package updater

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
)

type recoveryInput struct {
	OperationID       string `json:"operationId"`
	FailedOperationID string `json:"failedOperationId"`
	Mode              string `json:"mode"`
	EvidenceDigest    string `json:"evidenceDigest"`
	CheckpointDigest  string `json:"checkpointDigest"`
	LossWindowStart   string `json:"lossWindowStart,omitempty"`
	LossWindowEnd     string `json:"lossWindowEnd,omitempty"`
}

func (e *Engine) RecoveryPlan(ctx context.Context, a updateprotocol.Actor, raw json.RawMessage) (ActionPlan, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var in recoveryInput
	if json.Unmarshal(raw, &in) != nil || a.GrantID != "" || !contains([]string{"resume-precommit-recovery", "rollback-compatible-program", "restore-checkpoint"}, in.Mode) {
		return ActionPlan{}, fault("AUTH_STALE")
	}
	old, err := e.recoveryOperation(in.FailedOperationID, a)
	if err != nil {
		return ActionPlan{}, err
	}
	if old.Previous.Generation == "" {
		return ActionPlan{}, fault("RECOVERY_REQUIRED")
	}
	if in.Mode == "resume-precommit-recovery" && !e.canResumeRecovery(old) {
		return ActionPlan{}, fault("RECOVERY_REQUIRED")
	}
	if in.Mode == "rollback-compatible-program" && !e.compatibleRollback(old) {
		return ActionPlan{}, fault("UPDATE_INCOMPATIBLE")
	}
	snapshot, _ := json.Marshal(old)
	in.EvidenceDigest = digest(snapshot)
	if in.Mode == "restore-checkpoint" {
		data, err := e.Store.Bytes("checkpoints/" + old.OperationID + "/manifest.json")
		if err != nil {
			return ActionPlan{}, fault("RECOVERY_REQUIRED")
		}
		in.CheckpointDigest = digest(data)
		in.LossWindowStart = old.CreatedAt
		in.LossWindowEnd = e.now()
	}
	payload, _ := json.Marshal(in)
	var explained map[string]any
	_ = json.Unmarshal(payload, &explained)
	if in.Mode == "restore-checkpoint" {
		explained["changes"] = "恢复更新前的数据库与配置"
		explained["backupImpact"] = "将保留当前现场；恢复后可能失去 " + in.LossWindowStart + " 至 " + in.LossWindowEnd + " 的业务变更，并需在服务器重新确认恢复登录"
	} else {
		explained["changes"] = "恢复此前登记的程序版本"
		explained["backupImpact"] = "保留当前业务数据与本次恢复前的完整快照"
	}
	explained["maintenance"] = "恢复期间暂停管理写入与任务执行"
	payload, _ = json.Marshal(explained)
	plan, err := e.actionPlanLocked(ctx, "recovery", a, payload)
	if err != nil {
		return plan, err
	}
	return plan, nil
}
func (e *Engine) compatibleRollback(o Operation) bool {
	if !o.Committed || o.Previous.Generation == "" {
		return false
	}
	var p Plan
	raw, err := e.Store.Bytes("plans/" + o.PlanID + "/plan.json")
	return err == nil && json.Unmarshal(raw, &p) == nil && contains(p.Release.RollbackVersions, o.Previous.Version)
}
func (e *Engine) runRecovery(ctx context.Context, o *Operation, old Operation, mode, checkpointDigest string) error {
	if mode == "resume-precommit-recovery" {
		var marker any
		if !e.canResumeRecovery(old) || old.Committed || e.Store.Read("operations/"+old.OperationID+"/committed.json", &marker) == nil {
			return fault("RECOVERY_REQUIRED")
		}
		o.Previous = old.Previous
		o.Candidate = old.Candidate
		if err := e.rollback(ctx, o); err != nil {
			return err
		}
		return e.completeRecovery(old.OperationID, o.OperationID)
	}
	runtime, ok := e.Runtime.(interface {
		RecoveryCandidate(context.Context, Generation, Generation, string, string, bool) (Generation, error)
	})
	if !ok {
		return errors.New("recovery runtime unavailable")
	}
	var active Generation
	if err := e.Store.Read("active.json", &active); err != nil {
		return err
	}
	o.Previous = active
	if mode == "rollback-compatible-program" && (!e.compatibleRollback(old) || active.Generation != old.Candidate.Generation) {
		return fault("UPDATE_INCOMPATIBLE")
	}
	if mode == "restore-checkpoint" {
		raw, err := e.Store.Bytes("checkpoints/" + old.OperationID + "/manifest.json")
		if err != nil || digest(raw) != checkpointDigest {
			return fault("PLAN_STALE")
		}
	}
	if err := e.step(o, "draining"); err != nil {
		return err
	}
	if err := e.Store.Put("maintenance.json", map[string]any{"operationId": o.OperationID, "generation": active.Generation, "maintenance": true, "committed": false}); err != nil {
		return err
	}
	if err := e.Runtime.Drain(ctx, o.OperationID, o.Actor); err != nil {
		return err
	}
	if err := e.step(o, "stopping"); err != nil {
		return err
	}
	if err := e.Runtime.Stop(ctx, active); err != nil {
		return err
	}
	if err := e.step(o, "checkpointing"); err != nil {
		return err
	}
	checkpoint, err := e.Runtime.Checkpoint(ctx, active, o.OperationID)
	if err != nil {
		return err
	}
	source := checkpoint
	if mode == "restore-checkpoint" {
		source = filepath.Join(e.Store.root, "checkpoints", old.OperationID, "blog.sqlite")
	}
	o.Candidate, err = runtime.RecoveryCandidate(ctx, active, old.Previous, source, o.OperationID, mode == "restore-checkpoint")
	if err != nil {
		return err
	}
	if err = e.step(o, "validating"); err != nil {
		return err
	}
	if err = e.Runtime.Verify(ctx, o.Candidate); err != nil {
		return err
	}
	if err = e.step(o, "switching"); err != nil {
		return err
	}
	if err = e.Store.Put("active.json", o.Candidate); err != nil {
		return err
	}
	if err = e.Runtime.Start(ctx, o.Candidate); err != nil {
		return err
	}
	if err = e.Runtime.Verify(ctx, o.Candidate); err != nil {
		return err
	}
	if err = e.Store.Put("operations/"+o.OperationID+"/committed.json", map[string]any{"generation": o.Candidate.Generation, "at": e.now()}); err != nil {
		return err
	}
	o.Committed = true
	if err = e.step(o, "committed"); err != nil {
		return err
	}
	if err = e.Store.Put("maintenance.json", map[string]any{"generation": o.Candidate.Generation, "maintenance": false, "committed": true}); err != nil {
		return err
	}
	if err = e.Runtime.Open(ctx, o.Candidate); err != nil {
		return err
	}
	o.Result = map[string]any{"version": o.Candidate.Version, "generation": o.Candidate.Generation, "preservedCurrentData": mode == "rollback-compatible-program", "previousOperationId": old.OperationID}
	if err = e.step(o, "succeeded"); err != nil {
		return err
	}
	return e.completeRecovery(old.OperationID, o.OperationID)
}

func (e *Engine) recoverSourceCommit(o *Operation) error {
	result, ok := o.Result.(map[string]any)
	if !ok {
		return fault("RECOVERY_REQUIRED")
	}
	fromRevision, fromOK := result["fromProfileRevision"].(float64)
	toRevision, toOK := result["toProfileRevision"].(float64)
	fromDigest, fromDigestOK := result["fromProfileDigest"].(string)
	toDigest, toDigestOK := result["toProfileDigest"].(string)
	if !fromOK || !toOK || !fromDigestOK || !toDigestOK {
		return fault("RECOVERY_REQUIRED")
	}
	var active updatefeed.SourceProfile
	if err := e.Store.Read("source-profile.json", &active); err != nil {
		return fault("RECOVERY_REQUIRED")
	}
	activeDigest := sourceProfileDigest(active)
	switch {
	case int64(active.Revision) == int64(toRevision) && activeDigest == toDigest:
		raw, _ := json.Marshal(active)
		if err := e.Store.Put("source-profile-state.json", map[string]any{"revision": active.Revision, "digest": updatefeed.SHA256(raw)}); err != nil {
			return err
		}
		o.Phase = "succeeded"
		o.Error = nil
		o.RecoveryActions = []string{}
		return e.step(o, "succeeded")
	case int64(active.Revision) == int64(fromRevision) && activeDigest == fromDigest:
		o.Phase = "failed"
		o.Error = &updateprotocol.Error{Code: "SOURCE_UNAVAILABLE", Message: "来源切换未完成，继续使用原来源"}
		return e.save(o)
	default:
		return fault("RECOVERY_REQUIRED")
	}
}

func (e *Engine) pendingRecovery() bool {
	var startup struct {
		Resolved bool `json:"resolved"`
	}
	if e.Store.Read("startup-recovery-required.json", &startup) == nil && !startup.Resolved {
		return true
	}
	entries, err := os.ReadDir(filepath.Join(e.Store.root, "operations"))
	if err != nil {
		return !os.IsNotExist(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			o, err := e.load(entry.Name())
			if err != nil || o.Phase == "recovery_required" && !e.recoveryResolved(o.OperationID) {
				return true
			}
		}
	}
	return false
}
func validActionExpiry(p ActionPlan) bool {
	t, err := time.Parse(time.RFC3339, p.ExpiresAt)
	return err == nil && time.Now().Before(t)
}
func validOperationID(id string) bool { _, err := uuid.Parse(id); return err == nil }

func (e *Engine) recoveryResolved(id string) bool {
	var link struct {
		OperationID string `json:"operationId"`
	}
	if e.Store.Read("resolutions/"+id+".json", &link) != nil {
		return false
	}
	o, err := e.load(link.OperationID)
	return err == nil && contains([]string{"succeeded", "rolled_back"}, o.Phase)
}

func (e *Engine) canResumeRecovery(o Operation) bool {
	if o.Committed || o.Phase != "recovery_required" || e.recoveryResolved(o.OperationID) {
		return false
	}
	var g Generation
	if e.Store.Read("active.json", &g) != nil {
		return false
	}
	return g.Generation == o.Previous.Generation || g.Generation == o.Candidate.Generation
}

func (e *Engine) completeRecovery(previous, current string) error {
	if err := e.Store.Put("resolutions/"+previous+".json", map[string]string{"operationId": current}); err != nil {
		return err
	}
	return e.Store.Put("startup-recovery-required.json", map[string]any{"resolved": true, "operationId": current, "at": e.now()})
}

func (e *Engine) recoveryOperation(id string, a updateprotocol.Actor) (Operation, error) {
	if a.GrantID != "" {
		return Operation{}, fault("AUTH_STALE")
	}
	o, err := e.load(id)
	if err != nil {
		return o, err
	}
	if o.Actor.ID != a.ID {
		return Operation{}, fault("AUTH_STALE")
	}
	return o, nil
}

package updater

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"time"
)

type Diagnostic struct {
	DiagnosticID   string    `json:"diagnosticId"`
	EvidenceDigest string    `json:"evidenceDigest"`
	Operation      Operation `json:"operation"`
	AllowedActions []string  `json:"allowedActions"`
	ObservedAt     string    `json:"observedAt"`
	ExpiresAt      string    `json:"expiresAt"`
}
type diagnosticDisk struct {
	Diagnostic Diagnostic           `json:"diagnostic"`
	Actor      updateprotocol.Actor `json:"actor"`
}

func (e *Engine) Diagnose(id string, a updateprotocol.Actor) (Diagnostic, error) {
	o, err := e.Operation(id, a)
	if err != nil {
		return Diagnostic{}, err
	}
	allowed := []string{"reconcile-update"}
	if o.Kind == "download" && contains([]string{"failed", "cancelled"}, o.Phase) {
		allowed = append(allowed, "retry-download", "cleanup-operation-staging")
	}
	if o.Phase == "recovery_required" && !o.Committed && o.Previous.Generation != "" {
		allowed = append(allowed, "resume-precommit-recovery")
	}
	if o.Committed && o.Previous.Generation != "" {
		var p Plan
		raw, err := e.Store.Bytes("plans/" + o.PlanID + "/plan.json")
		if err == nil && json.Unmarshal(raw, &p) == nil && contains(p.Release.RollbackVersions, o.Previous.Version) {
			allowed = append(allowed, "rollback-compatible-program")
		}
	}
	raw, _ := json.Marshal(o)
	d := Diagnostic{DiagnosticID: uuid.NewString(), EvidenceDigest: digest(raw), Operation: o, AllowedActions: allowed, ObservedAt: e.now(), ExpiresAt: time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339)}
	return d, e.Store.Put("diagnostics/"+d.DiagnosticID+".json", diagnosticDisk{d, a})
}
func (e *Engine) RepairPlan(ctx context.Context, a updateprotocol.Actor, raw json.RawMessage) (ActionPlan, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var input struct {
		DiagnosticID    string `json:"diagnosticId"`
		EvidenceDigest  string `json:"evidenceDigest"`
		Action          string `json:"action"`
		HostOperationID string `json:"hostOperationId"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	if _, err := uuid.Parse(input.DiagnosticID); err != nil {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	var saved diagnosticDisk
	if err := e.Store.Read("diagnostics/"+input.DiagnosticID+".json", &saved); err != nil {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	d := saved.Diagnostic
	expiry, err := time.Parse(time.RFC3339, d.ExpiresAt)
	if err != nil || time.Now().After(expiry) || !sameAuthority(a, saved.Actor) || d.Operation.OperationID != input.HostOperationID || d.EvidenceDigest != input.EvidenceDigest || !contains(d.AllowedActions, input.Action) {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	if a.GrantID != "" && (a.UpdateScope == nil || !contains(a.UpdateScope.AllowedRepairActions, input.Action)) {
		return ActionPlan{}, fault("AUTH_STALE")
	}
	o, err := e.Operation(input.HostOperationID, a)
	if err != nil {
		return ActionPlan{}, err
	}
	current, _ := json.Marshal(o)
	if digest(current) != input.EvidenceDigest {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	return e.actionPlanLocked(ctx, "repair", a, raw)
}

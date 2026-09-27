package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
)

type testUpdateCaller struct {
	calls         []string
	revision      int
	planID        string
	applies       int
	reconcileKind string
}

func (c *testUpdateCaller) Call(_ context.Context, action string, actor updateprotocol.Actor, payload any) (json.RawMessage, error) {
	c.calls = append(c.calls, action)
	var out any
	switch action {
	case "status":
		out = map[string]any{"managed": true, "current": map[string]any{"generation": "g1", "schema": 12}, "sourceProfileRevision": c.revision, "sourceProfile": map[string]any{"id": "source-a", "revision": c.revision}, "releases": []any{map[string]any{"releaseId": "release-a", "kind": "system", "channel": "stable"}}}
	case "plan":
		out = map[string]any{"planId": c.planID, "digest": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "releaseId": "release-a", "version": "1.0.1", "sourceProfileRevision": c.revision, "blockers": []string{}, "changes": "升级"}
	case "apply":
		c.applies++
		if actor.GrantID == "" || actor.AgentPlanID == "" || actor.UpdateScope == nil {
			return nil, &updateprotocol.Error{Code: "AUTH_STALE", Message: "missing authorization"}
		}
		out = map[string]any{"operation": map[string]any{"operationId": actor.AgentOperationID, "phase": "draining"}}
	case "agent-reconcile":
		out = map[string]any{"found": false}
		if c.reconcileKind != "" {
			out = map[string]any{"found": true, "operation": map[string]any{"kind": c.reconcileKind, "phase": "completed"}}
		}
	case "progress-grant":
		out = map[string]any{"operationId": payload.(map[string]any)["operationId"], "capability": "private-derived-test-capability"}
	default:
		out = map[string]any{}
	}
	return json.Marshal(out)
}
func grantUpdates(t *testing.T, a *App, p *security.Principal) {
	t.Helper()
	row, e := a.DB.One(t.Context(), "SELECT grant_json FROM agent_grants WHERE id=?", p.AgentGrantID)
	if e != nil {
		t.Fatal(e)
	}
	var g security.AgentGrant
	_ = json.Unmarshal([]byte(row.String("grant_json")), &g)
	g.UpdateScope = &security.UpdateScope{SourceIDs: []string{"source-a"}, ReleaseKinds: []string{"system", "theme"}, Channels: []string{"stable"}, MaxDownloadBytes: 1 << 30, MaxProbeBytes: 1 << 20, AllowedRepairActions: []string{"reconcile-update"}}
	b, _ := json.Marshal(g)
	managementExec(t, a, "UPDATE agent_grants SET grant_json=? WHERE id=?", string(b), p.AgentGrantID)
}
func TestAgentUpdateRequiresFreshApprovedPlanAndCarriesHostDelegation(t *testing.T) {
	a, p, owner := managementFixture(t)
	grantUpdates(t, a, p)
	caller := &testUpdateCaller{revision: 1, planID: database.MustID()}
	a.options.Updates.Caller = caller
	a.registerAgentUpdates()
	result, e := managementInvoke(t, a, p, "updates.apply.plan", map[string]any{"operationId": database.MustID(), "releaseId": "release-a", "baseGeneration": "g1", "sourceProfileRevision": 1})
	if e != nil {
		t.Fatal(e)
	}
	plan := result.(map[string]any)
	exec := map[string]any{"planId": plan["id"], "digest": plan["digest"]}
	if _, e = a.Agents.ExecutePlan(t.Context(), p, exec); e == nil {
		t.Fatal("unapproved update executed")
	}
	if _, e = a.updateAgentProgressGrant(t.Context(), p, map[string]any{"agentPlanId": plan["id"]}); e == nil {
		t.Fatal("unapproved progress reservation")
	}
	if _, e = a.Agents.Decide(t.Context(), owner, plan["id"].(string), plan["digest"].(string), true); e != nil {
		t.Fatal(e)
	}
	caller.revision = 2
	if _, e = a.Agents.ExecutePlan(t.Context(), p, exec); e == nil {
		t.Fatal("source change reused approval")
	}
	if caller.applies != 0 {
		t.Fatal("stale apply dispatched")
	}
	caller.revision = 1
	if _, e = a.Agents.ExecutePlan(t.Context(), p, exec); e != nil {
		t.Fatal(e)
	}
	if caller.applies != 1 {
		t.Fatal("missing exact host delegation")
	}
	row, e := a.DB.One(t.Context(), "SELECT * FROM update_audit_links WHERE agent_plan_id=?", plan["id"])
	if e != nil || row == nil {
		t.Fatal("host link not persisted")
	}
}
func TestAgentCannotProbeProposedSourceOrExceedScope(t *testing.T) {
	a, p, _ := managementFixture(t)
	a.options.Updates.Caller = &testUpdateCaller{revision: 1, planID: database.MustID()}
	grantUpdates(t, a, p)
	for _, m := range []map[string]any{{"candidate": map[string]any{"baseUrl": "https://example.org"}}, {"profileId": "source-other", "maxProbeBytes": 1}, {"profileId": "source-a", "maxProbeBytes": 2 << 20}} {
		if e := a.agentUpdateGuard(t.Context(), p, m, "source-probe"); e == nil {
			t.Fatal("unapproved or over-budget network probe", m)
		}
	}
	if e := a.agentUpdateGuard(t.Context(), p, map[string]any{"profileId": "source-a", "maxProbeBytes": 1024}, "source-probe"); e != nil {
		t.Fatal(e)
	}
}
func TestUpdateRouteCapabilitiesAreExplicit(t *testing.T) {
	a, _, owner := managementFixture(t)
	for _, route := range [][2]string{{"GET", "updates/status"}, {"POST", "updates/apply"}, {"GET", "theme-updates"}, {"POST", "updates/sources/probe"}, {"GET", "theme-updates/operations/one"}} {
		if e := a.Security.AuthorizeRoute(t.Context(), owner, route[0], "/api/admin/"+route[1]); e != nil {
			t.Fatalf("%v: %v", route, e)
		}
	}
	if e := a.Security.AuthorizeRoute(t.Context(), owner, "POST", "/api/admin/updates/arbitrary-shell"); e == nil {
		t.Fatal("undeclared update route allowed")
	}
}

func TestAgentUpdateReconcileRechecksOriginalOAuthScope(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved-plan", true: "plan-absent-after-rollback"}[missing], func(t *testing.T) {
			a, p, _ := managementFixture(t)
			grantUpdates(t, a, p)
			caller := &testUpdateCaller{revision: 1, planID: database.MustID(), reconcileKind: "apply"}
			a.options.Updates.Caller = caller
			a.registerAgentUpdates()
			result, e := managementInvoke(t, a, p, "updates.apply.plan", map[string]any{"operationId": database.MustID(), "releaseId": "release-a", "baseGeneration": "g1", "sourceProfileRevision": 1})
			if e != nil {
				t.Fatal(e)
			}
			plan := result.(map[string]any)
			input := map[string]any{"planId": plan["id"], "digest": plan["digest"]}
			if missing {
				managementExec(t, a, "DELETE FROM agent_plans WHERE id=?", plan["id"])
			}
			narrow := *p
			narrow.AgentOAuthScopes = []string{"plans.execute"}
			if _, found, e := a.reconcileAgentUpdate(t.Context(), &narrow, input); e == nil || found {
				t.Fatal("narrow OAuth scope received original update receipt")
			}
			if _, found, e := a.reconcileAgentUpdate(t.Context(), p, input); e != nil || !found {
				t.Fatalf("authorized reconciliation unavailable: %v", e)
			}
		})
	}
}

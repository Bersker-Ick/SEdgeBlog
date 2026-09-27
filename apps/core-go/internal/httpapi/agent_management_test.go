package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/analytics"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/interactions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/operations"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

func managementFixture(t *testing.T) (*App, *security.Principal, *security.Principal) {
	t.Helper()
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "management.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	_, e = db.Exec(ctx, "INSERT INTO admins VALUES('owner','synthetic-unused')")
	if e != nil {
		t.Fatal(e)
	}
	sec, e := security.Register(http.NewServeMux(), db, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	owner, e := sec.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	a := &App{DB: db, Security: sec}
	a.Agents = agentapi.New(db, sec)
	a.Analytics = &analytics.Service{DB: db, Security: sec}
	a.Interactions = &interactions.Service{DB: db, Security: sec}
	a.Operations = &operations.Service{DB: db, Security: sec}
	a.Extensions = &extensions.Service{DB: db, Security: sec}
	a.registerAgentManagement()
	names := []string{}
	for _, op := range contracts.AgentOperations() {
		names = append(names, op.Name)
	}
	g := security.AgentGrant{ID: database.MustID(), Name: "synthetic", Operations: names, ContentScope: "all", ContentIDs: []string{}, TargetIDs: []string{"target-a", "target-b"}, StoragePolicyIDs: []string{"local"}, MaxBatchItems: 100, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
	instance, e := db.One(ctx, "SELECT instance_id FROM ops_settings WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(g)
	managementExec(t, a, "INSERT INTO agent_grants(id,account_id,instance_id,grant_json,security_version,permissions_version,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?)", g.ID, owner.AccountID, instance.String("instance_id"), string(raw), owner.SecurityVersion, owner.PermissionsVersion, database.Now(), g.ExpiresAt)
	machine := *owner
	machine.AgentGrantID = g.ID
	owner.TokenHash = "synthetic-browser-session"
	stamp := database.Now()
	expiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	managementExec(t, a, "INSERT INTO sessions VALUES(?,?,?,?)", owner.TokenHash, owner.Username, "synthetic-csrf", expiry)
	managementExec(t, a, "INSERT INTO session_security VALUES(?,?,?,?,?,?,?,?)", owner.TokenHash, "password", stamp, stamp, owner.SecurityVersion, owner.PermissionsVersion, "synthetic-browser", owner.AccountID)
	return a, &machine, owner
}
func TestAgentStorageProbeApprovalReceiptAndCleanupScope(t *testing.T) {
	a, p, browser := managementFixture(t)
	a.Storage = storage.New(a.DB, a.Security, storage.Options{})
	managementExec(t, a, `INSERT INTO storage_policies VALUES('local','本地','local-bundle',1,1,'["owner"]','["image"]')`)
	managementExec(t, a, `INSERT INTO storage_policy_revisions VALUES('local',1,'{"publicBaseUrl":"/_media"}','local-identity',?)`, database.Now())
	ctx := context.Background()
	operationID := database.MustID()
	result, e := managementInvoke(t, a, p, "storage.probe.plan", map[string]any{"operationId": operationID, "id": "local", "mode": "write"})
	if e != nil {
		t.Fatal(e)
	}
	plan := result.(map[string]any)
	exec := map[string]any{"planId": plan["id"], "digest": plan["digest"]}
	if _, e = a.Agents.ExecutePlan(ctx, p, exec); e == nil {
		t.Fatal("unapproved probe executed")
	}
	if _, e = a.Agents.Decide(ctx, browser, plan["id"].(string), plan["digest"].(string), true); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Agents.ExecutePlan(ctx, p, exec); e != nil {
		t.Fatal(e)
	}
	result, e = managementInvoke(t, a, p, "storage.probe.get", map[string]any{"id": operationID})
	if e != nil {
		t.Fatal(e)
	}
	if result.(map[string]any)["result"].(map[string]any)["ok"] != true {
		t.Fatalf("local result %v", result)
	}
	managementExec(t, a, "INSERT INTO storage_policy_probes(actor_id,operation_id,request_hash,binding,object_key,expected,state,result) VALUES(?,?,'synthetic','{}','private-object-key','{}','cleanup',?)", p.AccountID, operationID, `{"ok":true,"message":"stored successful probe before failed cleanup"}`)
	result, e = managementInvoke(t, a, p, "storage.probe.get", map[string]any{"id": operationID})
	if e != nil {
		t.Fatal(e)
	}
	encoded, _ := json.Marshal(result)
	if result.(map[string]any)["result"].(map[string]any)["ok"] != false || strings.Contains(string(encoded), "private-object") || strings.Contains(string(encoded), "successful probe") {
		t.Fatalf("cleanup falsely successful or leaked %s", encoded)
	}
	managementExec(t, a, "UPDATE storage_policy_probes SET state='reserved' WHERE operation_id=?", operationID)
	if _, e = managementInvoke(t, a, p, "storage.probe.resume", map[string]any{"operationId": database.MustID(), "probeOperationId": operationID}); e == nil {
		t.Fatal("resume started pending upload")
	}
	managementExec(t, a, "UPDATE agent_plans SET grant_id='another-grant' WHERE id=?", plan["id"])
	if _, e = managementInvoke(t, a, p, "storage.probe.get", map[string]any{"id": operationID}); e == nil {
		t.Fatal("other grant probe readable")
	}
	if _, e = managementInvoke(t, a, p, "storage.probe.resume", map[string]any{"operationId": database.MustID(), "probeOperationId": operationID}); e == nil {
		t.Fatal("other grant probe resumable")
	}
}
func managementExec(t *testing.T, a *App, q string, args ...any) {
	t.Helper()
	if _, e := a.DB.Exec(context.Background(), q, args...); e != nil {
		t.Fatal(e)
	}
}
func managementInvoke(t *testing.T, a *App, p *security.Principal, name string, m map[string]any) (any, error) {
	t.Helper()
	b, _ := json.Marshal(m)
	return a.Agents.Invoke(context.Background(), p, name, b)
}
func managementContent(t *testing.T, a *App, p *security.Principal) string {
	id := database.MustID()
	managementExec(t, a, "INSERT INTO contents(id,path,revision,updated_at) VALUES(?,?,1,?)", id, id, database.Now())
	managementExec(t, a, "INSERT INTO content_ownership VALUES(?,?)", id, p.AccountID)
	return id
}
func managementComment(t *testing.T, a *App, subject, status, body string) string {
	id := database.MustID()
	managementExec(t, a, "INSERT INTO comments VALUES(?,?,NULL,'private-actor','private-name','private@example.invalid','https://private.invalid',?,?,0,?)", id, subject, body, status, database.Now())
	return id
}
func managementScope(t *testing.T, a *App, p *security.Principal, ids []string) {
	value, e := a.Security.AgentGrantFor(context.Background(), p)
	if e != nil {
		t.Fatal(e)
	}
	g := value.(*security.AgentGrant)
	g.ContentScope = "selected"
	g.ContentIDs = ids
	raw, _ := json.Marshal(g)
	managementExec(t, a, "UPDATE agent_grants SET grant_json=? WHERE id=?", string(raw), g.ID)
}
func TestAgentCommentsFilterBeforePaginationAndNeverExposeContactMetadata(t *testing.T) {
	a, p, _ := managementFixture(t)
	allowed, hidden := managementContent(t, a, p), managementContent(t, a, p)
	managementComment(t, a, allowed, "pending", "allowed comment")
	managementComment(t, a, hidden, "pending", "hidden comment")
	managementScope(t, a, p, []string{allowed})
	result, e := managementInvoke(t, a, p, "comments.list", map[string]any{"page": 1, "pageSize": 1})
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(result)
	encoded := string(raw)
	if !strings.Contains(encoded, "allowed comment") || strings.Contains(encoded, "hidden comment") || strings.Contains(encoded, "private") {
		t.Fatalf("bad projection %s", encoded)
	}
	m := result.(map[string]any)
	if m["total"] != int64(1) {
		t.Fatalf("total leaked hidden rows: %v", m["total"])
	}
}
func TestAgentModerationApprovalUsesActualBeforeAndRejectsChangedComment(t *testing.T) {
	a, p, browser := managementFixture(t)
	subject := managementContent(t, a, p)
	id := managementComment(t, a, subject, "pending", "original content")
	result, e := managementInvoke(t, a, p, "comments.moderate.plan", map[string]any{"operationId": database.MustID(), "ids": []string{id}, "status": "approved"})
	if e != nil {
		t.Fatal(e)
	}
	plan := result.(map[string]any)
	raw, _ := json.Marshal(plan)
	if !strings.Contains(string(raw), "original content") {
		t.Fatal("plan omitted actual before")
	}
	row, e := a.DB.One(context.Background(), "SELECT status FROM comments WHERE id=?", id)
	if e != nil || row.String("status") != "pending" {
		t.Fatal("plan mutated comment before consent")
	}
	managementExec(t, a, "UPDATE comments SET body='new content' WHERE id=?", id)
	if _, e = a.Agents.Decide(context.Background(), browser, plan["id"].(string), plan["digest"].(string), true); e == nil {
		t.Fatal("changed comment plan approved")
	}
}
func TestAgentApprovedModerationExecutesAndUnapprovedCannot(t *testing.T) {
	a, p, browser := managementFixture(t)
	subject := managementContent(t, a, p)
	id := managementComment(t, a, subject, "pending", "original")
	result, e := managementInvoke(t, a, p, "comments.moderate.plan", map[string]any{"operationId": database.MustID(), "ids": []string{id}, "status": "approved"})
	if e != nil {
		t.Fatal(e)
	}
	plan := result.(map[string]any)
	execution := map[string]any{"planId": plan["id"], "digest": plan["digest"]}
	if _, e = a.Agents.ExecutePlan(context.Background(), p, execution); e == nil {
		t.Fatal("unapproved plan executed")
	}
	if _, e = a.Agents.Decide(context.Background(), browser, plan["id"].(string), plan["digest"].(string), true); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Agents.ExecutePlan(context.Background(), p, execution); e != nil {
		t.Fatal(e)
	}
	row, e := a.DB.One(context.Background(), "SELECT status FROM comments WHERE id=?", id)
	if e != nil || row.String("status") != "approved" {
		t.Fatal("approved operation not executed")
	}
}
func TestAgentPublicHideRequiresAllExistingTargetsAndFreezesBindings(t *testing.T) {
	a, p, _ := managementFixture(t)
	subject := managementContent(t, a, p)
	id := managementComment(t, a, subject, "approved", "published")
	a.options.ProviderTargets = []providers.Target{{ID: "target-a"}, {ID: "target-b"}}
	release := database.MustID()
	managementExec(t, a, "INSERT INTO releases(id,generation,bundle,created_at,targets) VALUES(?,1,'{}',?,'[]')", release, database.Now())
	for _, target := range []string{"target-a", "target-b"} {
		managementExec(t, a, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,1,'succeeded')", database.MustID(), release, target)
	}
	p.AgentOperation = "comments.moderate.plan"
	m := map[string]any{"ids": []string{id}, "status": "hidden", "targets": []string{"target-a"}}
	if _, e := a.agentModerationFingerprint(context.Background(), p, m); e == nil {
		t.Fatal("partial targets accepted")
	}
	m["targets"] = []string{"target-a", "target-b"}
	if _, e := a.agentModerationFingerprint(context.Background(), p, m); e != nil {
		t.Fatal(e)
	}
}
func TestAgentManagementReadQueriesAndScopedAnalytics(t *testing.T) {
	a, p, _ := managementFixture(t)
	allowed, hidden := managementContent(t, a, p), managementContent(t, a, p)
	managementScope(t, a, p, []string{allowed})
	today := time.Now().UTC().Format("2006-01-02")
	managementExec(t, a, "INSERT INTO analytics_daily VALUES(?,?,?,'pageview','private-referrer',3)", today, allowed, "/allowed")
	managementExec(t, a, "INSERT INTO analytics_daily VALUES(?,?,?,'pageview','private-referrer',90)", today, hidden, "/private")
	value, e := managementInvoke(t, a, p, "analytics.query", map[string]any{"days": 30})
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(value)
	if strings.Contains(string(raw), hidden) || strings.Contains(string(raw), "private-referrer") {
		t.Fatalf("analytics scope leak %s", raw)
	}
	var report struct {
		Totals []struct {
			Count int `json:"count"`
		} `json:"totals"`
	}
	if e = json.Unmarshal(raw, &report); e != nil || len(report.Totals) != 1 || report.Totals[0].Count != 3 {
		t.Fatalf("analytics included out-of-scope counts: %s", raw)
	}
	for _, name := range []string{"themes.list", "settings.get", "storage.list", "extensions.list", "backups.list", "alerts.list", "team.list", "sessions.list"} {
		t.Run(name, func(t *testing.T) {
			if _, e := managementInvoke(t, a, p, name, map[string]any{}); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestAgentRoleChangeRejectsOwnerAndRevokesChangedMember(t *testing.T) {
	a, p, browser := managementFixture(t)
	_, e := managementInvoke(t, a, p, "team.role.plan", map[string]any{"operationId": database.MustID(), "id": p.AccountID, "role": "author", "basePermissionsVersion": p.PermissionsVersion})
	if e == nil {
		t.Fatal("owner role mutation allowed")
	}
	managementExec(t, a, "INSERT INTO admins VALUES('member','synthetic-unused')")
	member, e := a.Security.ResolveActor(context.Background(), "member")
	if e != nil {
		t.Fatal(e)
	}
	value, e := managementInvoke(t, a, p, "team.role.plan", map[string]any{"operationId": database.MustID(), "id": member.AccountID, "role": "author", "basePermissionsVersion": member.PermissionsVersion})
	if e != nil {
		t.Fatal(e)
	}
	plan := value.(map[string]any)
	if _, e = a.Agents.Decide(context.Background(), browser, plan["id"].(string), plan["digest"].(string), true); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Agents.ExecutePlan(context.Background(), p, map[string]any{"planId": plan["id"], "digest": plan["digest"]}); e != nil {
		t.Fatal(e)
	}
	row, e := a.DB.One(context.Background(), "SELECT role,permissions_version FROM account_profiles WHERE account_id=?", member.AccountID)
	if e != nil || row.String("role") != "author" || row.Int("permissions_version") != member.PermissionsVersion+1 {
		t.Fatal("role/version not changed")
	}
	if _, e = a.Security.Recheck(context.Background(), member); e == nil {
		t.Fatal("prior actor still authorized")
	}
}

func TestAgentPluginUpdateDoesNotClearHiddenConfiguration(t *testing.T) {
	a, p, browser := managementFixture(t)
	plugins, e := a.Extensions.ListPlugins(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	_ = plugins
	row, e := a.DB.One(context.Background(), "SELECT settings FROM plugins WHERE id='mail'")
	if e != nil {
		t.Fatal(e)
	}
	var settings map[string]any
	_ = json.Unmarshal([]byte(row.String("settings")), &settings)
	settings["from"] = "private-sender@example.invalid"
	raw, _ := json.Marshal(settings)
	managementExec(t, a, "UPDATE plugins SET settings=? WHERE id='mail'", string(raw))
	plugin, e := a.Extensions.Plugin(context.Background(), "mail")
	if e != nil {
		t.Fatal(e)
	}
	value, e := managementInvoke(t, a, p, "extensions.configure.plan", map[string]any{"operationId": database.MustID(), "id": "mail", "update": map[string]any{"baseRevision": plugin.Revision, "enabled": false, "settings": map[string]any{"title": "updated"}}})
	if e != nil {
		t.Fatal(e)
	}
	plan := value.(map[string]any)
	encoded, _ := json.Marshal(plan)
	if strings.Contains(string(encoded), "private-sender") {
		t.Fatal("plan leaked hidden sender")
	}
	if _, e = a.Agents.Decide(context.Background(), browser, plan["id"].(string), plan["digest"].(string), true); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Agents.ExecutePlan(context.Background(), p, map[string]any{"planId": plan["id"], "digest": plan["digest"]}); e != nil {
		t.Fatal(e)
	}
	plugin, e = a.Extensions.Plugin(context.Background(), "mail")
	if e != nil || plugin.Settings["from"] != "private-sender@example.invalid" || plugin.Settings["title"] != "updated" {
		t.Fatal("hidden sender was cleared")
	}
}

func TestAgentPreviewAndExtensionJobsRequireOwnGrant(t *testing.T) {
	a, p, _ := managementFixture(t)
	ctx := context.Background()
	id := database.MustID()
	for _, op := range []string{"themes.preview.get", "extensions.job.get"} {
		if _, e := managementInvoke(t, a, p, op, map[string]any{"id": id}); e == nil {
			t.Fatalf("unowned %s readable", op)
		}
	}
	managementExec(t, a, "INSERT INTO agent_job_grants(kind,job_id,grant_id,operation) VALUES('theme-preview',?,'other-grant','themes.preview')", id)
	p.AgentOperation = "themes.preview.get"
	if _, e := a.agentPreviewRow(ctx, p, id); e == nil {
		t.Fatal("other grant preview readable")
	}
}

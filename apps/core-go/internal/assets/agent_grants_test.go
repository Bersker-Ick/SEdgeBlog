package assets

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"testing"
	"time"
)

func TestRevokedAgentAssetNeverInvokesExecutor(t *testing.T) {
	ctx := context.Background()
	s, p, ex := newAssetFixture(t)
	s.Security.SetAgentOperations([]security.AgentOperationPermission{{Name: "media.upload", Capability: "media.write", AllowedCapabilities: []string{"media.read"}}})
	p.AgentGrantID = database.MustID()
	p.AgentOperation = "media.upload"
	p.TokenHash = ""
	g := security.AgentGrant{ID: p.AgentGrantID, Name: "synthetic", Operations: []string{"media.upload"}, ContentScope: "all", MaxUploadBytes: 1024 * 1024, MaxBatchItems: 5, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
	payload, _ := json.Marshal(g)
	_, e := s.DB.Exec(ctx, "INSERT INTO agent_grants(id,account_id,instance_id,grant_json,security_version,permissions_version,created_at,expires_at) SELECT ?,?,instance_id,?,?,?,?,? FROM ops_settings WHERE id=1", g.ID, p.AccountID, string(payload), p.SecurityVersion, p.PermissionsVersion, database.Now(), g.ExpiresAt)
	if e != nil {
		t.Fatal(e)
	}
	receipt := uploadPDF(t, s, p, []byte("%PDF-1.7\nSynthetic upload bytes\n%%EOF\n"))
	if _, e = s.DB.Exec(ctx, "UPDATE agent_grants SET revoked_at=? WHERE id=?", database.Now(), g.ID); e != nil {
		t.Fatal(e)
	}
	ran, e := s.RunJob(ctx, receipt["jobId"].(string))
	if e != nil || !ran {
		t.Fatal(ran, e)
	}
	if ex.calls["inspect"] != 0 || ex.calls["scan"] != 0 {
		t.Fatal("revoked delegation invoked executor", ex.calls)
	}
	row, e := s.DB.One(ctx, "SELECT state FROM asset_jobs WHERE id=?", receipt["jobId"])
	if e != nil || row.String("state") != "failed" {
		t.Fatal(row, e)
	}
}

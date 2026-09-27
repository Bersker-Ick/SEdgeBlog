package operations

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"testing"
	"time"
)

func TestRevokedAgentBackupDoesNotProduceArchive(t *testing.T) {
	ctx := context.Background()
	s, p := fixture(t)
	s.Security.SetAgentOperations([]security.AgentOperationPermission{{Name: "backup.create", Capability: "backup.manage"}})
	p.AgentGrantID = database.MustID()
	p.AgentOperation = "backup.create"
	p.TokenHash = ""
	g := security.AgentGrant{ID: p.AgentGrantID, Name: "synthetic", Operations: []string{"backup.create"}, ContentScope: "all", MaxBatchItems: 5, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
	payload, _ := json.Marshal(g)
	_, e := s.DB.Exec(ctx, "INSERT INTO agent_grants(id,account_id,instance_id,grant_json,security_version,permissions_version,created_at,expires_at) SELECT ?,?,instance_id,?,?,?,?,? FROM ops_settings WHERE id=1", g.ID, p.AccountID, string(payload), p.SecurityVersion, p.PermissionsVersion, database.Now(), g.ExpiresAt)
	if e != nil {
		t.Fatal(e)
	}
	job, e := s.EnqueueBackup(ctx, p, database.MustID())
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE agent_grants SET revoked_at=? WHERE id=?", database.Now(), g.ID); e != nil {
		t.Fatal(e)
	}
	ran, e := s.RunOne(ctx, "synthetic", nil)
	if e != nil || !ran {
		t.Fatal(ran, e)
	}
	row, e := s.DB.One(ctx, "SELECT state,backup_id FROM ops_backups WHERE id=?", str(job, "id"))
	if e != nil || row.String("state") != "failed" || row.String("backup_id") != "" {
		t.Fatal(row, e)
	}
}

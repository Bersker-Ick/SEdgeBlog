package extensions

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"testing"
	"time"
)

func TestRevokedAgentFeedNeverRequestsNetwork(t *testing.T) {
	ctx := context.Background()
	s, p := fixture(t)
	enable(t, s, "feeds", nil)
	s.Security.SetAgentOperations([]security.AgentOperationPermission{{Name: "feeds.refresh", Capability: "settings.manage"}})
	p.AgentGrantID = database.MustID()
	p.AgentOperation = "feeds.refresh"
	g := security.AgentGrant{ID: p.AgentGrantID, Name: "synthetic", Operations: []string{"feeds.refresh"}, ContentScope: "all", MaxBatchItems: 5, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
	payload, _ := json.Marshal(g)
	_, e := s.DB.Exec(ctx, "INSERT INTO agent_grants(id,account_id,instance_id,grant_json,security_version,permissions_version,created_at,expires_at) SELECT ?,?,instance_id,?,?,?,?,? FROM ops_settings WHERE id=1", g.ID, p.AccountID, string(payload), p.SecurityVersion, p.PermissionsVersion, database.Now(), g.ExpiresAt)
	if e != nil {
		t.Fatal(e)
	}
	feed, e := s.SaveFeed(ctx, map[string]any{"title": "Synthetic", "url": "https://example.org/feed", "enabled": true}, "")
	if e != nil {
		t.Fatal(e)
	}
	job, e := s.QueueFeed(ctx, feed.String("id"), Identity{Actor: p})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE agent_grants SET revoked_at=? WHERE id=?", database.Now(), g.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE feed_sources SET next_fetch_at=? WHERE id=?", time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), feed.String("id")); e != nil {
		t.Fatal(e)
	}
	calls := 0
	s.Options.Request = func(context.Context, string, RequestOptions) (*Response, error) {
		calls++
		t.Error("revoked job reached network")
		return nil, nil
	}
	ran, e := s.RunOne(ctx, "synthetic", nil)
	if e != nil || !ran {
		t.Fatal(ran, e)
	}
	row, e := s.JobDetail(ctx, job["jobId"])
	if e != nil || row.String("state") != "failed" || calls != 0 {
		t.Fatal(row, e, calls)
	}
}

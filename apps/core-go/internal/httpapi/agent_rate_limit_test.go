package httpapi

import (
	"context"
	"testing"
	"time"
)

func TestAgentHTTPAndMCPSharePersistentRequestLimits(t *testing.T) {
	f := newAgentHTTPFixture(t)
	ctx := context.Background()
	grant, err := f.app.DB.One(ctx, "SELECT account_id FROM agent_grants WHERE id=?", f.grantID)
	if err != nil {
		t.Fatal(err)
	}
	accountKey := "agent:requests:account:" + grant.String("account_id")
	grantKey := "agent:requests:grant:" + f.grantID
	seed := func(key string, count int64, expires int64) {
		t.Helper()
		if _, err := f.app.DB.Exec(ctx, "INSERT OR REPLACE INTO rate_limits VALUES(?,?,?)", key, count, expires); err != nil {
			t.Fatal(err)
		}
	}
	checkLimited := func(method, path, token string, input any) {
		t.Helper()
		result := f.mustRequest(f.server.Client(), method, path, input, token, nil, 429)
		if result.header.Get("Retry-After") != "60" || result.header.Get("Cache-Control") != "no-store" {
			t.Fatalf("missing retry/cache headers: %v", result.header)
		}
	}
	end := time.Now().Add(time.Minute).UnixMilli()
	seed(grantKey, 1199, end)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/context", nil, f.token, nil, 200)
	checkLimited("POST", "/mcp", f.token, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "rate-test", "version": "1"}}})
	// A new PAT has its own grant budget, but shares the owner's account budget.
	_, otherToken := f.newGrant([]string{"context.get"}, "own", nil)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/context", nil, otherToken, nil, 200)
	seed(accountKey, 2399, end)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/context", nil, otherToken, nil, 200)
	checkLimited("GET", "/api/agent/v1/context", otherToken, nil)
	checkLimited("GET", "/api/agent/v1/context", f.token, nil)
	// Expiration renews the same persistent rows without changing any operations.
	seed(accountKey, 2400, time.Now().Add(-time.Second).UnixMilli())
	seed(grantKey, 1200, time.Now().Add(-time.Second).UnixMilli())
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/context", nil, f.token, nil, 200)
	for _, key := range []string{accountKey, grantKey} {
		row, err := f.app.DB.One(ctx, "SELECT count FROM rate_limits WHERE key=?", key)
		if err != nil || row.Int("count") != 1 {
			t.Fatalf("renewed budget %s: %v %v", key, row, err)
		}
	}
	row, err := f.app.DB.One(ctx, "SELECT count(*) AS n FROM agent_operations")
	if err != nil || row.Int("n") != 0 {
		t.Fatalf("rate checks changed operation receipts: %v %v", row, err)
	}
}

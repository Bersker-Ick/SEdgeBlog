package security

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func TestAgentNodeRestoreRevokesGoCredentials(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable")
	}
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "node_modules", "tsx", "package.json")); err != nil {
		t.Skip("Node development dependencies unavailable")
	}
	path := filepath.Join(t.TempDir(), "go.sqlite")
	db, err := database.Open(path, database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, err = db.Exec(ctx, `INSERT INTO agent_grants VALUES('g','a','i','hash','{}',1,1,'2026-01-01','2099-01-01',NULL);
INSERT INTO agent_oauth_sessions VALUES('s','access','r','{}',1);
INSERT INTO agent_oauth_consents VALUES('c','a','h','q','2099-01-01',NULL);
INSERT INTO agent_plans VALUES('pending','g','a','deploy','d','approved','{}','{}','f','2026-01-01','2099-01-01',NULL,NULL,NULL);
INSERT INTO agent_plans VALUES('done','g','a','deploy','d','executed','{}','{}','f','2026-01-01','2099-01-01',NULL,NULL,'{}');`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	script := `import {openDb} from './apps/server/src/db.ts';import {resetSecurityAfterRestore} from './apps/server/src/security.ts';const db=openDb(process.env.AGENT_RESTORE_TEST_DB);resetSecurityAfterRestore(db);db.close();`
	cmd := exec.CommandContext(runCtx, node, "--import", "tsx", "--input-type=module", "-e", script)
	cmd.Dir = repo
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "NODE_ENV=test", "AGENT_RESTORE_TEST_DB=" + path}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Node restore failed: %v %s", err, output)
	}
	db, err = database.Open(path, database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		"SELECT count(*) AS n FROM agent_grants WHERE revoked_at IS NULL",
		"SELECT count(*) AS n FROM agent_oauth_sessions",
		"SELECT count(*) AS n FROM agent_oauth_consents",
		"SELECT count(*) AS n FROM agent_plans WHERE id='pending' AND state!='revoked'",
		"SELECT count(*) AS n FROM agent_plans WHERE id='done' AND state!='executed'",
	} {
		row, err := db.One(ctx, query)
		if err != nil || row.Int("n") != 0 {
			t.Fatalf("restore invariant failed: %s: %v %v", query, row, err)
		}
	}
}

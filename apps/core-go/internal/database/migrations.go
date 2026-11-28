package database

import (
	"context"
	"errors"
)

const LatestGoSchema = 16

// Go-owned metadata is additive. The existing Node schema and historical
// revision/hash fields remain untouched so a controlled rollback retains writes.
func (s *Store) migrateGo(ctx context.Context, fresh bool) error {
	return s.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Exec(ctx, `CREATE TABLE IF NOT EXISTS go_schema_migrations(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)`); e != nil {
			return e
		}
		row, e := s.One(ctx, "SELECT max(version) version FROM go_schema_migrations")
		if e != nil {
			return e
		}
		if row.Int("version") > LatestGoSchema {
			return errors.New("database requires a newer Go core")
		}
		if row.Int("version") < 1 {
			if _, e = s.Exec(ctx, `
CREATE TABLE go_execution_state(id INTEGER PRIMARY KEY CHECK(id=1),epoch TEXT NOT NULL);
CREATE TABLE go_executor_tasks(
 id TEXT PRIMARY KEY,kind TEXT NOT NULL,input_path TEXT NOT NULL,input_digest TEXT NOT NULL,
 executor_digest TEXT NOT NULL,resource_revision TEXT NOT NULL,instance_id TEXT NOT NULL,epoch TEXT NOT NULL,
 attempt INTEGER NOT NULL CHECK(attempt>0),fence INTEGER NOT NULL CHECK(fence>0),
 execution_key TEXT NOT NULL UNIQUE,state TEXT NOT NULL,receipt TEXT,output_path TEXT,error_code TEXT,
 created_at TEXT NOT NULL,updated_at TEXT NOT NULL,acknowledged INTEGER NOT NULL DEFAULT 0);
CREATE INDEX go_executor_tasks_pending ON go_executor_tasks(state,created_at);
CREATE TABLE scan_policy_revisions(revision INTEGER PRIMARY KEY,enabled INTEGER NOT NULL CHECK(enabled IN(0,1)),actor_id TEXT,created_at TEXT NOT NULL);
CREATE TABLE scan_policy_state(id INTEGER PRIMARY KEY CHECK(id=1),revision INTEGER NOT NULL REFERENCES scan_policy_revisions(revision));
`); e != nil {
				return e
			}
			epoch, e := NewID()
			if e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_execution_state VALUES(1,?)", epoch); e != nil {
				return e
			}
			enabled := 1
			if fresh {
				enabled = 0
			}
			if _, e = s.Exec(ctx, "INSERT INTO scan_policy_revisions VALUES(1,?,NULL,?)", enabled, Now()); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO scan_policy_state VALUES(1,1)"); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(1,?)", Now()); e != nil {
				return e
			}
		}
		if row.Int("version") < 2 {
			if _, e = s.Exec(ctx, `CREATE TABLE scan_policy_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id))`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(2,?)", Now()); e != nil {
				return e
			}
		}
		if row.Int("version") < 3 {
			if _, e = s.Exec(ctx, `CREATE TABLE asset_scan_bindings(entity_type TEXT NOT NULL,entity_id TEXT NOT NULL,revision INTEGER NOT NULL REFERENCES scan_policy_revisions(revision),PRIMARY KEY(entity_type,entity_id));
CREATE TABLE asset_executor_jobs(asset_job_id TEXT NOT NULL,stage TEXT NOT NULL,execution_job_id TEXT NOT NULL REFERENCES go_executor_tasks(id),PRIMARY KEY(asset_job_id,stage));`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(3,?)", Now()); e != nil {
				return e
			}
		}
		if row.Int("version") < 4 {
			if _, e = s.Exec(ctx, `CREATE TABLE go_artifact_builds(output_dir TEXT PRIMARY KEY,bundle_sha256 TEXT NOT NULL,release_id TEXT NOT NULL,executor_task_id TEXT,created_at TEXT NOT NULL)`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(4,?)", Now()); e != nil {
				return e
			}
		}
		if row.Int("version") < 5 {
			if _, e = s.Exec(ctx, `CREATE TABLE go_render_cache(cache_key TEXT PRIMARY KEY,executor_task_id TEXT NOT NULL REFERENCES go_executor_tasks(id),created_at TEXT NOT NULL)`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(5,?)", Now()); e != nil {
				return e
			}
		}
		if row.Int("version") < 6 {
			if _, e = s.Exec(ctx, `ALTER TABLE go_executor_tasks ADD COLUMN upload_policy_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE go_executor_tasks ADD COLUMN secret_ref TEXT NOT NULL DEFAULT '';
CREATE TABLE go_upload_tasks(task_key TEXT PRIMARY KEY,executor_task_id TEXT NOT NULL REFERENCES go_executor_tasks(id),secret_ciphertext TEXT NOT NULL,secret_key_id TEXT NOT NULL,secret_expires_at TEXT NOT NULL,intent_digest TEXT NOT NULL,result_json TEXT,created_at TEXT NOT NULL);`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(6,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 7 {
			if _, e = s.Exec(ctx, `ALTER TABLE go_executor_tasks ADD COLUMN max_input_bytes INTEGER NOT NULL DEFAULT 0; ALTER TABLE go_executor_tasks ADD COLUMN max_output_bytes INTEGER NOT NULL DEFAULT 0;`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(7,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 8 {
			if _, e = s.Exec(ctx, `CREATE TABLE IF NOT EXISTS deployment_target_bindings(deployment_id TEXT PRIMARY KEY REFERENCES deployments(id),target_snapshot TEXT NOT NULL);
INSERT OR IGNORE INTO deployment_target_bindings(deployment_id,target_snapshot) SELECT d.id,p.target_snapshot FROM deployments d JOIN deployment_preflights p ON p.release_id=d.release_id AND p.target_id=d.target WHERE p.target_snapshot!='null';`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(8,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 9 {
			if _, e = s.Exec(ctx, `CREATE TABLE asset_rescan_jobs(id TEXT PRIMARY KEY,source_id TEXT NOT NULL REFERENCES asset_sources(id),actor_id TEXT NOT NULL,username TEXT NOT NULL,security_version INTEGER NOT NULL,permissions_version INTEGER NOT NULL,source_revision INTEGER NOT NULL,policy_revision INTEGER NOT NULL REFERENCES scan_policy_revisions(revision),source_sha256 TEXT NOT NULL,state TEXT NOT NULL,execution_job_id TEXT REFERENCES go_executor_tasks(id),result TEXT,error TEXT,lease_owner TEXT,lease_until INTEGER,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);
CREATE UNIQUE INDEX asset_rescan_active ON asset_rescan_jobs(source_id) WHERE state IN ('queued','scanning');`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(9,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 10 {
			if _, e = s.Exec(ctx, `CREATE TABLE go_executor_disposals(executor_task_id TEXT PRIMARY KEY REFERENCES go_executor_tasks(id) ON DELETE CASCADE,eligible_after INTEGER NOT NULL);
CREATE INDEX go_executor_disposals_due ON go_executor_disposals(eligible_after);`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(10,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 11 {
			if _, e = s.Exec(ctx, `CREATE TABLE agent_grants(id TEXT PRIMARY KEY,account_id TEXT NOT NULL,instance_id TEXT NOT NULL,token_hash TEXT UNIQUE,grant_json TEXT NOT NULL,security_version INTEGER NOT NULL,permissions_version INTEGER NOT NULL,created_at TEXT NOT NULL,expires_at TEXT NOT NULL,revoked_at TEXT);
CREATE INDEX agent_grants_account ON agent_grants(account_id);
CREATE TABLE agent_oauth_sessions(signature TEXT PRIMARY KEY,kind TEXT NOT NULL,request_id TEXT NOT NULL,payload TEXT NOT NULL,active INTEGER NOT NULL DEFAULT 1);
CREATE INDEX agent_oauth_requests ON agent_oauth_sessions(request_id,kind);
CREATE TABLE agent_oauth_consents(id TEXT PRIMARY KEY,account_id TEXT NOT NULL,session_hash TEXT NOT NULL,authorize_query TEXT NOT NULL,expires_at TEXT NOT NULL,consumed_at TEXT);
CREATE TABLE agent_operations(id TEXT NOT NULL,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,operation TEXT NOT NULL,request_hash TEXT NOT NULL,state TEXT NOT NULL,result_json TEXT,error_code TEXT,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,request_json TEXT NOT NULL DEFAULT '{}',PRIMARY KEY(grant_id,id));
CREATE INDEX agent_operations_account ON agent_operations(account_id,created_at);
CREATE TABLE agent_plans(id TEXT PRIMARY KEY,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,operation TEXT NOT NULL,digest TEXT NOT NULL,state TEXT NOT NULL,plan_json TEXT NOT NULL,input_json TEXT NOT NULL,fingerprint TEXT NOT NULL,created_at TEXT NOT NULL,expires_at TEXT NOT NULL,approved_at TEXT,executed_at TEXT,result_json TEXT);
CREATE INDEX agent_plans_account ON agent_plans(account_id,created_at);
CREATE TABLE agent_job_grants(kind TEXT NOT NULL,job_id TEXT NOT NULL,grant_id TEXT NOT NULL,operation TEXT NOT NULL,approval_id TEXT NOT NULL DEFAULT '',oauth_scopes TEXT,PRIMARY KEY(kind,job_id));
CREATE TABLE agent_diagnostics(id TEXT PRIMARY KEY,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,report_json TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE TABLE agent_candidates(id TEXT PRIMARY KEY,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,request_json TEXT NOT NULL,fingerprint TEXT NOT NULL,bundle_json TEXT NOT NULL,artifact_json TEXT,state TEXT NOT NULL,error_code TEXT,created_at TEXT NOT NULL,expires_at TEXT NOT NULL);`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(11,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 12 {
			if _, e = s.Exec(ctx, `CREATE TABLE update_audit_links(host_operation_id TEXT PRIMARY KEY,actor_id TEXT NOT NULL,grant_id TEXT NOT NULL,agent_operation_id TEXT NOT NULL,agent_plan_id TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE TABLE theme_update_plans(plan_id TEXT PRIMARY KEY,digest TEXT NOT NULL,actor_id TEXT NOT NULL,release_id TEXT NOT NULL,source_revision INTEGER NOT NULL,source_package_digest TEXT NOT NULL,source_config_revision INTEGER NOT NULL,theme_id TEXT NOT NULL);
CREATE TABLE theme_update_operations(operation_id TEXT PRIMARY KEY,actor_id TEXT NOT NULL,request_hash TEXT NOT NULL,state TEXT NOT NULL,result_json TEXT,error_code TEXT,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE theme_package_origins(package_digest TEXT PRIMARY KEY,release_id TEXT NOT NULL,archive_sha256 TEXT NOT NULL,source_revision INTEGER NOT NULL,installed_at TEXT NOT NULL);
CREATE TABLE update_grant_budget(grant_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,download_bytes INTEGER NOT NULL,probe_bytes INTEGER NOT NULL,PRIMARY KEY(grant_id,operation_id));`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(12,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 13 {
			// A single-article publish is identified by the caller's own
			// operation id so a lost response resolves to the same release
			// instead of queueing a second one. The Node compatibility core owns
			// the same tables, so a database it created must open here too.
			if _, e = s.Exec(ctx, `CREATE TABLE IF NOT EXISTS release_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));
CREATE TABLE IF NOT EXISTS release_summaries(release_id TEXT PRIMARY KEY REFERENCES releases(id),theme TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS release_content_refs(release_id TEXT NOT NULL REFERENCES releases(id),content_id TEXT NOT NULL,PRIMARY KEY(release_id,content_id));
CREATE INDEX IF NOT EXISTS release_content_refs_content ON release_content_refs(content_id);
CREATE TABLE IF NOT EXISTS release_comment_refs(release_id TEXT NOT NULL REFERENCES releases(id),comment_id TEXT NOT NULL,PRIMARY KEY(release_id,comment_id));
CREATE INDEX IF NOT EXISTS release_comment_refs_comment ON release_comment_refs(comment_id);`); e != nil {
				return e
			}
			// Historical releases have no reference index or summary row yet.
			if e = s.backfillReleaseIndex(ctx); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(13,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 14 {
			// Search push keeps its own queue: one row per (release, engine), so a
			// retried deploy cannot submit twice. The settings row holds only
			// non-secret values; tokens live under credentials/search.
			if _, e = s.Exec(ctx, `CREATE TABLE IF NOT EXISTS search_push_settings(id INTEGER PRIMARY KEY CHECK(id=1),value TEXT NOT NULL,revision INTEGER NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS search_submissions(
 id TEXT PRIMARY KEY,release_id TEXT NOT NULL REFERENCES releases(id),engine TEXT NOT NULL,
 urls TEXT NOT NULL,truncated INTEGER NOT NULL DEFAULT 0,state TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,next_attempt INTEGER NOT NULL DEFAULT 0,
 status_code INTEGER,submitted INTEGER,message TEXT,
 created_at TEXT NOT NULL,updated_at TEXT NOT NULL,UNIQUE(release_id,engine));
CREATE INDEX IF NOT EXISTS search_submissions_due ON search_submissions(state,next_attempt);`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(14,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 15 {
			// Legacy counters are a baseline, not an event log: the old site only
			// exported totals, so they are added to the counted rows at read time.
			// Keeping them apart means a rebuild never double counts and
			// `content import-stats --clear` restores the pre-migration numbers.
			if _, e = s.Exec(ctx, `CREATE TABLE IF NOT EXISTS legacy_stats(
 subject_id TEXT PRIMARY KEY,
 views INTEGER NOT NULL DEFAULT 0 CHECK(views>=0),
 likes INTEGER NOT NULL DEFAULT 0 CHECK(likes>=0),
 updated_at TEXT NOT NULL);`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(15,?)", Now()); e != nil {
				return e
			}
		}

		if row.Int("version") < 16 {
			// The Windows builder is a separate transport for the existing build
			// input/output contract: a paired device claims a task, downloads the
			// frozen bundle, and uploads one zip. Device tokens are stored only as
			// sha256; the plaintext exists once in the pairing response.
			if _, e = s.Exec(ctx, `CREATE TABLE IF NOT EXISTS builder_devices(
id TEXT PRIMARY KEY,
name TEXT NOT NULL,
token_sha256 TEXT UNIQUE,
code_sha256 TEXT,
code_expires_at TEXT,
created_by TEXT NOT NULL DEFAULT '',
source_commit TEXT NOT NULL DEFAULT '',
node_version TEXT NOT NULL DEFAULT '',
platform TEXT NOT NULL DEFAULT '',
arch TEXT NOT NULL DEFAULT '',
runtime_digest TEXT NOT NULL DEFAULT '',
source_manifest_sha256 TEXT NOT NULL DEFAULT '',
state TEXT NOT NULL,
created_at TEXT NOT NULL,
last_seen_at TEXT,
revoked_at TEXT);
CREATE INDEX IF NOT EXISTS builder_devices_code ON builder_devices(code_sha256);
CREATE INDEX IF NOT EXISTS builder_devices_state ON builder_devices(state,last_seen_at);
CREATE TABLE IF NOT EXISTS builder_tasks(
id TEXT PRIMARY KEY,
release_id TEXT NOT NULL,
generation INTEGER NOT NULL,
state TEXT NOT NULL,
attempt INTEGER NOT NULL CHECK(attempt>0),
input_bundle_sha256 TEXT NOT NULL,
input_theme_digest TEXT NOT NULL,
runtime_digest TEXT NOT NULL,
claimed_at TEXT,
lease_expires_at TEXT,
device_id TEXT,
output_sha256 TEXT,
output_path TEXT,
error_code TEXT,
error_message TEXT,
error_log TEXT,
created_at TEXT NOT NULL,
updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS builder_tasks_state ON builder_tasks(state,created_at);
CREATE INDEX IF NOT EXISTS builder_tasks_device ON builder_tasks(device_id);
ALTER TABLE go_artifact_builds ADD COLUMN built_by TEXT NOT NULL DEFAULT '';
ALTER TABLE go_artifact_builds ADD COLUMN builder_task_id TEXT;`); e != nil {
				return e
			}
			if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(16,?)", Now()); e != nil {
				return e
			}
		}

		return nil
	})
}

// backfillReleaseIndex records which contents and comments each existing release
// froze, plus the small theme summary the release list reads. Without it a
// withdrawal would have to decode every historical bundle inside the single
// write transaction, and the list would load full bundles to show a theme name.
func (s *Store) backfillReleaseIndex(ctx context.Context) error {
	rows, err := s.Query(ctx, `SELECT r.id id,r.bundle bundle FROM releases r
WHERE r.id NOT IN (SELECT release_id FROM release_content_refs)
  AND r.id NOT IN (SELECT release_id FROM release_comment_refs)`)
	if err != nil {
		return err
	}
	for _, row := range rows {
		contents, comments, err := ReleaseBundleRefs(row.String("bundle"))
		if err != nil {
			return err
		}
		id := row.String("id")
		for _, content := range contents {
			if _, err = s.Exec(ctx, "INSERT OR IGNORE INTO release_content_refs VALUES(?,?)", id, content); err != nil {
				return err
			}
		}
		for _, comment := range comments {
			if _, err = s.Exec(ctx, "INSERT OR IGNORE INTO release_comment_refs VALUES(?,?)", id, comment); err != nil {
				return err
			}
		}
	}
	rows, err = s.Query(ctx, "SELECT r.id id,r.bundle bundle FROM releases r WHERE r.id NOT IN (SELECT release_id FROM release_summaries)")
	if err != nil {
		return err
	}
	for _, row := range rows {
		summary, err := ReleaseThemeSummary(row.String("bundle"))
		if err != nil {
			return err
		}
		if _, err = s.Exec(ctx, "INSERT OR REPLACE INTO release_summaries VALUES(?,?)", row.String("id"), summary); err != nil {
			return err
		}
	}
	return nil
}

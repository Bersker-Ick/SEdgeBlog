import { initReleaseCapacity } from './release-capacity.ts';
import { initStoragePolicies } from './storage-policies.ts';
import Database from 'better-sqlite3';
import { mkdirSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { randomUUID } from 'node:crypto';
import { SiteSettingsSchema } from '@sedge/contracts';
import { initModeration } from './moderation.ts';
import { initWriting } from './writing.ts';
import { initAuthorization } from './authorization.ts';
import { initSecurity } from './security.ts';
import { initAnalytics } from './analytics.ts';
import { initTemplates } from './templates.ts';
import { initAssets } from './assets.ts';
import { initReviews } from './reviews.ts';
import { initAccounts } from './auth.ts';
import { initMedia } from './media.ts';
import { initOperations } from './operations.ts';
export type Db = Database.Database;
export const now = () => new Date().toISOString();
export const uid = () => randomUUID();
export function openDb(
  path = process.env.SEDGE_DB || '.local/data/blog.sqlite',
): Db {
  if (path !== ':memory:')
    mkdirSync(dirname(resolve(path)), { recursive: true, mode: 0o700 });
  const db = new Database(path);
  db.pragma('journal_mode = WAL');
  db.pragma('synchronous = FULL');
  db.pragma('foreign_keys = ON');
  db.pragma('busy_timeout = 5000');
  const version = (
    db.prepare('select sqlite_version() v').get() as { v: string }
  ).v;
  const [major, minor, patch] = version.split('.').map(Number);
  if (major < 3 || (major === 3 && (minor < 51 || (minor === 51 && patch < 3))))
    throw new Error('SQLite 3.51.3+ required');
  db.exec(`
  CREATE TABLE IF NOT EXISTS schema_migrations(version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS settings(id INTEGER PRIMARY KEY CHECK(id=1), value TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS admins(username TEXT PRIMARY KEY,password_hash TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS sessions(token_hash TEXT PRIMARY KEY,username TEXT NOT NULL,csrf TEXT NOT NULL,expires_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS visitors(token_hash TEXT PRIMARY KEY,expires_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS rate_limits(key TEXT PRIMARY KEY,count INTEGER NOT NULL,expires_at INTEGER NOT NULL);
  CREATE TABLE IF NOT EXISTS contents(id TEXT PRIMARY KEY,path TEXT NOT NULL UNIQUE,revision INTEGER NOT NULL,selected_revision INTEGER,withdrawn INTEGER NOT NULL DEFAULT 0,updated_at TEXT NOT NULL,source_key TEXT UNIQUE,source_hash TEXT,import_revision INTEGER);
  CREATE TABLE IF NOT EXISTS import_sources(source_key TEXT PRIMARY KEY,filename TEXT NOT NULL,sha256 TEXT NOT NULL,payload BLOB NOT NULL,imported_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS revisions(content_id TEXT NOT NULL REFERENCES contents(id),revision INTEGER NOT NULL,value TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(content_id,revision));
  CREATE TABLE IF NOT EXISTS redirects(path TEXT PRIMARY KEY,destination TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS comments(id TEXT PRIMARY KEY,subject_id TEXT NOT NULL REFERENCES contents(id),parent_id TEXT REFERENCES comments(id),actor TEXT NOT NULL,name TEXT NOT NULL,email TEXT NOT NULL,website TEXT NOT NULL,body TEXT NOT NULL,status TEXT NOT NULL CHECK(status IN ('pending','approved','hidden')),is_admin INTEGER NOT NULL DEFAULT 0,created_at TEXT NOT NULL);
  CREATE INDEX IF NOT EXISTS comments_subject ON comments(subject_id,status,created_at,id);
  CREATE TABLE IF NOT EXISTS operations(actor TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(actor,operation_id));
  CREATE TABLE IF NOT EXISTS reactions(subject_id TEXT NOT NULL REFERENCES contents(id),actor TEXT NOT NULL,liked INTEGER NOT NULL,sequence INTEGER NOT NULL,PRIMARY KEY(subject_id,actor));
  CREATE TABLE IF NOT EXISTS views(subject_id TEXT NOT NULL REFERENCES contents(id),actor TEXT NOT NULL,day TEXT NOT NULL,PRIMARY KEY(subject_id,actor,day));
  CREATE TABLE IF NOT EXISTS media(id TEXT PRIMARY KEY,object_key TEXT NOT NULL UNIQUE,url TEXT NOT NULL,original_url TEXT NOT NULL,name TEXT NOT NULL,mime TEXT NOT NULL,size INTEGER NOT NULL,sha256 TEXT NOT NULL,created_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS releases(id TEXT PRIMARY KEY,generation INTEGER NOT NULL UNIQUE,bundle TEXT NOT NULL,created_at TEXT NOT NULL,state TEXT NOT NULL DEFAULT 'queued',error TEXT,revoked INTEGER NOT NULL DEFAULT 0,artifact_dir TEXT,targets TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS jobs(id TEXT PRIMARY KEY,release_id TEXT NOT NULL UNIQUE REFERENCES releases(id),state TEXT NOT NULL DEFAULT 'queued',attempts INTEGER NOT NULL DEFAULT 0,lease_owner TEXT,lease_until INTEGER,next_attempt INTEGER NOT NULL DEFAULT 0,error TEXT);
  CREATE TABLE IF NOT EXISTS deployments(id TEXT PRIMARY KEY,release_id TEXT NOT NULL REFERENCES releases(id),target TEXT NOT NULL,generation INTEGER NOT NULL,state TEXT NOT NULL DEFAULT 'queued',provider_id TEXT,url TEXT,error TEXT,lease_owner TEXT,lease_until INTEGER,UNIQUE(release_id,target));
  CREATE TABLE IF NOT EXISTS cleanup_jobs(id TEXT PRIMARY KEY,deployment_id TEXT NOT NULL UNIQUE REFERENCES deployments(id),release_id TEXT NOT NULL REFERENCES releases(id),target TEXT NOT NULL,state TEXT NOT NULL DEFAULT 'waiting',error TEXT,updated_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS snapshot_dirty(id INTEGER PRIMARY KEY CHECK(id=1),changed_at INTEGER NOT NULL);
  CREATE TABLE IF NOT EXISTS withdrawals(kind TEXT NOT NULL,entity_id TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(kind,entity_id));
  CREATE TABLE IF NOT EXISTS audit(id TEXT PRIMARY KEY,action TEXT NOT NULL,entity_id TEXT,created_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS backups(id TEXT PRIMARY KEY,path TEXT NOT NULL,created_at TEXT NOT NULL,size INTEGER NOT NULL);
  CREATE TABLE IF NOT EXISTS worker_lock(id INTEGER PRIMARY KEY CHECK(id=1),owner TEXT,expires_at INTEGER NOT NULL);
  CREATE TABLE IF NOT EXISTS themes(package_digest TEXT PRIMARY KEY,theme_id TEXT NOT NULL,version TEXT NOT NULL,manifest TEXT NOT NULL,settings_schema TEXT NOT NULL,installed_at TEXT NOT NULL,builtin INTEGER NOT NULL DEFAULT 0,enabled INTEGER NOT NULL DEFAULT 1,trusted_by TEXT NOT NULL,UNIQUE(theme_id,version));
  CREATE TABLE IF NOT EXISTS theme_configs(package_digest TEXT NOT NULL REFERENCES themes(package_digest),revision INTEGER NOT NULL,options TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(package_digest,revision));
  CREATE TABLE IF NOT EXISTS theme_state(id INTEGER PRIMARY KEY CHECK(id=1),selected_digest TEXT NOT NULL REFERENCES themes(package_digest),selection_revision INTEGER NOT NULL DEFAULT 1,published_snapshot TEXT);
  CREATE TABLE IF NOT EXISTS theme_previews(id TEXT PRIMARY KEY,state TEXT NOT NULL DEFAULT 'queued',bundle TEXT NOT NULL,base_fingerprint TEXT NOT NULL,selection_revision INTEGER NOT NULL,package_digest TEXT NOT NULL REFERENCES themes(package_digest),config_revision INTEGER NOT NULL,created_at TEXT NOT NULL,expires_at TEXT NOT NULL,error TEXT,artifact_dir TEXT,published_release_id TEXT REFERENCES releases(id));
  CREATE TABLE IF NOT EXISTS theme_preview_tickets(token_hash TEXT PRIMARY KEY,preview_id TEXT NOT NULL REFERENCES theme_previews(id),expires_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS theme_preview_sessions(token_hash TEXT PRIMARY KEY,preview_id TEXT NOT NULL REFERENCES theme_previews(id),expires_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS plugins(id TEXT PRIMARY KEY,version TEXT NOT NULL,enabled INTEGER NOT NULL,revision INTEGER NOT NULL,settings TEXT NOT NULL,updated_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS plugin_revisions(plugin_id TEXT NOT NULL REFERENCES plugins(id),revision INTEGER NOT NULL,version TEXT NOT NULL,enabled INTEGER NOT NULL,settings TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(plugin_id,revision));
  CREATE TABLE IF NOT EXISTS feed_sources(id TEXT PRIMARY KEY,title TEXT NOT NULL,url TEXT NOT NULL,enabled INTEGER NOT NULL,revision INTEGER NOT NULL,last_fetched_at TEXT,next_fetch_at TEXT,error TEXT);
  CREATE TABLE IF NOT EXISTS feed_entries(id TEXT PRIMARY KEY,source_id TEXT NOT NULL REFERENCES feed_sources(id) ON DELETE CASCADE,external_key TEXT NOT NULL,title TEXT NOT NULL,url TEXT NOT NULL,excerpt TEXT NOT NULL,published_at TEXT NOT NULL,UNIQUE(source_id,external_key));
  CREATE TABLE IF NOT EXISTS extension_jobs(id TEXT PRIMARY KEY,plugin_id TEXT NOT NULL REFERENCES plugins(id),kind TEXT NOT NULL,state TEXT NOT NULL DEFAULT 'queued',attempts INTEGER NOT NULL DEFAULT 0,idempotency_key TEXT NOT NULL UNIQUE,payload TEXT NOT NULL,result TEXT,created_at TEXT NOT NULL,error TEXT,content_id TEXT REFERENCES contents(id),lease_owner TEXT,lease_until INTEGER,next_attempt INTEGER NOT NULL DEFAULT 0);
  CREATE INDEX IF NOT EXISTS extension_jobs_queue ON extension_jobs(state,next_attempt,created_at);
  CREATE TABLE IF NOT EXISTS subscribers(id TEXT PRIMARY KEY,email TEXT NOT NULL UNIQUE,state TEXT NOT NULL CHECK(state IN ('pending','confirmed','unsubscribed')),created_at TEXT NOT NULL,confirmed_at TEXT);
  CREATE TABLE IF NOT EXISTS subscription_tokens(token_hash TEXT PRIMARY KEY,subscriber_id TEXT NOT NULL REFERENCES subscribers(id),purpose TEXT NOT NULL,expires_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS subscription_operations(operation_id TEXT PRIMARY KEY,request_hash TEXT NOT NULL,created_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS mail_release_receipts(release_id TEXT PRIMARY KEY REFERENCES releases(id),created_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS mail_notified_contents(content_id TEXT PRIMARY KEY REFERENCES contents(id),release_id TEXT REFERENCES releases(id),created_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS release_summaries(release_id TEXT PRIMARY KEY REFERENCES releases(id),theme TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS release_content_refs(release_id TEXT NOT NULL REFERENCES releases(id),content_id TEXT NOT NULL,PRIMARY KEY(release_id,content_id));
  CREATE INDEX IF NOT EXISTS release_content_refs_content ON release_content_refs(content_id);
  CREATE TABLE IF NOT EXISTS legacy_stats(subject_id TEXT PRIMARY KEY,views INTEGER NOT NULL DEFAULT 0 CHECK(views>=0),likes INTEGER NOT NULL DEFAULT 0 CHECK(likes>=0),updated_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS release_comment_refs(release_id TEXT NOT NULL REFERENCES releases(id),comment_id TEXT NOT NULL,PRIMARY KEY(release_id,comment_id));
  CREATE INDEX IF NOT EXISTS release_comment_refs_comment ON release_comment_refs(comment_id);
  `);
  db.prepare('INSERT OR IGNORE INTO settings VALUES (1,?)').run(
    JSON.stringify(SiteSettingsSchema.parse({})),
  );
  db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (1,?)').run(now());
  db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (2,?)').run(now());
  db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (3,?)').run(now());
  initModeration(db);
  initWriting(db);
  initAccounts(db);
  initAuthorization(db);
  initSecurity(db);
  initReviews(db);
  initAnalytics(db);
  initTemplates(db);
  initMedia(db);
  initStoragePolicies(db);
  initAssets(db);
  initOperations(db);
  initReleaseCapacity(db);
  db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (4,?)').run(now());
  db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (5,?)').run(now());
  db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (6,?)').run(now());
  // Releases frozen before this version carry no summary or reference rows; fill
  // them in once so the release list and withdrawal lookup stay bounded.
  for (const row of db
    .prepare(
      'SELECT id,bundle FROM releases WHERE id NOT IN (SELECT release_id FROM release_summaries)',
    )
    .all() as { id: string; bundle: string }[]) {
    const bundle = JSON.parse(row.bundle) as {
      theme?: unknown;
      contents?: {
        id: string;
        snapshot?: { comments?: { id: string }[] };
      }[];
    };
    db.prepare('INSERT OR REPLACE INTO release_summaries VALUES(?,?)').run(
      row.id,
      JSON.stringify(bundle.theme ?? null),
    );
    for (const content of bundle.contents ?? []) {
      db.prepare('INSERT OR IGNORE INTO release_content_refs VALUES(?,?)').run(
        row.id,
        content.id,
      );
      for (const comment of content.snapshot?.comments ?? [])
        db.prepare('INSERT OR IGNORE INTO release_comment_refs VALUES(?,?)').run(
          row.id,
          comment.id,
        );
    }
  }
  db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (7,?)').run(now());
  return db;
}
export function audit(db: Db, action: string, entityId: string | null = null) {
  db.prepare('INSERT INTO audit VALUES(?,?,?,?)').run(
    uid(),
    action,
    entityId,
    now(),
  );
}

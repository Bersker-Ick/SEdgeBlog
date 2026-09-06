import Database from 'better-sqlite3';
import { prepareAnalyticsBackup, aggregateAnalytics } from './analytics.ts';
import {
  mkdir,
  stat,
  readFile,
  writeFile,
  readdir,
  copyFile,
} from 'node:fs/promises';
import { resolve, join } from 'node:path';
import { createHash } from 'node:crypto';
import { type Db, uid, now, audit } from './db.ts';
export async function createBackup(
  db: Db,
  root = process.env.SEDGE_DATA_DIR || '.local/data',
) {
  const id = uid(),
    stamp = now();
  const directory = resolve(root, 'backups');
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const path = join(directory, `${id}.sqlite`);
  await writeFile(path, '', { flag: 'wx', mode: 0o600 });
  await db.backup(path);
  const snapshot = new Database(path);
  try {
    snapshot.pragma('journal_mode=DELETE');
    while (aggregateAnalytics(snapshot)) {}
    prepareAnalyticsBackup(snapshot);
  } finally {
    snapshot.close();
  }
  const size = (await stat(path)).size;
  const sha256 = createHash('sha256')
    .update(await readFile(path))
    .digest('hex');
  await writeFile(
    path + '.json',
    JSON.stringify(
      { schemaVersion: 1, id, createdAt: stamp, sha256, size },
      null,
      2,
    ),
    { mode: 0o600 },
  );
  db.prepare('INSERT INTO backups VALUES(?,?,?,?)').run(id, path, stamp, size);
  audit(db, 'backup.create', id);
  return { id, createdAt: stamp, size };
}
export function exportData(db: Db) {
  return db.transaction(() => ({
    schemaVersion: 1,
    exportedAt: now(),
    settings: JSON.parse(
      (
        db.prepare('SELECT value FROM settings WHERE id=1').get() as {
          value: string;
        }
      ).value,
    ),
    contents: db.prepare('SELECT * FROM contents').all(),
    revisions: db.prepare('SELECT * FROM revisions').all(),
    comments: db
      .prepare(
        'SELECT id,subject_id,parent_id,name,email,website,body,status,is_admin,created_at FROM comments',
      )
      .all(),
    media: db.prepare('SELECT * FROM media').all(),
    redirects: db.prepare('SELECT * FROM redirects').all(),
    originalSources: (
      db.prepare('SELECT * FROM import_sources').all() as any[]
    ).map((r) => ({
      ...r,
      payload: r.payload.toString('base64'),
      encoding: 'base64',
    })),
    withdrawals: db.prepare('SELECT * FROM withdrawals').all(),
    plugins: db.prepare('SELECT * FROM plugins').all(),
    pluginRevisions: db.prepare('SELECT * FROM plugin_revisions').all(),
    feedSources: db.prepare('SELECT * FROM feed_sources').all(),
    feedEntries: db.prepare('SELECT * FROM feed_entries').all(),
    subscribers: db
      .prepare('SELECT id,email,state,created_at,confirmed_at FROM subscribers')
      .all(),
    extensionJobs: db
      .prepare(
        'SELECT id,plugin_id,kind,state,attempts,created_at,error,content_id,result FROM extension_jobs',
      )
      .all(),
    themes: db
      .prepare(
        'SELECT package_digest,theme_id,version,manifest,settings_schema,installed_at,builtin,enabled FROM themes',
      )
      .all(),
    themeConfigs: db.prepare('SELECT * FROM theme_configs').all(),
    themeState: db.prepare('SELECT * FROM theme_state').get() || null,
  }))();
}

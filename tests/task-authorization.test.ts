import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { randomUUID, createHash } from 'node:crypto';
import { openDb, type Db } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import { saveContent, getContent } from '../apps/server/src/content.ts';
import { pluginState, updatePlugin } from '../apps/server/src/extensions.ts';
import { saveFeed } from '../apps/server/src/extension-feeds.ts';
import {
  queueSummary,
  queueFeedRefresh,
  runExtensionJob,
  extensionJobDetail,
  retryExtensionJob,
} from '../apps/server/src/extension-jobs.ts';
import {
  enqueueBackup,
  runOperations,
  retryBackup,
  type BackupRemote,
} from '../apps/server/src/operations.ts';
import { runWorkerOnce } from '../apps/server/src/worker.ts';
import {
  bindTask,
  validateTask,
} from '../apps/server/src/task-authorization.ts';
async function fixture(t: any) {
  const root = await mkdtemp(join(tmpdir(), 'sedge-task-actor-'));
  const db = openDb(join(root, 'blog.sqlite'));
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'owner',
    'synthetic-test-only',
  );
  initAuthorization(db);
  const actor = resolveActor(db, 'owner');
  t.after(async () => {
    db.close();
    await rm(root, { recursive: true, force: true });
  });
  return {
    db,
    root,
    actor,
    revoke: () =>
      db
        .prepare(
          'UPDATE account_profiles SET security_version=security_version+1 WHERE account_id=?',
        )
        .run(actor.accountId),
  };
}
function enable(db: Db, id: 'ai' | 'feeds', settings = {}) {
  const p = pluginState(db, id);
  updatePlugin(db, id, {
    baseRevision: p.revision,
    enabled: true,
    settings: { ...p.settings, ...settings },
  });
}
function aiFixture(t: any, db: Db) {
  const old = process.env.SEDGE_AI_API_KEY;
  process.env.SEDGE_AI_API_KEY = 'synthetic-test-only';
  t.after(() =>
    old === undefined
      ? delete process.env.SEDGE_AI_API_KEY
      : (process.env.SEDGE_AI_API_KEY = old),
  );
  enable(db, 'ai', {
    endpoint: 'https://ai.example/chat/completions',
    model: 'synthetic',
  });
  return saveContent(db, {
    title: '私有草稿',
    path: '/private',
    body: 'private draft body',
  });
}
const response = (url: string) => ({
  status: 200,
  url,
  headers: {},
  body: JSON.stringify({ choices: [{ message: { content: '生成摘要' } }] }),
});
test('queued AI cannot export private content after account revocation or from unbound legacy tasks', async (t) => {
  for (const legacy of [false, true]) {
    const f = await fixture(t),
      p = aiFixture(t, f.db),
      job = queueSummary(f.db, p.id, p.revision, f.actor);
    if (legacy) f.db.prepare('DELETE FROM task_authorizations').run();
    else f.revoke();
    let requests = 0;
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => {
          requests++;
          return response(url);
        },
      },
    });
    assert.equal(requests, 0);
    assert.equal(extensionJobDetail(f.db, job.jobId).state, 'failed');
    assert.equal(getContent(f.db, p.id).revision, 1);
  }
});
test('AI revocation during provider response prevents persisted result and draft mutation; explicit fresh retry works', async (t) => {
  const f = await fixture(t),
    p = aiFixture(t, f.db),
    job = queueSummary(f.db, p.id, p.revision, f.actor);
  await runExtensionJob(f.db, {
    hooks: {
      request: async (url) => {
        f.revoke();
        return response(url);
      },
    },
  });
  assert.equal(extensionJobDetail(f.db, job.jobId).state, 'failed');
  assert.equal(extensionJobDetail(f.db, job.jobId).result, null);
  assert.equal(getContent(f.db, p.id).revision, 1);
  assert.throws(() => retryExtensionJob(f.db, job.jobId, f.actor));
  retryExtensionJob(f.db, job.jobId, resolveActor(f.db, 'owner'));
  await runExtensionJob(f.db, {
    hooks: { request: async (url) => response(url) },
  });
  assert.equal(getContent(f.db, p.id).revision, 2);
});
test('manual feed task fails after revocation; due public feed gets separate constrained scheduler identity', async (t) => {
  const f = await fixture(t);
  enable(f.db, 'feeds');
  const source = saveFeed(f.db, {
    title: '朋友',
    url: 'https://friend.example/rss',
    enabled: true,
  });
  f.db
    .prepare("UPDATE feed_sources SET next_fetch_at='2999-01-01' WHERE id=?")
    .run(source.id);
  const job = queueFeedRefresh(f.db, source.id, f.actor);
  f.revoke();
  let requests = 0;
  const hooks = {
    request: async (url: string) => {
      requests++;
      return {
        status: 200,
        url,
        headers: {},
        body: '<rss version="2.0"><channel><title>朋友</title></channel></rss>',
      };
    },
  };
  await runExtensionJob(f.db, { hooks });
  assert.equal(requests, 0);
  assert.equal(extensionJobDetail(f.db, job.jobId).state, 'failed');
  f.db
    .prepare("UPDATE feed_sources SET next_fetch_at='2000-01-01' WHERE id=?")
    .run(source.id);
  await runExtensionJob(f.db, { hooks });
  assert.equal(requests, 1);
  const current = f.db
    .prepare("SELECT id FROM extension_jobs WHERE state='succeeded'")
    .get() as any;
  assert.notEqual(current.id, job.jobId);
  assert.deepEqual(
    validateTask(f.db, 'extension', current.id, 'feed-scheduler'),
    { service: 'feed-scheduler' },
  );
});
test('task binding rejects wrong service scope and stale account identities', async (t) => {
  const f = await fixture(t);
  bindTask(
    f.db,
    'backup',
    'synthetic',
    { service: 'backup-scheduler' },
    'backup.manage',
  );
  assert.throws(() =>
    validateTask(f.db, 'backup', 'synthetic', 'feed-scheduler'),
  );
  f.revoke();
  assert.throws(() =>
    bindTask(f.db, 'backup', 'stale', f.actor, 'backup.manage'),
  );
});
test('revoked manual backup makes zero provider calls and requires fresh actor to retry', async (t) => {
  const f = await fixture(t),
    job = enqueueBackup(f.db, f.actor, randomUUID());
  f.revoke();
  f.db.prepare('UPDATE ops_backups SET remote_required=1').run();
  let calls = 0;
  const remote: BackupRemote = {
    identity: 'synthetic',
    prefix: 'test',
    async assertPrivate() {
      calls++;
    },
    async inspect() {
      calls++;
      return false;
    },
    async put() {
      calls++;
    },
  };
  await runOperations(f.db, { dataDir: f.root, remote: () => remote });
  assert.equal(calls, 0);
  assert.equal(
    (
      f.db
        .prepare('SELECT state FROM ops_backups WHERE id=?')
        .get(job.id) as any
    ).state,
    'failed',
  );
  assert.throws(() => retryBackup(f.db, job.id, false, f.actor));
  retryBackup(f.db, job.id, false, resolveActor(f.db, 'owner'));
  assert.equal(
    (
      f.db
        .prepare('SELECT state FROM ops_backups WHERE id=?')
        .get(job.id) as any
    ).state,
    'queued',
  );
});
test('backup permission change during private-bucket check prevents archive and uploads', async (t) => {
  const f = await fixture(t);
  enqueueBackup(f.db, f.actor, randomUUID());
  f.db.prepare('UPDATE ops_backups SET remote_required=1').run();
  let inspect = 0,
    put = 0;
  const remote: BackupRemote = {
    identity: 'synthetic',
    prefix: 'test',
    async assertPrivate() {
      f.revoke();
    },
    async inspect() {
      inspect++;
      return false;
    },
    async put() {
      put++;
    },
  };
  await runOperations(f.db, { dataDir: f.root, remote: () => remote });
  assert.equal(inspect, 0);
  assert.equal(put, 0);
  assert.equal(
    (f.db.prepare('SELECT count(*) n FROM backups').get() as any).n,
    0,
  );
});
test('restore lock and maintenance block worker, extensions and backup before jobs or provider calls', async (t) => {
  for (const lock of [
    'security_state SET restore_locked=1',
    'authorization_state SET maintenance=1',
  ]) {
    const f = await fixture(t),
      p = aiFixture(t, f.db);
    queueSummary(f.db, p.id, p.revision, f.actor);
    enqueueBackup(f.db, f.actor, randomUUID());
    f.db.prepare(`UPDATE ${lock} WHERE id=1`).run();
    let calls = 0;
    assert.equal(
      await runExtensionJob(f.db, {
        hooks: {
          request: async (url) => {
            calls++;
            return response(url);
          },
        },
      }),
      false,
    );
    assert.equal(
      await runOperations(f.db, {
        dataDir: f.root,
        remote: () => {
          calls++;
          throw Error('must not call');
        },
      }),
      false,
    );
    assert.equal(
      await runWorkerOnce(f.db, { dataDir: f.root, targets: [] }),
      false,
    );
    assert.equal(calls, 0);
    assert.equal(
      (f.db.prepare('SELECT state FROM extension_jobs').get() as any).state,
      'queued',
    );
    assert.equal(
      (f.db.prepare('SELECT state FROM ops_backups').get() as any).state,
      'queued',
    );
  }
});

test('backup revocation while reading first private media prevents further media reads and archive receipt', async (t) => {
  const f = await fixture(t),
    bytes = Buffer.from('synthetic private media');
  for (let i = 0; i < 2; i++)
    f.db
      .prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)')
      .run(
        randomUUID(),
        `synthetic-${i}`,
        'https://example.invalid/media',
        'https://example.invalid/media',
        'test.bin',
        'application/octet-stream',
        bytes.length,
        createHash('sha256').update(bytes).digest('hex'),
        new Date().toISOString(),
      );
  enqueueBackup(f.db, f.actor, randomUUID());
  let reads = 0;
  await runOperations(f.db, {
    dataDir: f.root,
    getMedia: async () => {
      reads++;
      f.revoke();
      return bytes;
    },
  });
  assert.equal(reads, 1);
  assert.equal(
    (f.db.prepare('SELECT count(*) n FROM backups').get() as any).n,
    0,
  );
  assert.equal(
    (f.db.prepare('SELECT state FROM ops_backups').get() as any).state,
    'failed',
  );
});
test('revocation during remote upload prevents further requests and preserves unknown result', async (t) => {
  const f = await fixture(t);
  enqueueBackup(f.db, f.actor, randomUUID());
  f.db.prepare('UPDATE ops_backups SET remote_required=1').run();
  let inspect = 0,
    put = 0;
  const remote: BackupRemote = {
    identity: 'synthetic',
    prefix: 'test',
    async assertPrivate() {},
    async inspect() {
      inspect++;
      return false;
    },
    async put() {
      put++;
      f.revoke();
    },
  };
  await runOperations(f.db, { dataDir: f.root, remote: () => remote });
  assert.equal(inspect, 1);
  assert.equal(put, 1);
  assert.equal(
    (f.db.prepare('SELECT state FROM ops_backups').get() as any).state,
    'unknown',
  );
});

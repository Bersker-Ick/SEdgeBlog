import { initAuthorization } from '../apps/server/src/authorization.ts';
import { Readable } from 'node:stream';
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm, readFile, writeFile, stat } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { randomUUID, createHash } from 'node:crypto';
import { openDb } from '../apps/server/src/db.ts';
import { saveContent } from '../apps/server/src/content.ts';
import {
  initOperations,
  schedulePublish,
  schedules,
  cancelSchedule,
  reschedulePublish,
  runOperations,
  enqueueBackup,
  operationsState,
  updateOperations,
  retryBackup,
  resetOperationsAfterRestore,
  collectOperationsAlerts,
  acknowledgeAlert,
  type BackupRemote,
  backupRemote,
} from '../apps/server/src/operations.ts';
async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-operations-'));
  const db = openDb(join(root, 'blog.sqlite'));
  initOperations(db);
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner','not-a-login-fixture');
  initAuthorization(db);
  return {
    root,
    db,
    async close() {
      db.close();
      await rm(root, { recursive: true, force: true });
    },
  };
}
const future = () => new Date(Date.now() + 3600000).toISOString();
const due = (db: ReturnType<typeof openDb>) =>
  db
    .prepare(
      "UPDATE ops_schedules SET scheduled_at='2000-01-01T00:00:00.000Z' WHERE state='scheduled'",
    )
    .run();
test('scheduled publication freezes revision; idempotency, cancel, reschedule and restart do not duplicate releases', async () => {
  const f = await fixture();
  try {
    const post = saveContent(f.db, {
      title: 'Original',
      path: '/scheduled',
      body: 'first',
    });
    const input = {
      operationId: randomUUID(),
      contentId: post.id,
      revision: post.revision,
      scheduledAt: future(),
      targets: [],
    };
    const schedule = schedulePublish(f.db, 'owner', input);
    assert.equal(schedulePublish(f.db, 'owner', input).id, schedule.id);
    assert.throws(
      () => schedulePublish(f.db, 'owner', { ...input, revision: 99 }),
      /其他内容/,
    );
    cancelSchedule(f.db, schedule.id, schedule.revision);
    due(f.db);
    await runOperations(f.db, { dataDir: f.root });
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM releases').get() as any).n,
      0,
    );
    const cancelled = schedules(f.db)[0]!;
    reschedulePublish(f.db, 'owner', schedule.id, {
      operationId: randomUUID(),
      baseRevision: cancelled.revision,
      scheduledAt: future(),
    });
    saveContent(
      f.db,
      { title: 'Changed', path: '/scheduled', body: 'second', baseRevision: 1 },
      post.id,
    );
    due(f.db);
    await runOperations(f.db, { dataDir: f.root });
    assert.equal(schedules(f.db)[0]!.state, 'queued');
    const bundle = JSON.parse(
      (f.db.prepare('SELECT bundle FROM releases').get() as any).bundle,
    );
    assert.equal(bundle.contents[0].title, 'Original');
    initOperations(f.db);
    await runOperations(f.db, { dataDir: f.root });
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM releases').get() as any).n,
      1,
    );
    assert.throws(
      () => cancelSchedule(f.db, schedule.id, schedules(f.db)[0]!.revision),
      /开始发布/,
    );
  } finally {
    await f.close();
  }
});
test('withdrawn scheduled content fails atomically; restore cancels old plans and disables automatic backups', async () => {
  const f = await fixture();
  try {
    const post = saveContent(f.db, {
      title: 'Withdrawn',
      path: '/withdrawn',
      body: 'body',
    });
    schedulePublish(f.db, 'owner', {
      operationId: randomUUID(),
      contentId: post.id,
      revision: 1,
      scheduledAt: future(),
    });
    f.db.prepare('UPDATE contents SET withdrawn=1 WHERE id=?').run(post.id);
    due(f.db);
    await runOperations(f.db, { dataDir: f.root });
    assert.equal(schedules(f.db)[0]!.state, 'failed');
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM releases').get() as any).n,
      0,
    );
    const fresh = saveContent(f.db, {
      title: 'Later',
      path: '/later',
      body: 'body',
    });
    schedulePublish(f.db, 'owner', {
      operationId: randomUUID(),
      contentId: fresh.id,
      revision: 1,
      scheduledAt: future(),
    });
    const config = operationsState(f.db);
    updateOperations(f.db, {
      baseRevision: config.revision,
      settings: { ...config.settings, enabled: true },
    });
    enqueueBackup(f.db, 'owner', randomUUID());
    resetOperationsAfterRestore(f.db);
    assert.equal(
      schedules(f.db).find((s) => s.contentId === fresh.id)!.state,
      'cancelled',
    );
    assert.equal(operationsState(f.db).settings.enabled, false);
    assert.equal(operationsState(f.db).backups[0]!.state, 'failed');
  } finally {
    await f.close();
  }
});
test('actual complete archives verify local digest, retain only owned successful archives, and persist auto schedule', async () => {
  const f = await fixture();
  try {
    const state = operationsState(f.db);
    updateOperations(f.db, {
      baseRevision: state.revision,
      settings: { ...state.settings, retainCount: 1, enabled: true },
    });
    const id = randomUUID();
    assert.equal(
      enqueueBackup(f.db, 'owner', id).id,
      enqueueBackup(f.db, 'owner', id).id,
    );
    await runOperations(f.db, { dataDir: f.root });
    const first = operationsState(f.db).backups[0]!;
    assert.equal(first.state, 'succeeded');
    assert.equal(
      createHash('sha256')
        .update(
          await readFile(join(f.root, 'backups', first.backupId + '.tar.gz')),
        )
        .digest('hex'),
      first.sha256,
    );
    const unrelated = join(f.root, 'backups', 'manual.keep');
    await writeFile(unrelated, 'unowned');
    f.db
      .prepare(
        "UPDATE ops_settings SET next_backup_at='2000-01-01T00:00:00.000Z'",
      )
      .run();
    await runOperations(f.db, { dataDir: f.root });
    const all = operationsState(f.db);
    assert.equal(all.backups.length, 2);
    assert.equal(all.backups.filter((b) => b.localAvailable).length, 1);
    assert.equal(all.backups[0]!.trigger, 'scheduled');
    assert.equal(await readFile(unrelated, 'utf8'), 'unowned');
    assert.ok(all.nextBackupAt! > new Date().toISOString());
    await assert.rejects(
      stat(join(f.root, 'backups', first.backupId + '.tar.gz')),
    );
  } finally {
    await f.close();
  }
});
function remoteFixture() {
  const objects = new Map<
    string,
    { bytes: Buffer; owner: string; sha256: string; size: number }
  >();
  let puts = 0,
    loseResponse = true;
  const remote: BackupRemote = {
    identity: 'private-test-bucket',
    prefix: 'test',
    async assertPrivate() {},
    async inspect(key, expected) {
      const object = objects.get(key);
      if (!object) return false;
      assert.equal(object.owner, expected.owner);
      assert.equal(object.sha256, expected.sha256);
      assert.equal(object.bytes.length, expected.size);
      return true;
    },
    async put(key, path, expected) {
      assert.equal(objects.has(key), false);
      puts++;
      objects.set(key, { bytes: await readFile(path), ...expected });
      if (loseResponse) {
        loseResponse = false;
        throw Error('connection lost after upload');
      }
    },
  };
  return { remote, objects, puts: () => puts };
}
test('unknown remote results are never resent automatically; read-only reconcile permits safe same-key retry', async () => {
  const f = await fixture(),
    remote = remoteFixture();
  try {
    enqueueBackup(f.db, 'owner', randomUUID());
    f.db.prepare('UPDATE ops_backups SET remote_required=1').run();
    await runOperations(f.db, { dataDir: f.root, remote: () => remote.remote });
    let row = operationsState(f.db).backups[0]!;
    assert.equal(row.state, 'unknown');
    assert.equal(remote.puts(), 1);
    await runOperations(f.db, { dataDir: f.root, remote: () => remote.remote });
    assert.equal(remote.puts(), 1);
    assert.throws(() => retryBackup(f.db, row.id), /当前不能/);
    retryBackup(f.db, row.id, true);
    await runOperations(f.db, { dataDir: f.root, remote: () => remote.remote });
    row = operationsState(f.db).backups[0]!;
    assert.equal(row.state, 'failed');
    assert.equal(remote.puts(), 1);
    retryBackup(f.db, row.id);
    await runOperations(f.db, { dataDir: f.root, remote: () => remote.remote });
    row = operationsState(f.db).backups[0]!;
    assert.equal(row.state, 'succeeded');
    assert.equal(row.remoteVerified, true);
    assert.equal(remote.puts(), 2);
    assert.equal(remote.objects.size, 2);
  } finally {
    await f.close();
  }
});
test('lost worker ownership prevents remote writes and result updates', async () => {
  const f = await fixture();
  try {
    enqueueBackup(f.db, 'owner', randomUUID());
    f.db.prepare('UPDATE ops_backups SET remote_required=1').run();
    let owns = true,
      puts = 0;
    const remote: BackupRemote = {
      identity: 'test',
      prefix: 'test',
      async assertPrivate() {
        owns = false;
      },
      async inspect() {
        return false;
      },
      async put() {
        puts++;
      },
    };
    await runOperations(f.db, {
      dataDir: f.root,
      owns: () => owns,
      remote: () => remote,
    });
    assert.equal(puts, 0);
    assert.equal(operationsState(f.db).backups[0]!.state, 'running');
    assert.equal(
      (f.db.prepare('SELECT remote_target FROM ops_backups').get() as any)
        .remote_target,
      null,
    );
  } finally {
    await f.close();
  }
});
test('disk alerts deduplicate, acknowledgement persists, recovery resolves, recurrence opens again', async () => {
  const f = await fixture();
  try {
    const disk = (available: number) => async () =>
      ({ bavail: available, bsize: 1, blocks: 100000000000 }) as any;
    await collectOperationsAlerts(f.db, f.root, () => true, disk(1));
    await collectOperationsAlerts(f.db, f.root, () => true, disk(1));
    let a = operationsState(f.db).alerts[0]!;
    assert.equal(a.occurrences, 1);
    acknowledgeAlert(f.db, a.id);
    await collectOperationsAlerts(f.db, f.root, () => true, disk(1));
    assert.equal(operationsState(f.db).alerts[0]!.state, 'acknowledged');
    await collectOperationsAlerts(f.db, f.root, () => true, disk(90000000000));
    assert.equal(operationsState(f.db).alerts[0]!.state, 'resolved');
    await collectOperationsAlerts(f.db, f.root, () => true, disk(1));
    a = operationsState(f.db).alerts[0]!;
    assert.equal(a.state, 'open');
    assert.equal(a.occurrences, 2);
    assert.equal(a.acknowledgedAt, null);
  } finally {
    await f.close();
  }
});
test('losing ownership while reading media leaves no backup database receipt', async () => {
  const f = await fixture();
  try {
    const media = Buffer.from('private synthetic media'),
      id = randomUUID();
    f.db
      .prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)')
      .run(
        id,
        'test-only-object',
        'https://example.invalid/test',
        'https://example.invalid/test',
        'test.bin',
        'application/octet-stream',
        media.length,
        createHash('sha256').update(media).digest('hex'),
        new Date().toISOString(),
      );
    enqueueBackup(f.db, 'owner', randomUUID());
    let owns = true;
    await runOperations(f.db, {
      dataDir: f.root,
      owns: () => owns,
      getMedia: async () => {
        owns = false;
        return media;
      },
    });
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM backups').get() as any).n,
      0,
    );
    assert.equal(operationsState(f.db).backups[0]!.backupId, null);
  } finally {
    await f.close();
  }
});
test('OSS adapter refuses public policies and checks object ownership, private ACL, content digest and no-overwrite headers', async () => {
  const keys = [
    'SEDGE_BACKUP_OSS_ACCESS_KEY_ID',
    'SEDGE_BACKUP_OSS_ACCESS_KEY_SECRET',
    'SEDGE_BACKUP_OSS_BUCKET',
    'SEDGE_BACKUP_OSS_ENDPOINT',
    'SEDGE_BACKUP_OSS_PREFIX',
  ];
  const original = keys.map((k) => process.env[k]);
  try {
    for (const [i, value] of [
      'test-id',
      'test-secret',
      'isolated-private-test-bucket',
      'https://oss-cn-shanghai.aliyuncs.com',
      'test-backups',
    ].entries())
      process.env[keys[i]!] = value;
    const bytes = Buffer.from('sensitive backup fixture'),
      expected = {
        owner: randomUUID(),
        size: bytes.length,
        sha256: createHash('sha256').update(bytes).digest('hex'),
      };
    let bucketAcl = 'private',
      objectAcl = 'private',
      policy: any = { Statement: [] },
      content = bytes,
      headers: any,
      putHeaders: any;
    headers = {
      'content-length': String(expected.size),
      'x-oss-meta-owner': expected.owner,
      'x-oss-meta-sha256': expected.sha256,
    };
    const transport = {
      async getBucketACL() {
        return { acl: bucketAcl };
      },
      async getBucketPolicy() {
        return { policy };
      },
      async head() {
        return { res: { headers } };
      },
      async getACL() {
        return { acl: objectAcl };
      },
      async getStream() {
        return { stream: Readable.from([content]) };
      },
      async put(_key: string, _path: string, options: any) {
        putHeaders = options.headers;
      },
    };
    const remote = backupRemote(transport as any);
    await remote.assertPrivate();
    bucketAcl = 'public-read';
    await assert.rejects(remote.assertPrivate());
    bucketAcl = 'private';
    policy = { Statement: [{ Effect: 'Allow', Principal: ['*'] }] };
    await assert.rejects(remote.assertPrivate());
    policy = { Statement: [] };
    assert.equal(await remote.inspect('owned.tar.gz', expected), true);
    headers['x-oss-meta-owner'] = 'another-owner';
    await assert.rejects(remote.inspect('owned.tar.gz', expected));
    headers['x-oss-meta-owner'] = expected.owner;
    objectAcl = 'public-read';
    await assert.rejects(remote.inspect('owned.tar.gz', expected));
    objectAcl = 'private';
    content = Buffer.from('x'.repeat(bytes.length));
    await assert.rejects(remote.inspect('owned.tar.gz', expected));
    await remote.put('owned.tar.gz', 'synthetic-unused', expected);
    assert.equal(putHeaders['x-oss-object-acl'], 'private');
    assert.equal(putHeaders['x-oss-forbid-overwrite'], 'true');
    assert.equal(putHeaders['Cache-Control'], 'no-store');
    process.env.SEDGE_BACKUP_OSS_BUCKET = process.env.OSS_BUCKET || 'kai-p';
    assert.throws(() => backupRemote(transport as any), /独立私有桶/);
  } finally {
    keys.forEach((k, i) => {
      if (original[i] === undefined) delete process.env[k];
      else process.env[k] = original[i];
    });
  }
});

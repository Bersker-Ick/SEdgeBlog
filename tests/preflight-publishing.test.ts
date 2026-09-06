import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { openDb } from '../apps/server/src/db.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import { createBackup } from '../apps/server/src/backup.ts';
import { runWorkerOnce } from '../apps/server/src/worker.ts';

test('expired worker lease cannot continue building even when no replacement has claimed it', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-expired-worker-'));
  const db = openDb(':memory:');
  const prepare = db.prepare.bind(db);
  let armed = true;
  let builds = 0;
  try {
    const post = saveContent(db, {
      title: 'Lease fixture',
      path: '/lease',
      body: 'body',
    });
    queueRelease(db, [{ id: post.id, revision: 1 }], []);
    (db as any).prepare = (sql: string) => {
      const statement = prepare(sql);
      if (sql.startsWith('INSERT INTO ops_lock VALUES')) {
        const run = statement.run.bind(statement);
        statement.run = ((...args: any[]) => {
          const result = run(...args);
          if (armed) {
            armed = false;
            queueMicrotask(() => {
              prepare('UPDATE worker_lock SET expires_at=? WHERE id=1').run(
                Date.now() - 1,
              );
            });
          }
          return result;
        }) as typeof statement.run;
      }
      return statement;
    };
    await runWorkerOnce(db, {
      owner: 'expired-worker',
      dataDir: root,
      targets: [],
      hooks: {
        build: async () => {
          builds++;
          throw Error('expired worker');
        },
      } as any,
    });
    assert.equal(armed, false);
    assert.equal(builds, 0);
    assert.equal(
      (prepare('SELECT state FROM jobs').get() as any).state,
      'queued',
    );
  } finally {
    (db as any).prepare = prepare;
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('database-only restore removes source backup and artifact paths while preserving publication confirmation', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-db-restore-'));
  const db = openDb(join(root, 'source', 'blog.sqlite'));
  try {
    const post = saveContent(db, {
      title: 'Restore fixture',
      path: '/restore',
      body: 'body',
    });
    const release = queueRelease(db, [{ id: post.id, revision: 1 }], ['cf']);
    db.prepare(
      "UPDATE releases SET state='built',artifact_dir=? WHERE id=?",
    ).run(
      join(root, 'source', 'releases', release.releaseId),
      release.releaseId,
    );
    db.prepare("UPDATE jobs SET state='succeeded'").run();
    db.prepare(
      'INSERT INTO deployments(id,release_id,target,generation) VALUES(?,?,?,?)',
    ).run('pending-deployment', release.releaseId, 'cf', release.generation);
    await createBackup(db, join(root, 'source'));
    const backup = await createBackup(db, join(root, 'source'));
    const source = join(root, 'source', 'backups', `${backup.id}.sqlite`);
    const destination = join(root, 'restored', 'blog.sqlite');
    await promisify(execFile)(
      process.execPath,
      [
        '--import',
        'tsx',
        'tools/manage.ts',
        'restore',
        '--source',
        source,
        '--destination',
        destination,
      ],
      {
        env: {
          ...process.env,
          SEDGE_ENV_FILE: '',
          SEDGE_DATA_DIR: join(root, 'restored'),
          SEDGE_DB: destination,
        },
      },
    );
    const restored = openDb(destination);
    try {
      const row = restored
        .prepare('SELECT artifact_dir,state FROM releases WHERE id=?')
        .get(release.releaseId) as any;
      assert.equal(row.artifact_dir, null);
      assert.equal(row.state, 'built');
      assert.equal(
        (restored.prepare('SELECT state FROM deployments').get() as any).state,
        'blocked',
      );
      assert.equal(
        (restored.prepare('SELECT count(*) n FROM backups').get() as any).n,
        0,
      );
      assert.equal(
        (
          restored
            .prepare('SELECT restore_locked FROM security_state')
            .get() as any
        ).restore_locked,
        1,
      );
    } finally {
      restored.close();
    }
    assert.equal(
      (db.prepare('SELECT state FROM releases').get() as any).state,
      'built',
    );
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

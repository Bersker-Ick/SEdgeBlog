import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createApp } from '../apps/server/src/app.ts';
import { openDb, now, uid } from '../apps/server/src/db.ts';
import { initAuthorization } from '../apps/server/src/authorization.ts';
import { newSession } from '../apps/server/src/auth.ts';

test('direct backup stops if its session is revoked while copying the database', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-security-review-backup-'));
  const previousRoot = process.env.SEDGE_DATA_DIR;
  process.env.SEDGE_DATA_DIR = root;
  const db = openDb(join(root, 'blog.sqlite'));
  try {
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'synthetic');
    initAuthorization(db);
    const session = newSession(db, 'owner');
    const backup = db.backup.bind(db);
    db.backup = (async (...args: Parameters<typeof db.backup>) => {
      const result = await backup(...args);
      db.prepare('DELETE FROM sessions WHERE token_hash=?').run(
        session.tokenHash,
      );
      return result;
    }) as typeof db.backup;
    const response = await createApp(db).request(
      'http://localhost:3000/api/admin/backups',
      {
        method: 'POST',
        headers: {
          origin: 'http://localhost:3000',
          cookie: `sedge_session=${session.token}`,
          'x-csrf-token': session.csrfToken,
        },
      },
    );
    assert.equal(response.status, 401);
    assert.equal(
      (db.prepare('SELECT count(*) n FROM backups').get() as any).n,
      0,
    );
    assert.deepEqual(await readdir(join(root, 'backups')), []);
  } finally {
    db.close();
    if (previousRoot === undefined) delete process.env.SEDGE_DATA_DIR;
    else process.env.SEDGE_DATA_DIR = previousRoot;
    await rm(root, { recursive: true, force: true });
  }
});

test('backup download rechecks session after asynchronous file inspection', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-security-review-download-'));
  const db = openDb(':memory:');
  try {
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'synthetic');
    initAuthorization(db);
    const session = newSession(db, 'owner');
    const id = uid();
    const path = join(root, `${id}.sqlite`);
    await writeFile(path, 'synthetic private backup', { mode: 0o600 });
    db.prepare('INSERT INTO backups VALUES(?,?,?,?)').run(id, path, now(), 24);
    const prepare = db.prepare.bind(db);
    db.prepare = ((sql: string) => {
      const statement = prepare(sql);
      if (sql === 'SELECT path FROM backups WHERE id=?') {
        const get = statement.get.bind(statement);
        statement.get = ((...args: any[]) => {
          const row = get(...args);
          queueMicrotask(() =>
            prepare('DELETE FROM sessions WHERE token_hash=?').run(
              session.tokenHash,
            ),
          );
          return row;
        }) as typeof statement.get;
      }
      return statement;
    }) as typeof db.prepare;
    const response = await createApp(db).request(
      `http://localhost:3000/api/admin/backups/${id}`,
      {
        headers: { cookie: `sedge_session=${session.token}` },
      },
    );
    assert.equal(response.status, 401);
    assert.doesNotMatch(await response.text(), /synthetic private backup/);
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

import { initAuthorization } from '../apps/server/src/authorization.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { openDb, type Db } from '../apps/server/src/db.ts';
import { createApp } from '../apps/server/src/app.ts';
import {
  passwordHash,
  newSession,
  getSession,
} from '../apps/server/src/auth.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import {
  addComment,
  moderate,
  replyToComment,
} from '../apps/server/src/interactions.ts';
import {
  moderationSettings,
  runReplyNotification,
} from '../apps/server/src/moderation.ts';

for (const mutation of ['password-change', 'delete-recreate'] as const) {
  test(`login cannot issue session from old password when ${mutation} occurs during verification`, async () => {
    const db = openDb(':memory:');
    const original = await passwordHash('original-password'),
      replacement = await passwordHash('replacement-password');
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', original);
    const previousSession = newSession(db, 'owner');
    const app = createApp(db),
      prepare = db.prepare.bind(db);
    let armed = true,
      changed = false;
    // Deterministically interleave a committed account mutation after the login
    // hash is read and before asynchronous scrypt returns; no timing sleeps.
    (db as any).prepare = (sql: string) => {
      const statement = prepare(sql);
      if (sql === 'SELECT password_hash FROM admins WHERE username=?') {
        const get = statement.get.bind(statement);
        statement.get = ((...args: any[]) => {
          const row = get(...args);
          if (armed) {
            armed = false;
            queueMicrotask(() => {
              db.transaction(() => {
                prepare('DELETE FROM sessions WHERE username=?').run('owner');
                if (mutation === 'delete-recreate') {
                  prepare('DELETE FROM admins WHERE username=?').run('owner');
                  prepare('INSERT INTO admins VALUES(?,?)').run(
                    'owner',
                    replacement,
                  );
                } else
                  prepare(
                    'UPDATE admins SET password_hash=? WHERE username=?',
                  ).run(replacement, 'owner');
                changed = true;
              })();
            });
          }
          return row;
        }) as typeof statement.get;
      }
      return statement;
    };
    try {
      const response = await app.request('/api/auth/login', {
        method: 'POST',
        headers: { 'content-type': 'application/json', Origin:'http://localhost:3000' },
        body: JSON.stringify({
          username: 'owner',
          password: 'original-password',
        }),
      });
      assert.equal(changed, true);
      assert.equal(response.status, 401);
      assert.equal(response.headers.get('set-cookie'), null);
      assert.equal(
        (prepare('SELECT count(*) n FROM sessions').get() as any).n,
        0,
      );
      assert.equal(getSession(db, previousSession.token), null);
    } finally {
      (db as any).prepare = prepare;
      db.close();
    }
  });
}
function queueNotification(db: Db) {
  const post = saveContent(db, {
    title: '通知测试',
    path: '/notice',
    body: 'body',
  });
  queueRelease(db, [{ id: post.id, revision: 1 }], []);
  db.prepare('UPDATE moderation_settings SET value=? WHERE id=1').run(
    JSON.stringify({ ...moderationSettings(db), replyNotifications: true }),
  );
  const parent = addComment(db, post.id, 'reader', {
    operationId: randomUUID(),
    name: 'reader',
    email: 'reader@example.invalid',
    body: 'notify me',
    notifyReplies: true,
  }).data.commentId;
  moderate(db, parent, 'approved', []);
  return replyToComment(db, parent, 'owner', {
    body: 'reply',
    operationId: randomUUID(),
  }).id as string;
}
test('a worker without ownership neither recovers nor sends reply notifications', async () => {
  const db = openDb(':memory:'),
    old = process.env.SEDGE_SMTP_FROM;
  process.env.SEDGE_SMTP_FROM = 'sender@example.invalid';
  try {
    const id = queueNotification(db);
    let sent = 0;
    assert.equal(
      await runReplyNotification(
        db,
        async () => {
          sent++;
        },
        () => false,
      ),
      false,
    );
    assert.equal(sent, 0);
    assert.equal(
      (
        db
          .prepare('SELECT state FROM reply_notifications WHERE reply_id=?')
          .get(id) as any
      ).state,
      'queued',
    );
    db.prepare(
      "UPDATE reply_notifications SET state='sending' WHERE reply_id=?",
    ).run(id);
    await runReplyNotification(
      db,
      async () => {
        sent++;
      },
      () => false,
    );
    assert.equal(
      (
        db
          .prepare('SELECT state FROM reply_notifications WHERE reply_id=?')
          .get(id) as any
      ).state,
      'sending',
    );
    assert.equal(sent, 0);
  } finally {
    if (old === undefined) delete process.env.SEDGE_SMTP_FROM;
    else process.env.SEDGE_SMTP_FROM = old;
    db.close();
  }
});
test('losing worker ownership during sending preserves pending result for the next owner without resend', async () => {
  const db = openDb(':memory:'),
    old = process.env.SEDGE_SMTP_FROM;
  process.env.SEDGE_SMTP_FROM = 'sender@example.invalid';
  try {
    const id = queueNotification(db);
    let owns = true,
      sent = 0;
    await runReplyNotification(
      db,
      async () => {
        sent++;
        owns = false;
      },
      () => owns,
    );
    assert.equal(
      (
        db
          .prepare('SELECT state FROM reply_notifications WHERE reply_id=?')
          .get(id) as any
      ).state,
      'sending',
    );
    await runReplyNotification(
      db,
      async () => {
        sent++;
      },
      () => true,
    );
    assert.equal(sent, 1);
    assert.equal(
      (
        db
          .prepare('SELECT state FROM reply_notifications WHERE reply_id=?')
          .get(id) as any
      ).state,
      'unknown',
    );
  } finally {
    if (old === undefined) delete process.env.SEDGE_SMTP_FROM;
    else process.env.SEDGE_SMTP_FROM = old;
    db.close();
  }
});
test('deleting and recreating a username invalidates old sessions, draft receipts and account identity', async () => {
  const db = openDb(':memory:');
  try {
    const password = 'current-password',
      encoded = await passwordHash(password);
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', encoded);
    initAuthorization(db);
    db.prepare('INSERT INTO admins VALUES(?,?)').run('writer', encoded);
    const owner = newSession(db, 'owner'),
      writer = newSession(db, 'writer');
    const app = createApp(db);
    db.prepare('INSERT INTO writing_operations VALUES(?,?,?,?,?)').run(
      'writer',
      randomUUID(),
      'hash',
      JSON.stringify({ privateDraft: 'previous identity' }),
      new Date().toISOString(),
    );
    const request = (path: string, method: string, body: unknown) =>
      app.request('/api/admin/accounts' + path, {
        method,
        headers: {
          cookie: `sedge_session=${owner.token}`,
          'x-csrf-token': owner.csrfToken,
          'content-type': 'application/json',
        },
        body: JSON.stringify(body),
      });
    assert.equal(
      (await request('/writer', 'DELETE', { currentPassword: password }))
        .status,
      200,
    );
    assert.equal(
      (
        await request('', 'POST', {
          username: 'writer',
          password: 'new-writer-password',
          currentPassword: password,
        })
      ).status,
      201,
    );
    const recreated = newSession(db, 'writer');
    assert.notEqual(recreated.accountId, writer.accountId);
    assert.equal(getSession(db, writer.token), null);
    assert.equal(
      (
        db
          .prepare(
            "SELECT count(*) n FROM writing_operations WHERE username='writer'",
          )
          .get() as any
      ).n,
      0,
    );
  } finally {
    db.close();
  }
});
test('worker losing its lock during operations sampling preserves the new owners running jobs', async () => {
  const { mkdtemp, rm } = await import('node:fs/promises');
  const { join } = await import('node:path');
  const { tmpdir } = await import('node:os');
  const { runWorkerOnce } = await import('../apps/server/src/worker.ts');
  const root = await mkdtemp(join(tmpdir(), 'sedge-worker-ownership-')),
    db = openDb(':memory:');
  const prepare = db.prepare.bind(db);
  let armed = true,
    builds = 0,
    interleaved = false;
  try {
    const post = saveContent(db, {
      title: '发布任务',
      path: '/worker-ownership',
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
              prepare(
                "UPDATE worker_lock SET owner='new-owner',expires_at=? WHERE id=1",
              ).run(Date.now() + 45000);
              prepare(
                "UPDATE jobs SET state='running',lease_owner='new-owner'",
              ).run();
              prepare("UPDATE releases SET state='building'").run();
              interleaved = true;
            });
          }
          return result;
        }) as typeof statement.run;
      }
      return statement;
    };
    await runWorkerOnce(db, {
      owner: 'old-owner',
      dataDir: root,
      targets: [],
      hooks: {
        build: async () => {
          builds++;
          throw Error('old owner must not build');
        },
      } as any,
    });
    assert.equal(interleaved, true);
    assert.equal(builds, 0);
    assert.equal(
      (prepare('SELECT state,lease_owner FROM jobs').get() as any).state,
      'running',
    );
    assert.equal(
      (prepare('SELECT state,lease_owner FROM jobs').get() as any).lease_owner,
      'new-owner',
    );
  } finally {
    (db as any).prepare = prepare;
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

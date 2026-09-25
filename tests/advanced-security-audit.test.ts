import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { runWorkerOnce } from '../apps/server/src/worker.ts';
import { openDb, type Db } from '../apps/server/src/db.ts';
import { passwordHash, newSession } from '../apps/server/src/auth.ts';
import {
  initAuthorization,
  ownContent,
  resolveActor,
  type AccountActor,
} from '../apps/server/src/authorization.ts';
import { saveContent, settings } from '../apps/server/src/content.ts';
import {
  submitReview,
  decideReview,
  queueAuthorizedRelease,
  validateReleaseGrant,
  queueServiceRefresh,
} from '../apps/server/src/reviews.ts';
import { createApp } from '../apps/server/src/app.ts';
import { AppError } from '../apps/server/src/errors.ts';
async function fixture() {
  const db = openDb(':memory:'),
    password = await passwordHash('audit-test-password');
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', password);
  initAuthorization(db);
  for (const [username, role] of [
    ['writer', 'author'],
    ['reviewer', 'editor'],
    ['other', 'author'],
  ]) {
    db.prepare('INSERT INTO admins VALUES(?,?)').run(username, password);
    initAuthorization(db);
    db.prepare(
      'UPDATE account_profiles SET role=? WHERE account_id=(SELECT id FROM account_ids WHERE username=?)',
    ).run(role, username);
  }
  return {
    db,
    owner: resolveActor(db, 'owner'),
    writer: resolveActor(db, 'writer'),
    reviewer: resolveActor(db, 'reviewer'),
    other: resolveActor(db, 'other'),
  };
}
function draft(db: Db, actor: AccountActor, path: string) {
  const content = saveContent(db, {
    title: path,
    path,
    body: 'Private unpublished revision',
  });
  ownContent(db, content.id, actor);
  return content;
}
function approved(
  db: Db,
  writer: AccountActor,
  reviewer: AccountActor,
  path: string,
) {
  const content = draft(db, writer, path),
    review = submitReview(db, writer, content.id, {
      operationId: randomUUID(),
      revision: content.revision,
    });
  decideReview(db, reviewer, review.id, {
    operationId: randomUUID(),
    baseVersion: review.version,
    decision: 'approved',
    note: '',
  });
  return { content, review };
}
function safeRelease(
  db: Db,
  create: () => { releaseId: string },
  contentId: string,
) {
  let release;
  try {
    release = create();
  } catch (error) {
    assert.ok(
      error instanceof AppError,
      'must reject with an explicit authorization/state error',
    );
    return;
  }
  let blocked = false;
  try {
    validateReleaseGrant(db, release.releaseId);
  } catch (error) {
    assert.ok(error instanceof AppError);
    blocked = true;
  }
  const bundle = JSON.parse(
    (
      db
        .prepare('SELECT bundle FROM releases WHERE id=?')
        .get(release.releaseId) as any
    ).bundle,
  );
  assert.ok(
    blocked ||
      !bundle.contents.some((c: any) => c.id === contentId && c.revision === 1),
    'an unapproved, never-deployed selection must not acquire fresh publication authority',
  );
}
test('recovery sessions require step-up for sensitive settings and integrations', async () => {
  const { db } = await fixture();
  try {
    const session = newSession(db, 'owner', 'recovery');
    const app = createApp(db);
    const headers = {
      cookie: `sedge_session=${session.token}`,
      origin: 'http://localhost:3000',
      'x-csrf-token': session.csrfToken,
      'content-type': 'application/json',
    };
    const requests = [
      ['PUT', '/api/admin/settings', settings(db)],
      ['PUT', '/api/admin/plugins/ai', {}],
      ['POST', '/api/admin/themes/install', {}],
      ['PUT', '/api/admin/analytics/settings', {}],
      ['POST', '/api/admin/contents/missing/summarize', {}],
    ] as const;
    for (const [method, path, body] of requests) {
      const response = await app.request(path, {
        method,
        headers,
        body: JSON.stringify(body),
      });
      assert.equal(response.status, 403, `${method} ${path}`);
      assert.equal(((await response.json()) as any).error.code, 'STEP_UP_REQUIRED');
    }
    const plugins = await app.request('/api/admin/plugins', { headers });
    assert.equal(plugins.status, 200);
  } finally {
    db.close();
  }
});

test('review submit receipt is inaccessible after content is transferred to another author', async () => {
  const { db, writer, other } = await fixture();
  try {
    const content = draft(db, writer, '/ownership'),
      input = { operationId: randomUUID(), revision: 1 };
    submitReview(db, writer, content.id, input);
    db.prepare(
      'UPDATE content_ownership SET account_id=? WHERE content_id=?',
    ).run(other.accountId, content.id);
    assert.throws(
      () => submitReview(db, writer, content.id, input),
      (e: any) => e.code === 'FORBIDDEN',
    );
  } finally {
    db.close();
  }
});
test('authors cannot approve themselves, read another author review or post review comments', async () => {
  const { db, writer, reviewer, other } = await fixture();
  try {
    const content = draft(db, reviewer, '/self-review'),
      review = submitReview(db, reviewer, content.id, {
        operationId: randomUUID(),
        revision: 1,
      });
    assert.throws(
      () =>
        decideReview(db, reviewer, review.id, {
          operationId: randomUUID(),
          baseVersion: 1,
          decision: 'approved',
          note: '',
        }),
      (e: any) => e.code === 'SELF_REVIEW',
    );
    const own = draft(db, writer, '/private-review'),
      privateReview = submitReview(db, writer, own.id, {
        operationId: randomUUID(),
        revision: 1,
      }),
      s = newSession(db, other.username),
      app = createApp(db),
      headers = {
        cookie: `sedge_session=${s.token}`,
        origin: 'http://localhost:3000',
        'x-csrf-token': s.csrfToken,
        'content-type': 'application/json',
      };
    assert.equal(
      (await app.request(`/api/admin/reviews/${privateReview.id}`, { headers }))
        .status,
      403,
    );
    assert.equal(
      (
        await app.request(`/api/admin/reviews/${privateReview.id}/comments`, {
          method: 'POST',
          headers,
          body: JSON.stringify({
            operationId: randomUUID(),
            baseVersion: 1,
            body: 'unauthorized',
          }),
        })
      ).status,
      403,
    );
  } finally {
    db.close();
  }
});
test('queued publication remains blocked after its reviewer cancels approval', async () => {
  const { db, writer, reviewer } = await fixture();
  try {
    const { content, review } = approved(
        db,
        writer,
        reviewer,
        '/revoked-approval',
      ),
      queued = queueAuthorizedRelease(
        db,
        reviewer,
        [{ id: content.id, revision: 1 }],
        [],
      );
    db.prepare(
      "UPDATE review_requests SET state='cancelled',version=version+1 WHERE id=?",
    ).run(review.id);
    assert.throws(() => validateReleaseGrant(db, queued.releaseId));
  } finally {
    db.close();
  }
});
test('service refresh cannot launder a selected but cancelled never-deployed revision', async () => {
  const { db, writer, reviewer } = await fixture();
  try {
    const { content, review } = approved(
      db,
      writer,
      reviewer,
      '/service-bypass',
    );
    queueAuthorizedRelease(db, reviewer, [{ id: content.id, revision: 1 }], []);
    db.prepare(
      "UPDATE review_requests SET state='cancelled',version=version+1 WHERE id=?",
    ).run(review.id);
    assert.deepEqual(queueServiceRefresh(db, ['target-a']), []);
  } finally {
    db.close();
  }
});
test('publishing another article cannot include an unapproved never-deployed selection outside its grant', async () => {
  const { db, writer, reviewer, owner } = await fixture();
  try {
    const { content, review } = approved(
      db,
      writer,
      reviewer,
      '/inherited-bypass',
    );
    queueAuthorizedRelease(db, reviewer, [{ id: content.id, revision: 1 }], []);
    db.prepare(
      "UPDATE review_requests SET state='cancelled',version=version+1 WHERE id=?",
    ).run(review.id);
    const second = draft(db, owner, '/unrelated');
    safeRelease(
      db,
      () =>
        queueAuthorizedRelease(db, owner, [{ id: second.id, revision: 1 }], []),
      content.id,
    );
  } finally {
    db.close();
  }
});

function deployed(
  db: Db,
  release: { releaseId: string; generation: number },
  target: string,
) {
  db.prepare(
    "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'succeeded')",
  ).run(randomUUID(), release.releaseId, target, release.generation);
  db.prepare("UPDATE releases SET state='built' WHERE id=?").run(
    release.releaseId,
  );
  db.prepare("UPDATE jobs SET state='done' WHERE release_id=?").run(
    release.releaseId,
  );
}
test('service refresh preserves each targets deployed revision and never moves a revision to a new target', async () => {
  const { db, owner } = await fixture();
  try {
    const content = draft(db, owner, '/target-isolation'),
      first = queueAuthorizedRelease(
        db,
        owner,
        [{ id: content.id, revision: 1 }],
        ['a', 'b'],
      );
    deployed(db, first, 'a');
    deployed(db, first, 'b');
    saveContent(
      db,
      {
        title: 'New',
        path: '/target-isolation',
        body: 'Revision two',
        baseRevision: 1,
      },
      content.id,
    );
    const second = queueAuthorizedRelease(
      db,
      owner,
      [{ id: content.id, revision: 2 }],
      ['a'],
    );
    deployed(db, second, 'a');
    const refreshes = queueServiceRefresh(db, ['a', 'b', 'never-deployed']);
    assert.equal(refreshes.length, 2);
    for (const release of refreshes) {
      validateReleaseGrant(db, release.releaseId);
      const row = db
          .prepare('SELECT bundle,targets FROM releases WHERE id=?')
          .get(release.releaseId) as any,
        bundle = JSON.parse(row.bundle),
        targets = JSON.parse(row.targets);
      assert.equal(targets.length, 1);
      assert.equal(
        bundle.contents.find((c: any) => c.id === content.id).revision,
        targets[0] === 'a' ? 2 : 1,
      );
    }
    assert.equal(
      (
        db
          .prepare('SELECT selected_revision FROM contents WHERE id=?')
          .get(content.id) as any
      ).selected_revision,
      2,
    );
  } finally {
    db.close();
  }
});
test('editor can publish an approved article while retaining an already-deployed owner-authorized article', async () => {
  const { db, owner, writer, reviewer } = await fixture();
  try {
    const baseline = draft(db, owner, '/existing-owner-post'),
      first = queueAuthorizedRelease(
        db,
        owner,
        [{ id: baseline.id, revision: 1 }],
        ['a'],
      );
    deployed(db, first, 'a');
    const { content } = approved(db, writer, reviewer, '/editor-new-post');
    const result = queueAuthorizedRelease(
      db,
      reviewer,
      [{ id: content.id, revision: 1 }],
      ['a'],
    );
    validateReleaseGrant(db, result.releaseId);
    const bundle = JSON.parse(
      (
        db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(result.releaseId) as any
      ).bundle,
    );
    assert.ok(bundle.contents.some((c: any) => c.id === baseline.id));
    assert.ok(bundle.contents.some((c: any) => c.id === content.id));
  } finally {
    db.close();
  }
});

test('an inherited historical deployment cannot revive a revoked queued rollback on the target', async () => {
  const { db, owner, writer, reviewer } = await fixture();
  try {
    const { content } = approved(db, writer, reviewer, '/historical-source');
    const first = queueAuthorizedRelease(
      db,
      reviewer,
      [{ id: content.id, revision: 1 }],
      ['a'],
    );
    deployed(db, first, 'a');
    saveContent(
      db,
      {
        title: 'Approved new',
        path: '/historical-source',
        body: 'Second revision',
        baseRevision: 1,
      },
      content.id,
    );
    const review2 = submitReview(db, writer, content.id, {
      operationId: randomUUID(),
      revision: 2,
    });
    decideReview(db, reviewer, review2.id, {
      operationId: randomUUID(),
      baseVersion: 1,
      decision: 'approved',
      note: '',
    });
    const second = queueAuthorizedRelease(
      db,
      reviewer,
      [{ id: content.id, revision: 2 }],
      ['a'],
    );
    deployed(db, second, 'a');
    const rollback = queueAuthorizedRelease(
      db,
      owner,
      [{ id: content.id, revision: 1 }],
      ['a'],
      'Return to earlier revision',
    );
    db.prepare(
      'UPDATE account_profiles SET security_version=security_version+1 WHERE account_id=?',
    ).run(owner.accountId);
    assert.throws(() => validateReleaseGrant(db, rollback.releaseId));
    const other = approved(db, writer, reviewer, '/separate-approved');
    safeRelease(
      db,
      () =>
        queueAuthorizedRelease(
          db,
          reviewer,
          [{ id: other.content.id, revision: 1 }],
          ['a'],
        ),
      content.id,
    );
  } finally {
    db.close();
  }
});
for (const endpoint of ['settings', 'review', 'security-key'] as const)
  test(`an explicitly revoked session cannot finish an in-flight ${endpoint} request`, async () => {
    const { db, owner, writer } = await fixture();
    const prepare = db.prepare.bind(db);
    try {
      const who = endpoint === 'review' ? writer : owner,
        session = newSession(db, who.username),
        app = createApp(db),
        original = settings(db),
        post =
          endpoint === 'review' ? draft(db, writer, '/in-flight-review') : null;
      if (endpoint === 'security-key')
        db.prepare(
          'INSERT INTO account_passkeys VALUES(?,?,?,?,?,?,?,?,?,NULL)',
        ).run(
          'inflight-key',
          owner.accountId,
          Buffer.from([0]),
          0,
          '[]',
          'singleDevice',
          0,
          'Original key',
          new Date().toISOString(),
        );
      const payload = JSON.stringify(
        endpoint === 'settings'
          ? { ...original, title: 'Unauthorized in-flight change' }
          : endpoint === 'review'
            ? { operationId: randomUUID(), revision: 1 }
            : { name: 'Unauthorized name change' },
      );
      let authenticated = false,
        revoked = false;
      (db as any).prepare = (sql: string) => {
        const statement = prepare(sql);
        if (sql.includes('FROM sessions s JOIN session_security')) {
          const get = statement.get.bind(statement);
          statement.get = ((...args: any[]) => {
            const row = get(...args);
            if (row) authenticated = true;
            return row;
          }) as any;
        }
        return statement;
      };
      const body = new ReadableStream<Uint8Array>(
        {
          pull(controller) {
            assert.equal(
              authenticated,
              true,
              'middleware must authenticate before the body-read interleaving',
            );
            prepare('DELETE FROM sessions WHERE token_hash=?').run(
              session.tokenHash,
            );
            revoked = true;
            controller.enqueue(new TextEncoder().encode(payload));
            controller.close();
          },
        },
        { highWaterMark: 0 },
      );
      const path =
        endpoint === 'settings'
          ? '/api/admin/settings'
          : endpoint === 'review'
            ? `/api/admin/contents/${post!.id}/reviews`
            : '/api/admin/security/passkeys/inflight-key';
      const request = new Request(`http://localhost:3000${path}`, {
        method:
          endpoint === 'settings'
            ? 'PUT'
            : endpoint === 'review'
              ? 'POST'
              : 'PATCH',
        headers: {
          origin: 'http://localhost:3000',
          cookie: `sedge_session=${session.token}`,
          'x-csrf-token': session.csrfToken,
          'content-type': 'application/json',
          'content-length': String(Buffer.byteLength(payload)),
        },
        body,
        duplex: 'half',
      } as RequestInit);
      const result = await app.fetch(request);
      assert.equal(revoked, true);
      assert.equal(result.status, 401);
      assert.equal(settings(db).title, original.title);
      if (endpoint === 'security-key')
        assert.equal(
          (
            prepare(
              'SELECT name FROM account_passkeys WHERE credential_id=?',
            ).get('inflight-key') as any
          ).name,
          'Original key',
        );
      if (post)
        assert.equal(
          (
            prepare(
              'SELECT count(*) n FROM review_requests WHERE content_id=?',
            ).get(post.id) as any
          ).n,
          0,
        );
    } finally {
      (db as any).prepare = prepare;
      db.close();
    }
  });

test('worker never calls a deployment provider for a grant revoked after build', async () => {
  const { db, owner } = await fixture(),
    directory = await mkdtemp(join(tmpdir(), 'sedge-grant-worker-'));
  try {
    const content = draft(db, owner, '/worker-authorization'),
      release = queueAuthorizedRelease(
        db,
        owner,
        [{ id: content.id, revision: 1 }],
        ['a'],
      );
    db.prepare("UPDATE jobs SET state='succeeded' WHERE release_id=?").run(
      release.releaseId,
    );
    db.prepare(
      "UPDATE releases SET state='built',artifact_dir=? WHERE id=?",
    ).run(directory, release.releaseId);
    db.prepare(
      "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'queued')",
    ).run(randomUUID(), release.releaseId, 'a', release.generation);
    db.prepare(
      'UPDATE account_profiles SET security_version=security_version+1 WHERE account_id=?',
    ).run(owner.accountId);
    let uploads = 0;
    await runWorkerOnce(db, {
      dataDir: directory,
      targets: [
        {
          id: 'a',
          provider: 'edgeone',
          projectName: 'audit',
          environment: 'preview',
        },
      ],
      hooks: {
        build: async () => {
          throw new Error('unexpected build');
        },
        deploy: async () => {
          uploads++;
          return { state: 'verifying', deploymentId: 'test', url: null };
        },
        reconcile: async () => ({ state: 'unknown' }),
      },
    });
    assert.equal(uploads, 0);
    assert.equal(
      (
        db
          .prepare('SELECT state FROM deployments WHERE release_id=?')
          .get(release.releaseId) as any
      ).state,
      'blocked',
    );
  } finally {
    db.close();
    await rm(directory, { recursive: true, force: true });
  }
});

import { pluginState, updatePlugin } from '../apps/server/src/extensions.ts';
import { saveFeed } from '../apps/server/src/extension-feeds.ts';
import {
  queueFeedRefresh,
  runExtensionJob,
} from '../apps/server/src/extension-jobs.ts';
import { resetSecurityAfterRestore } from '../apps/server/src/security.ts';
import { recoverAccount } from '../tools/recover-account.ts';
import { runWorkerOnce } from '../apps/server/src/worker.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
  authorize,
  ownContent,
} from '../apps/server/src/authorization.ts';
import { newSession, passwordHash } from '../apps/server/src/auth.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import {
  saveWriting,
  writingReceipt,
  batchWriting,
} from '../apps/server/src/writing.ts';
import {
  submitReview,
  decideReview,
  queueAuthorizedRelease,
  validateReleaseGrant,
  resetReviewsAfterRestore,
  queueServiceRefresh,
} from '../apps/server/src/reviews.ts';
import {
  schedulePublish,
  runOperations,
} from '../apps/server/src/operations.ts';
import { createApp } from '../apps/server/src/app.ts';
async function fixture() {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-team-')),
    db = openDb(join(dir, 'blog.sqlite')),
    encoded = await passwordHash('test-team-password-long');
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', encoded);
  initAuthorization(db);
  for (const name of ['admin', 'editor', 'author', 'other']) {
    db.prepare('INSERT INTO admins VALUES(?,?)').run(name, encoded);
    initAuthorization(db);
    db.prepare(
      'UPDATE account_profiles SET role=? WHERE account_id=(SELECT id FROM account_ids WHERE username=?)',
    ).run(name === 'other' ? 'author' : name, name);
  }
  const app = createApp(db);
  return {
    db,
    dir,
    app,
    async close() {
      db.close();
      await rm(dir, { recursive: true, force: true });
    },
  };
}
function request(
  f: any,
  name: string,
  path: string,
  method = 'GET',
  body?: unknown,
) {
  const s = newSession(f.db, name);
  return f.app.request('/api/admin' + path, {
    method,
    headers: {
      Origin: 'http://localhost:3000',
      Cookie: `sedge_session=${s.token}`,
      'X-CSRF-Token': s.csrfToken,
      'Content-Type': 'application/json',
    },
    ...(body ? { body: JSON.stringify(body) } : {}),
  });
}
const draft = (name: string) => ({
  title: name,
  path: `/${name}`,
  body: `private-${name}`,
});
test('all management routes default deny; role restrictions cover export, history, previews, receipts and private settings', async () => {
  const f = await fixture();
  try {
    const author = resolveActor(f.db, 'author'),
      other = resolveActor(f.db, 'other');
    const p = saveWriting(f.db, 'author', {
        operationId: randomUUID(),
        content: draft('one'),
      }),
      q = saveWriting(f.db, 'other', {
        operationId: randomUUID(),
        content: draft('two'),
      });
    for (const path of [
      `/contents/${q.id}`,
      `/contents/${q.id}/revisions`,
      '/export',
      '/backups',
      '/accounts',
      '/themes',
      '/plugins',
      '/settings',
      '/operations',
      '/subscribers',
      '/unregistered-new-route',
    ])
      assert.equal((await request(f, 'author', path)).status, 403, path);
    assert.equal(
      (await request(f, 'author', `/contents/${p.id}/revisions`)).status,
      200,
    );
    const contents = (await (await request(f, 'author', '/contents')).json())
      .data;
    assert.deepEqual(
      contents.map((x: any) => x.id),
      [p.id],
    );
    assert.equal(
      (
        await request(f, 'author', '/preview', 'POST', {
          format: 'markdown',
          body: 'my preview',
        })
      ).status,
      200,
    );
    assert.equal(
      (await request(f, 'author', '/theme-previews', 'POST', {})).status,
      403,
    );
    assert.equal((await request(f, 'editor', '/settings')).status, 403);
    assert.equal((await request(f, 'admin', '/backups')).status, 403);
    assert.equal(
      (await request(f, 'owner', '/unregistered-new-route')).status,
      403,
    );
    assert.equal((await request(f, 'author', '/writing/plugins')).status, 200);
    assert.equal((await request(f, 'author', '/writing/settings')).status, 200);
    assert.throws(() =>
      authorize(f.db, author, 'content.write', { contentId: q.id }),
    );
    assert.throws(() => authorize(f.db, other, 'content.publish'));
  } finally {
    await f.close();
  }
});
test('ownership cannot be forged through legacy save, batch, or an old idempotent receipt after transfer', async () => {
  const f = await fixture();
  try {
    const operationId = randomUUID(),
      input = { operationId, content: draft('owned') };
    const p = saveWriting(f.db, 'author', input);
    f.db
      .prepare('UPDATE content_ownership SET account_id=? WHERE content_id=?')
      .run(resolveActor(f.db, 'other').accountId, p.id);
    assert.throws(
      () => saveWriting(f.db, 'author', input),
      (e: any) => e.code === 'FORBIDDEN',
    );
    assert.throws(
      () => writingReceipt(f.db, 'author', operationId),
      (e: any) => e.code === 'FORBIDDEN',
    );
    assert.equal(
      (
        await request(f, 'author', `/contents/${p.id}`, 'PUT', {
          ...draft('owned'),
          baseRevision: 1,
          owner: 'author',
        })
      ).status,
      403,
    );
    assert.throws(() =>
      batchWriting(f.db, 'author', {
        operationId: randomUUID(),
        action: 'update',
        selections: [{ id: p.id, revision: 1 }],
        patch: { tags: ['stolen'] },
      }),
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT revision FROM contents WHERE id=?')
          .get(p.id) as any
      ).revision,
      1,
    );
  } finally {
    await f.close();
  }
});
test('review freezes submitted revision; cannot self-approve or inherit approval, and revoked grants stop deferred publishing', async () => {
  const f = await fixture();
  try {
    const author = resolveActor(f.db, 'author'),
      editor = resolveActor(f.db, 'editor');
    let p = saveWriting(f.db, 'author', {
      operationId: randomUUID(),
      content: draft('review'),
    });
    const review = submitReview(f.db, author, p.id, {
      operationId: randomUUID(),
      revision: p.revision,
    });
    p = saveWriting(f.db, 'author', {
      operationId: randomUUID(),
      contentId: p.id,
      content: { ...p.content, body: 'new draft', baseRevision: 1 },
    });
    assert.equal(
      (
        f.db
          .prepare('SELECT revision FROM review_requests WHERE id=?')
          .get(review.id) as any
      ).revision,
      1,
    );
    decideReview(f.db, editor, review.id, {
      operationId: randomUUID(),
      baseVersion: 1,
      decision: 'approved',
      note: '可以发布',
    });
    assert.throws(
      () =>
        queueAuthorizedRelease(f.db, editor, [{ id: p.id, revision: 2 }], []),
      (e: any) => e.code === 'APPROVAL_REQUIRED',
    );
    const release = queueAuthorizedRelease(
      f.db,
      editor,
      [{ id: p.id, revision: 1 }],
      [],
    );
    validateReleaseGrant(f.db, release.releaseId);
    submitReview(f.db, author, p.id, {
      operationId: randomUUID(),
      revision: 2,
    });
    assert.throws(() => validateReleaseGrant(f.db, release.releaseId));
    const own = saveContent(f.db, draft('editor-own'));
    ownContent(f.db, own.id, editor);
    const self = submitReview(f.db, editor, own.id, {
      operationId: randomUUID(),
      revision: 1,
    });
    assert.throws(
      () =>
        decideReview(f.db, editor, self.id, {
          operationId: randomUUID(),
          baseVersion: 1,
          decision: 'approved',
          note: '',
        }),
      (e: any) => e.code === 'SELF_REVIEW',
    );
  } finally {
    await f.close();
  }
});
test('last owner and administrator promotion are denied; disabling initiator prevents scheduled release; restore revokes old approval', async () => {
  const f = await fixture();
  try {
    const owner = resolveActor(f.db, 'owner');
    assert.equal(
      (
        await request(
          f,
          'owner',
          `/accounts/${owner.accountId}/role`,
          'PATCH',
          { operationId: randomUUID(), baseVersion: 1, value: 'author' },
        )
      ).status,
      409,
    );
    assert.equal(
      (
        await request(
          f,
          'admin',
          `/accounts/${resolveActor(f.db, 'author').accountId}/role`,
          'PATCH',
          { operationId: randomUUID(), baseVersion: 1, value: 'owner' },
        )
      ).status,
      403,
    );
    const p = saveWriting(f.db, 'owner', {
      operationId: randomUUID(),
      content: draft('schedule'),
    });
    const schedule = schedulePublish(f.db, 'owner', {
      operationId: randomUUID(),
      contentId: p.id,
      revision: 1,
      scheduledAt: new Date(Date.now() + 60000).toISOString(),
      targets: [],
    });
    f.db
      .prepare(
        'UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?',
      )
      .run(owner.accountId);
    f.db
      .prepare(
        "UPDATE ops_schedules SET scheduled_at='2000-01-01T00:00:00.000Z' WHERE id=?",
      )
      .run(schedule.id);
    await runOperations(f.db, { dataDir: f.dir });
    const r = f.db
      .prepare('SELECT state,error FROM ops_schedules WHERE id=?')
      .get(schedule.id) as any;
    assert.equal(r.state, 'failed');
    assert.match(r.error, /重新确认/);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM releases').get() as any).n,
      0,
    );
    resetReviewsAfterRestore(f.db);
    assert.equal(
      (
        f.db
          .prepare(
            "SELECT count(*) n FROM publication_grants WHERE state='active'",
          )
          .get() as any
      ).n,
      0,
    );
  } finally {
    await f.close();
  }
});
test('multiple legacy admins require explicit offline owner selection rather than arbitrary elevation', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-legacy-')),
    db = openDb(join(dir, 'db.sqlite'));
  try {
    for (const name of ['a', 'b'])
      db.prepare('INSERT INTO admins VALUES(?,?)').run(name, 'unused');
    initAuthorization(db);
    assert.throws(
      () => resolveActor(db, 'a'),
      (e: any) => e.code === 'OWNER_SELECTION_REQUIRED',
    );
    assert.equal(
      (
        db
          .prepare("SELECT count(*) n FROM account_profiles WHERE role='owner'")
          .get() as any
      ).n,
      0,
    );
  } finally {
    db.close();
    await rm(dir, { recursive: true, force: true });
  }
});

function markDeployed(
  db: ReturnType<typeof openDb>,
  release: { releaseId: string; generation: number },
  target: string,
) {
  db.prepare("UPDATE releases SET state='built' WHERE id=?").run(
    release.releaseId,
  );
  db.prepare("UPDATE jobs SET state='succeeded' WHERE release_id=?").run(
    release.releaseId,
  );
  db.prepare(
    "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'succeeded')",
  ).run(randomUUID(), release.releaseId, target, release.generation);
}
test('service refresh updates fetched RSS and interaction snapshots while retaining published content and plugin settings', async () => {
  const f = await fixture();
  try {
    const owner = resolveActor(f.db, 'owner'),
      feedPlugin = pluginState(f.db, 'feeds');
    updatePlugin(f.db, 'feeds', {
      baseRevision: feedPlugin.revision,
      enabled: true,
      settings: { ...feedPlugin.settings, title: '已发布订阅' },
    });
    const source = saveFeed(f.db, {
      title: '朋友',
      url: 'https://friend.example/rss',
      enabled: true,
    });
    const p = saveWriting(f.db, 'owner', {
      operationId: randomUUID(),
      content: draft('public'),
    });
    const first = queueAuthorizedRelease(
      f.db,
      owner,
      [{ id: p.id, revision: 1 }],
      ['published'],
    );
    markDeployed(f.db, first, 'published');
    const oldBundle = JSON.parse(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(first.releaseId) as any
      ).bundle,
    );
    saveWriting(f.db, 'owner', {
      operationId: randomUUID(),
      contentId: p.id,
      content: { ...p.content, body: 'UNREVIEWED-DRAFT', baseRevision: 1 },
    });
    const privatePost = saveWriting(f.db, 'author', {
      operationId: randomUUID(),
      content: draft('never-published'),
    });
    // A selected revision without a successful deployment must not become service publication input.
    f.db
      .prepare('UPDATE contents SET selected_revision=2 WHERE id=?')
      .run(p.id);
    f.db
      .prepare('UPDATE contents SET selected_revision=1 WHERE id=?')
      .run(privatePost.id);
    const currentPlugin = pluginState(f.db, 'feeds');
    updatePlugin(f.db, 'feeds', {
      baseRevision: currentPlugin.revision,
      enabled: true,
      settings: { ...currentPlugin.settings, title: '未发布设置' },
    });
    queueFeedRefresh(f.db, source.id, owner);
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => ({
          status: 200,
          url,
          headers: {},
          body: '<rss version="2.0"><channel><title>朋友</title><item><guid>fresh</guid><title>刚抓取的更新</title><link>https://friend.example/fresh</link></item></channel></rss>',
        }),
      },
    });
    f.db
      .prepare(
        'INSERT INTO reactions(subject_id,actor,liked,sequence) VALUES(?,?,1,1)',
      )
      .run(p.id, 'synthetic-reader');
    const [refreshed] = queueServiceRefresh(f.db, [
      'published',
      'never-deployed',
    ]);
    assert.ok(refreshed);
    validateReleaseGrant(f.db, refreshed.releaseId);
    const bundle = JSON.parse(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(refreshed.releaseId) as any
      ).bundle,
    );
    assert.equal(bundle.contents.length, 1);
    assert.equal(bundle.contents[0].revision, 1);
    assert.equal(bundle.contents[0].body, p.content.body);
    assert.equal(bundle.contents[0].snapshot.likes, 1);
    assert.equal(bundle.extensions.feeds[0].title, '刚抓取的更新');
    assert.deepEqual(bundle.extensions.plugins, oldBundle.extensions.plugins);
    assert.deepEqual(
      bundle.extensions.collections,
      oldBundle.extensions.collections,
    );
    assert.equal(JSON.stringify(bundle).includes('UNREVIEWED-DRAFT'), false);
    assert.equal(JSON.stringify(bundle).includes('never-published'), false);
    assert.deepEqual(
      JSON.parse(
        (
          f.db
            .prepare('SELECT targets FROM releases WHERE id=?')
            .get(refreshed.releaseId) as any
        ).targets,
      ),
      ['published'],
    );
  } finally {
    await f.close();
  }
});
test('restore invalidates queued service and legacy work permanently across offline confirmation and worker restart', async () => {
  const f = await fixture();
  try {
    const p = saveWriting(f.db, 'owner', {
      operationId: randomUUID(),
      content: draft('restore-public'),
    });
    const first = queueAuthorizedRelease(
      f.db,
      resolveActor(f.db, 'owner'),
      [{ id: p.id, revision: 1 }],
      ['published'],
    );
    markDeployed(f.db, first, 'published');
    const [service] = queueServiceRefresh(f.db, ['published']);
    assert.ok(service);
    const legacy = queueRelease(
      f.db,
      [{ id: p.id, revision: 1 }],
      ['published'],
    );
    f.db
      .prepare("UPDATE jobs SET state='running' WHERE release_id=?")
      .run(legacy.releaseId);
    f.db
      .prepare("UPDATE releases SET state='building' WHERE id=?")
      .run(legacy.releaseId);
    for (const item of [service, legacy])
      f.db
        .prepare(
          "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'queued')",
        )
        .run(randomUUID(), item.releaseId, 'published', item.generation);
    resetReviewsAfterRestore(f.db);
    resetSecurityAfterRestore(f.db);
    let external = 0;
    const hooks: any = {
      build: async () => {
        external++;
        throw Error('old build executed');
      },
      deploy: async () => {
        external++;
        throw Error('old deploy executed');
      },
      reconcile: async () => {
        external++;
        throw Error('old reconcile executed');
      },
    };
    assert.equal(
      await runWorkerOnce(f.db, { dataDir: f.dir, targets: [], hooks }),
      false,
    );
    recoverAccount(f.db, 'owner', [], true);
    await runWorkerOnce(f.db, { dataDir: f.dir, targets: [], hooks });
    await runWorkerOnce(f.db, { dataDir: f.dir, targets: [], hooks });
    assert.equal(external, 0);
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM service_release_sources')
          .get() as any
      ).n,
      0,
    );
    for (const item of [service, legacy]) {
      assert.equal(
        (
          f.db
            .prepare('SELECT state FROM jobs WHERE release_id=?')
            .get(item.releaseId) as any
        ).state,
        'failed',
      );
      assert.equal(
        (
          f.db
            .prepare('SELECT state FROM releases WHERE id=?')
            .get(item.releaseId) as any
        ).state,
        'failed',
      );
      assert.equal(
        (
          f.db
            .prepare('SELECT state FROM deployments WHERE release_id=?')
            .get(item.releaseId) as any
        ).state,
        'blocked',
      );
    }
  } finally {
    await f.close();
  }
});

test('invalid reviewer role follows owner override reason path; restoring the role cannot revive old approval or grant', async () => {
  const f = await fixture();
  try {
    const author = resolveActor(f.db, 'author'),
      reviewer = resolveActor(f.db, 'editor'),
      owner = resolveActor(f.db, 'owner');
    const p = saveWriting(f.db, 'author', {
      operationId: randomUUID(),
      content: draft('stale-reviewer'),
    });
    const review = submitReview(f.db, author, p.id, {
      operationId: randomUUID(),
      revision: 1,
    });
    decideReview(f.db, reviewer, review.id, {
      operationId: randomUUID(),
      baseVersion: 1,
      decision: 'approved',
      note: '通过',
    });
    const selections = [{ id: p.id, revision: 1 }];
    const oldRelease = queueAuthorizedRelease(f.db, owner, selections, []);
    validateReleaseGrant(f.db, oldRelease.releaseId);
    f.db
      .prepare(
        "UPDATE account_profiles SET role='author',permissions_version=permissions_version+1 WHERE account_id=?",
      )
      .run(reviewer.accountId);
    assert.throws(
      () => validateReleaseGrant(f.db, oldRelease.releaseId),
      (e: any) => e.code === 'PUBLISH_RECONFIRM',
    );
    assert.throws(
      () => queueAuthorizedRelease(f.db, owner, selections, []),
      (e: any) => e.code === 'OVERRIDE_REASON_REQUIRED',
    );
    const overridden = queueAuthorizedRelease(
      f.db,
      owner,
      selections,
      [],
      '审核人权限已变更，由所有者核对后发布',
    );
    validateReleaseGrant(f.db, overridden.releaseId);
    const rejected = await request(f, 'owner', '/publish', 'POST', {
      operationId: randomUUID(),
      selections,
      targets: [],
    });
    assert.equal(rejected.status, 400);
    assert.equal(
      (await rejected.json()).error.code,
      'OVERRIDE_REASON_REQUIRED',
    );
    const apiOverride = await request(f, 'owner', '/publish', 'POST', {
      operationId: randomUUID(),
      selections,
      targets: [],
      reason: '所有者在发布界面核对并覆盖失效审核',
    });
    assert.equal(apiOverride.status, 202);
    validateReleaseGrant(f.db, (await apiOverride.json()).data.releaseId);
    const link = f.db
      .prepare(
        'SELECT g.review_links,g.reason FROM publication_grants g JOIN release_review_links l ON l.grant_id=g.id WHERE l.release_id=?',
      )
      .get(overridden.releaseId) as any;
    assert.equal(JSON.parse(link.review_links)[0].reviewId, null);
    assert.match(link.reason, /所有者核对/);
    f.db
      .prepare(
        "UPDATE account_profiles SET role='editor',permissions_version=permissions_version+1 WHERE account_id=?",
      )
      .run(reviewer.accountId);
    const freshReviewer = resolveActor(f.db, 'editor');
    assert.throws(
      () => validateReleaseGrant(f.db, oldRelease.releaseId),
      (e: any) => e.code === 'PUBLISH_RECONFIRM',
    );
    assert.throws(
      () => queueAuthorizedRelease(f.db, freshReviewer, selections, []),
      (e: any) => e.code === 'APPROVAL_REQUIRED',
    );
    assert.throws(
      () => queueAuthorizedRelease(f.db, owner, selections, []),
      (e: any) => e.code === 'OVERRIDE_REASON_REQUIRED',
    );
    const resubmitted = submitReview(f.db, author, p.id, {
      operationId: randomUUID(),
      revision: 1,
    });
    decideReview(f.db, freshReviewer, resubmitted.id, {
      operationId: randomUUID(),
      baseVersion: 1,
      decision: 'approved',
      note: '重新审核通过',
    });
    validateReleaseGrant(
      f.db,
      queueAuthorizedRelease(f.db, freshReviewer, selections, []).releaseId,
    );
    assert.throws(
      () => validateReleaseGrant(f.db, oldRelease.releaseId),
      (e: any) => e.code === 'PUBLISH_RECONFIRM',
    );
  } finally {
    await f.close();
  }
});
test('disabled reviewer and legacy approval without a permission version require fresh review or explicit override', async () => {
  const f = await fixture();
  try {
    const p = saveWriting(f.db, 'author', {
        operationId: randomUUID(),
        content: draft('legacy-approval'),
      }),
      author = resolveActor(f.db, 'author'),
      reviewer = resolveActor(f.db, 'editor'),
      owner = resolveActor(f.db, 'owner');
    const review = submitReview(f.db, author, p.id, {
      operationId: randomUUID(),
      revision: 1,
    });
    decideReview(f.db, reviewer, review.id, {
      operationId: randomUUID(),
      baseVersion: 1,
      decision: 'approved',
      note: '通过',
    });
    const selections = [{ id: p.id, revision: 1 }],
      old = queueAuthorizedRelease(f.db, owner, selections, []);
    f.db
      .prepare(
        "UPDATE account_profiles SET status='disabled' WHERE account_id=?",
      )
      .run(reviewer.accountId);
    assert.throws(() => validateReleaseGrant(f.db, old.releaseId));
    assert.throws(
      () => queueAuthorizedRelease(f.db, owner, selections, []),
      (e: any) => e.code === 'OVERRIDE_REASON_REQUIRED',
    );
    validateReleaseGrant(
      f.db,
      queueAuthorizedRelease(f.db, owner, selections, [], '所有者核对')
        .releaseId,
    );
    f.db
      .prepare("UPDATE account_profiles SET status='active' WHERE account_id=?")
      .run(reviewer.accountId);
    f.db
      .prepare(
        'UPDATE review_requests SET reviewer_permissions_version=NULL WHERE id=?',
      )
      .run(review.id);
    assert.throws(
      () => validateReleaseGrant(f.db, old.releaseId),
      (e: any) => e.code === 'PUBLISH_RECONFIRM',
    );
    assert.throws(
      () => queueAuthorizedRelease(f.db, reviewer, selections, []),
      (e: any) => e.code === 'APPROVAL_REQUIRED',
    );
    validateReleaseGrant(
      f.db,
      queueAuthorizedRelease(f.db, owner, selections, [], '历史审核重新核对')
        .releaseId,
    );
  } finally {
    await f.close();
  }
});

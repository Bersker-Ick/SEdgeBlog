import { ReviewSubmitInputSchema, ReviewCancelInputSchema, ReviewDecisionInputSchema, ReviewCommentInputSchema } from '@sedge/contracts';
import { freezeExtensions } from './extensions.ts';
import type { Hono } from 'hono';
import { type Db, now, uid } from './db.ts';
import { hash } from './auth.ts';
import { fail } from './errors.ts';
import {
  authorize,
  can,
  resolveActor,
  requestActor,
  type AccountActor,
} from './authorization.ts';
import {
  rowOf,
  revisionOf,
  queueRelease,
  persistRelease,
  releaseIdentity,
  snapshot,
  selectedContent,
} from './content.ts';
export function initReviews(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS review_requests(id TEXT PRIMARY KEY,content_id TEXT NOT NULL,revision INTEGER NOT NULL,content_digest TEXT NOT NULL,submitted_by TEXT NOT NULL,state TEXT NOT NULL,assigned_to TEXT,reviewed_by TEXT,reviewed_at TEXT,decision_note TEXT NOT NULL DEFAULT '',version INTEGER NOT NULL DEFAULT 1,created_at TEXT NOT NULL);
 CREATE UNIQUE INDEX IF NOT EXISTS review_active ON review_requests(content_id) WHERE state='submitted';
 CREATE TABLE IF NOT EXISTS review_comments(id TEXT PRIMARY KEY,request_id TEXT NOT NULL REFERENCES review_requests(id),actor_id TEXT NOT NULL,body TEXT NOT NULL,created_at TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS review_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));
 CREATE TABLE IF NOT EXISTS publication_grants(id TEXT PRIMARY KEY,actor_id TEXT NOT NULL,username TEXT NOT NULL,security_version INTEGER NOT NULL,permissions_version INTEGER NOT NULL,selections TEXT NOT NULL,targets TEXT NOT NULL,review_links TEXT NOT NULL,reason TEXT NOT NULL,state TEXT NOT NULL,created_at TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS release_review_links(release_id TEXT PRIMARY KEY,grant_id TEXT NOT NULL REFERENCES publication_grants(id));
 CREATE TABLE IF NOT EXISTS service_release_sources(release_id TEXT NOT NULL,target TEXT NOT NULL,source_release_id TEXT NOT NULL,PRIMARY KEY(release_id,target));
 CREATE TABLE IF NOT EXISTS schedule_grants(schedule_id TEXT PRIMARY KEY,grant_id TEXT NOT NULL REFERENCES publication_grants(id));
 CREATE TABLE IF NOT EXISTS release_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));`);
  if (
    !(db.prepare('PRAGMA table_info(review_requests)').all() as any[]).some(
      (column) => column.name === 'reviewer_permissions_version',
    )
  )
    db.exec(
      'ALTER TABLE review_requests ADD COLUMN reviewer_permissions_version INTEGER',
    );
}
function operate<T>(
  db: Db,
  actor: AccountActor,
  input: { operationId: string },
  run: () => T,
): T {
  return db.transaction(() => {
    authorize(db, actor, 'content.read');
    const digest = hash(JSON.stringify(input));
    const old = db
      .prepare(
        'SELECT * FROM review_operations WHERE actor_id=? AND operation_id=?',
      )
      .get(actor.accountId, input.operationId) as any;
    if (old) {
      if (old.request_hash !== digest)
        fail(409, 'OPERATION_CONFLICT', '同一次操作的内容已改变');
      return JSON.parse(old.result);
    }
    const result = run();
    db.prepare('INSERT INTO review_operations VALUES(?,?,?,?)').run(
      actor.accountId,
      input.operationId,
      digest,
      JSON.stringify(result),
    );
    return result;
  })();
}
function visibleReview(db: Db, actor: AccountActor, id: string) {
  const row = db
    .prepare('SELECT * FROM review_requests WHERE id=?')
    .get(id) as any;
  if (!row) fail(404, 'NOT_FOUND', '投稿不存在');
  authorize(db, actor, 'content.read', { contentId: row.content_id });
  return row;
}
function reviewView(db: Db, row: any) {
  return {
    id: row.id,
    contentId: row.content_id,
    revision: row.revision,
    title: revisionOf(db, row.content_id, row.revision).title,
    state: row.state,
    submittedBy: row.submitted_by,
    reviewedBy: row.reviewed_by,
    reviewedAt: row.reviewed_at,
    decisionNote: row.decision_note,
    version: row.version,
    createdAt: row.created_at,
  };
}
export function submitReview(
  db: Db,
  actor: AccountActor,
  contentId: string,
  raw: unknown,
) {
  const input = ReviewSubmitInputSchema.parse(raw);
  authorize(db, actor, 'content.write', { contentId });
  return operate(db, actor, { ...input, contentId } as any, () => {
    const current = rowOf(db, contentId);
    if (current.withdrawn || current.revision !== input.revision)
      fail(409, 'REVISION_CONFLICT', '请先保存并读取当前修订，再提交审核');
    db.prepare(
      "UPDATE review_requests SET state='superseded',version=version+1 WHERE content_id=? AND state IN ('submitted','approved')",
    ).run(contentId);
    const id = uid();
    db.prepare(
      "INSERT INTO review_requests(id,content_id,revision,content_digest,submitted_by,state,created_at) VALUES(?,?,?,?,?,'submitted',?)",
    ).run(
      id,
      contentId,
      input.revision,
      hash(JSON.stringify(revisionOf(db, contentId, input.revision))),
      actor.accountId,
      now(),
    );
    return reviewView(db, visibleReview(db, actor, id));
  });
}
export function decideReview(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  const input = ReviewDecisionInputSchema.parse(raw);
  const row = visibleReview(db, actor, id);
  authorize(db, actor, 'content.review', { contentId: row.content_id });
  return operate(db, actor, { ...input, id } as any, () => {
    const current = visibleReview(db, actor, id);
    if (current.state !== 'submitted' || current.version !== input.baseVersion)
      fail(409, 'REVIEW_CHANGED', '投稿状态已改变，请重新读取');
    if (current.submitted_by === actor.accountId)
      fail(403, 'SELF_REVIEW', '不能审核自己提交的稿件，请由其他编辑处理');
    if (
      rowOf(db, current.content_id).withdrawn ||
      current.content_digest !==
        hash(
          JSON.stringify(revisionOf(db, current.content_id, current.revision)),
        )
    )
      fail(409, 'REVIEW_CHANGED', '稿件已撤回或修订不一致');
    db.prepare(
      'UPDATE review_requests SET state=?,reviewed_by=?,reviewed_at=?,decision_note=?,reviewer_permissions_version=?,version=version+1 WHERE id=?',
    ).run(
      input.decision,
      actor.accountId,
      now(),
      input.note,
      actor.permissionsVersion,
      id,
    );
    return reviewView(db, visibleReview(db, actor, id));
  });
}
export function createPublicationGrant(
  db: Db,
  actor: AccountActor,
  selections: { id: string; revision: number }[],
  targets: string[],
  reason = '',
  explicit?: Set<string>,
) {
  authorize(db, actor, 'content.publish');
  const links = selections.map((s) => {
    authorize(db, actor, 'content.publish', { contentId: s.id });
    if (rowOf(db, s.id).withdrawn) fail(409, 'WITHDRAWN', '内容已撤回');
    const digest = hash(JSON.stringify(revisionOf(db, s.id, s.revision)));
    const sources: { target: string; releaseId: string }[] = [];
    if (explicit && !explicit.has(s.id) && targets.length) {
      for (const target of targets) {
        const source = db
          .prepare(
            "SELECT r.id FROM releases r JOIN json_each(r.bundle,'$.contents') c WHERE r.id=(SELECT d.release_id FROM deployments d WHERE d.target=? AND d.state='succeeded' ORDER BY d.generation DESC LIMIT 1) AND r.revoked=0 AND json_extract(c.value,'$.id')=? AND json_extract(c.value,'$.revision')=?",
          )
          .get(target, s.id, s.revision) as any;
        if (source) sources.push({ target, releaseId: source.id });
      }
      if (sources.length === targets.length)
        return { ...s, digest, reviewId: null, sources };
    }
    const review = db
      .prepare(
        "SELECT r.* FROM review_requests r JOIN account_profiles p ON p.account_id=r.reviewed_by WHERE r.content_id=? AND r.revision=? AND r.content_digest=? AND r.state='approved' AND p.status='active' AND p.role IN ('owner','admin','editor') AND r.reviewer_permissions_version=p.permissions_version",
      )
      .get(s.id, s.revision, digest) as any;
    if (!review && !can(db, actor, 'content.override'))
      fail(403, 'APPROVAL_REQUIRED', '此修订尚未通过审核');
    // Owner direct publishing is an explicit capability. Overriding a pending/rejected review needs a reason.
    if (
      !review &&
      db
        .prepare('SELECT 1 FROM review_requests WHERE content_id=?')
        .get(s.id) &&
      !reason.trim()
    )
      fail(400, 'OVERRIDE_REASON_REQUIRED', '请填写跳过本次审核的发布原因');
    return { ...s, digest, reviewId: review?.id ?? null };
  });
  const id = uid();
  db.prepare(
    "INSERT INTO publication_grants VALUES(?,?,?,?,?,?,?,?,?,'active',?)",
  ).run(
    id,
    actor.accountId,
    actor.username,
    actor.securityVersion,
    actor.permissionsVersion,
    JSON.stringify(selections),
    JSON.stringify(targets),
    JSON.stringify(links),
    reason,
    now(),
  );
  return id;
}
export function validateGrant(db: Db, id: string) {
  const grant = db
    .prepare('SELECT * FROM publication_grants WHERE id=?')
    .get(id) as any;
  if (!grant || grant.state !== 'active')
    fail(409, 'PUBLISH_RECONFIRM', '发布授权已失效，请重新确认发布');
  const actor = resolveActor(db, grant.username);
  if (
    actor.accountId !== grant.actor_id ||
    actor.securityVersion !== grant.security_version ||
    actor.permissionsVersion !== grant.permissions_version
  )
    fail(409, 'PUBLISH_RECONFIRM', '发起人权限已变更，请重新确认发布');
  authorize(db, actor, 'content.publish');
  for (const item of JSON.parse(grant.review_links)) {
    if (
      rowOf(db, item.id).withdrawn ||
      hash(JSON.stringify(revisionOf(db, item.id, item.revision))) !==
        item.digest
    )
      fail(409, 'PUBLISH_RECONFIRM', '内容已变更，请重新确认发布');
    if (item.reviewId) {
      const review = db
        .prepare('SELECT * FROM review_requests WHERE id=?')
        .get(item.reviewId) as any;
      if (review?.state !== 'approved' || review.content_digest !== item.digest)
        fail(409, 'PUBLISH_RECONFIRM', '审核批准已失效，请重新确认发布');
      const reviewer = db
        .prepare(
          'SELECT role,status,permissions_version FROM account_profiles WHERE account_id=?',
        )
        .get(review.reviewed_by) as any;
      if (
        !reviewer ||
        reviewer.status !== 'active' ||
        review.reviewer_permissions_version !== reviewer.permissions_version ||
        !['owner', 'admin', 'editor'].includes(reviewer.role)
      )
        fail(409, 'PUBLISH_RECONFIRM', '审核人权限已改变，请重新审核');
    } else if (item.sources?.length) {
      for (const source of item.sources) {
        const deployed = db
          .prepare(
            "SELECT r.bundle FROM releases r JOIN deployments d ON d.release_id=r.id WHERE r.id=? AND d.target=? AND d.state='succeeded' AND r.revoked=0",
          )
          .get(source.releaseId, source.target) as any;
        if (
          !deployed ||
          !JSON.parse(deployed.bundle).contents.some(
            (c: any) => c.id === item.id && c.revision === item.revision,
          )
        )
          fail(409, 'PUBLISH_RECONFIRM', '继承内容的部署来源已失效');
      }
      const requested = JSON.parse(grant.targets);
      if (
        item.sources.length !== requested.length ||
        requested.some(
          (target: string) =>
            !item.sources.some((source: any) => source.target === target),
        )
      )
        fail(409, 'PUBLISH_RECONFIRM', '发布目标与继承来源不一致');
    } else authorize(db, actor, 'content.override');
  }
  return grant;
}
export function queueAuthorizedRelease(
  db: Db,
  actor: AccountActor,
  selections: { id: string; revision: number }[],
  targets: string[],
  reason = '',
) {
  return db.transaction(() => {
    const grantId = createPublicationGrant(
      db,
      actor,
      selectedContent(db, selections).map((c) => ({
        id: c.id,
        revision: c.revision,
      })),
      targets,
      reason,
      new Set(selections.map((s) => s.id)),
    );
    validateGrant(db, grantId);
    const result = queueRelease(db, selections, targets);
    db.prepare('INSERT INTO release_review_links VALUES(?,?)').run(
      result.releaseId,
      grantId,
    );
    return result;
  })();
}
// Selection and target order are normalised so a reordered retry of the same
// operation still matches its original receipt.
function publicationRequestHash(
  operationId: string,
  selections: { id: string; revision: number }[],
  targets: string[],
  reason: string,
) {
  return hash(
    JSON.stringify({
      operationId,
      selections: [...selections]
        .map((s) => ({ id: s.id, revision: s.revision }))
        .sort((a, b) =>
          a.id === b.id ? a.revision - b.revision : a.id < b.id ? -1 : 1,
        ),
      targets: [...targets].sort(),
      reason,
    }),
  );
}
function releaseReceipt(
  db: Db,
  actor: AccountActor,
  operationId: string,
  digest: string,
) {
  const row = db
    .prepare(
      'SELECT request_hash,result FROM release_operations WHERE actor_id=? AND operation_id=?',
    )
    .get(actor.accountId, operationId) as any;
  if (!row) return null;
  if (row.request_hash !== digest)
    fail(
      409,
      'OPERATION_CONFLICT',
      '同一次发布操作的内容已改变，请核对发布记录或使用新的操作号',
    );
  return { ...JSON.parse(row.result), operationId, resolved: true };
}
// queueAuthorizedPublication queues one publish request under the caller's own
// operation id. The release, its tasks and the receipt commit together, so a
// lost response resolves to the same release instead of queueing a second one.
export function queueAuthorizedPublication(
  db: Db,
  actor: AccountActor,
  operationId: string,
  selections: { id: string; revision: number }[],
  targets: string[],
  reason = '',
) {
  const digest = publicationRequestHash(
    operationId,
    selections,
    targets,
    reason,
  );
  // Authorization runs before the receipt lookup so an unauthorized caller
  // cannot learn whether an operation id exists.
  authorize(db, actor, 'content.publish');
  const prior = releaseReceipt(db, actor, operationId, digest);
  if (prior) return prior;
  return db.transaction(() => {
    const concurrent = releaseReceipt(db, actor, operationId, digest);
    if (concurrent) return concurrent;
    const result = queueAuthorizedRelease(
      db,
      actor,
      selections,
      targets,
      reason,
    );
    db.prepare('INSERT INTO release_operations VALUES(?,?,?,?,?)').run(
      actor.accountId,
      operationId,
      digest,
      JSON.stringify(result),
      now(),
    );
    return { ...result, operationId, resolved: true };
  }).immediate();
}
// publicationOperation re-reads a publish receipt so a caller whose response was
// lost can find the original release.
export function publicationOperation(
  db: Db,
  actor: AccountActor,
  operationId: string,
) {
  authorize(db, actor, 'content.publish');
  const row = db
    .prepare(
      'SELECT request_hash,result FROM release_operations WHERE actor_id=? AND operation_id=?',
    )
    .get(actor.accountId, operationId) as any;
  if (!row)
    fail(
      404,
      'OPERATION_NOT_FOUND',
      '尚未找到这次发布的回执，请先核对发布记录，不要直接重新发布',
    );
  return { ...JSON.parse(row.result), operationId, resolved: true };
}
export function queueServiceRefresh(db: Db, targets: string[]) {
  return db.transaction(() => {
    const grouped = new Map<string, string[]>();
    for (const target of targets) {
      const source = db
        .prepare(
          "SELECT r.id FROM releases r JOIN deployments d ON d.release_id=r.id WHERE d.target=? AND d.state='succeeded' ORDER BY r.generation DESC LIMIT 1",
        )
        .get(target) as any;
      if (source)
        grouped.set(source.id, [...(grouped.get(source.id) ?? []), target]);
    }
    const releases = [];
    for (const [sourceId, destinations] of grouped) {
      const row = db
        .prepare('SELECT bundle FROM releases WHERE id=?')
        .get(sourceId) as any;
      const bundle = JSON.parse(row.bundle);
      Object.assign(bundle, releaseIdentity(db));
      bundle.contents = bundle.contents
        .filter((c: any) => !rowOf(db, c.id).withdrawn)
        .map((c: any) => ({ ...c, snapshot: snapshot(db, c.id) }));
      // Refresh fetched public feed items without publishing unrelated plugin/theme drafts.
      if (bundle.extensions?.plugins.some((p: any) => p.id === 'feeds'))
        bundle.extensions.feeds = freezeExtensions(db).feeds;
      const result = persistRelease(db, bundle, destinations, false);
      for (const target of destinations)
        db.prepare('INSERT INTO service_release_sources VALUES(?,?,?)').run(
          result.releaseId,
          target,
          sourceId,
        );
      releases.push(result);
    }
    db.prepare('DELETE FROM snapshot_dirty').run();
    return releases;
  })();
}
export function validateReleaseGrant(db: Db, releaseId: string) {
  const link = db
    .prepare('SELECT grant_id FROM release_review_links WHERE release_id=?')
    .get(releaseId) as any;
  if (link) {
    const grant = validateGrant(db, link.grant_id),
      links = JSON.parse(grant.review_links),
      release = db
        .prepare('SELECT bundle FROM releases WHERE id=?')
        .get(releaseId) as any;
    for (const c of JSON.parse(release.bundle).contents)
      if (
        !links.some(
          (item: any) =>
            item.id === c.id &&
            item.revision === c.revision &&
            item.digest ===
              hash(JSON.stringify(revisionOf(db, c.id, c.revision))),
        )
      )
        fail(
          409,
          'PUBLISH_RECONFIRM',
          '发布包包含未获授权的修订，请重新确认发布',
        );
  } else if (
    db
      .prepare('SELECT 1 FROM service_release_sources WHERE release_id=?')
      .get(releaseId)
  ) {
    const release = db
        .prepare('SELECT bundle,targets FROM releases WHERE id=?')
        .get(releaseId) as any,
      contents = JSON.parse(release.bundle).contents;
    for (const target of JSON.parse(release.targets)) {
      const source = db
        .prepare(
          "SELECT r.bundle FROM service_release_sources s JOIN releases r ON r.id=s.source_release_id JOIN deployments d ON d.release_id=r.id AND d.target=s.target WHERE s.release_id=? AND s.target=? AND d.state='succeeded'",
        )
        .get(releaseId, target) as any;
      if (!source)
        fail(409, 'PUBLISH_RECONFIRM', '已部署来源不可用，请重新确认发布');
      const originals = JSON.parse(source.bundle).contents;
      for (const c of contents) {
        if (
          rowOf(db, c.id).withdrawn ||
          !originals.some(
            (old: any) => old.id === c.id && old.revision === c.revision,
          )
        )
          fail(409, 'PUBLISH_RECONFIRM', '自动快照包含未部署修订');
      }
    }
  }
  // Legacy releases and service refreshes have no grant: they may only contain currently selected revisions.
  else {
    const release = db
      .prepare('SELECT bundle FROM releases WHERE id=?')
      .get(releaseId) as any;
    if (!release) return;
    for (const content of JSON.parse(release.bundle).contents ?? []) {
      const row = rowOf(db, content.id);
      if (row.withdrawn || row.selected_revision !== content.revision)
        fail(409, 'PUBLISH_RECONFIRM', '历史发布需要重新确认选定修订');
    }
  }
}
export function resetReviewsAfterRestore(db: Db) {
  db.exec(
    "UPDATE review_requests SET state='changes_requested',decision_note='备份恢复后需要重新审核',version=version+1 WHERE state IN ('submitted','approved'); UPDATE publication_grants SET state='revoked'; DELETE FROM review_operations; UPDATE deployments SET state='blocked',error='备份恢复后需要重新确认发布' WHERE state='queued'; UPDATE releases SET state='failed',error='备份恢复后需要重新确认发布' WHERE state IN ('queued','building') AND id IN (SELECT release_id FROM jobs WHERE state IN ('queued','running')); UPDATE jobs SET state='failed',lease_owner=NULL,lease_until=NULL WHERE state IN ('queued','running'); DELETE FROM service_release_sources;",
  );
}
export function registerReviewRoutes(app: Hono<any>, db: Db) {
  const actor = (c: any) => requestActor(db, c.get('session'));
  app.get('/api/admin/reviews', (c) => {
    const a = actor(c);
    return c.json({
      data: (
        db
          .prepare(
            'SELECT * FROM review_requests ORDER BY created_at DESC LIMIT 500',
          )
          .all() as any[]
      )
        .filter((r) => can(db, a, 'content.read', { contentId: r.content_id }))
        .map((r) => reviewView(db, r)),
    });
  });
  app.get('/api/admin/reviews/:id', (c) => {
    const a = actor(c),
      r = visibleReview(db, a, c.req.param('id'));
    return c.json({
      data: {
        ...reviewView(db, r),
        content: revisionOf(db, r.content_id, r.revision),
        comments: db
          .prepare(
            'SELECT id,actor_id actorId,body,created_at createdAt FROM review_comments WHERE request_id=? ORDER BY created_at',
          )
          .all(r.id),
      },
    });
  });
  app.post('/api/admin/contents/:id/reviews', async (c) =>
    c.json(
      {
        data: submitReview(db, actor(c), c.req.param('id'), await c.req.json()),
      },
      201,
    ),
  );
  app.post('/api/admin/reviews/:id/decision', async (c) =>
    c.json({
      data: decideReview(db, actor(c), c.req.param('id'), await c.req.json()),
    }),
  );
  app.post('/api/admin/reviews/:id/comments', async (c) => {
    const a = actor(c),
      id = c.req.param('id'),
      input = ReviewCommentInputSchema.parse(await c.req.json());
    visibleReview(db, a, id);
    return c.json({
      data: operate(db, a, { ...input, id } as any, () => {
        const r = visibleReview(db, a, id);
        if (r.version !== input.baseVersion)
          fail(409, 'REVIEW_CHANGED', '投稿已更新，请重新读取');
        const cid = uid();
        db.prepare('INSERT INTO review_comments VALUES(?,?,?,?,?)').run(
          cid,
          id,
          a.accountId,
          input.body,
          now(),
        );
        db.prepare(
          'UPDATE review_requests SET version=version+1 WHERE id=?',
        ).run(id);
        return { id: cid };
      }),
    });
  });
  app.post('/api/admin/reviews/:id/cancel', async (c) => {
    const a = actor(c),
      id = c.req.param('id'),
      input = ReviewCancelInputSchema.parse(await c.req.json());
    const r = visibleReview(db, a, id);
    if (r.submitted_by !== a.accountId && !can(db, a, 'content.review'))
      fail(403, 'FORBIDDEN', '只能撤销自己的投稿');
    return c.json({
      data: operate(db, a, { ...input, id } as any, () => {
        const r = visibleReview(db, a, id);
        if (
          r.version !== input.baseVersion ||
          !['submitted', 'approved'].includes(r.state)
        )
          fail(409, 'REVIEW_CHANGED', '此投稿无法撤销');
        db.prepare(
          "UPDATE review_requests SET state='cancelled',version=version+1 WHERE id=?",
        ).run(id);
        return reviewView(db, visibleReview(db, a, id));
      }),
    });
  });
}

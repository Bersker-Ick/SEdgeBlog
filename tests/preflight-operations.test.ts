import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import { saveWriting } from '../apps/server/src/writing.ts';
import {
  submitReview,
  validateReleaseGrant,
} from '../apps/server/src/reviews.ts';
import {
  schedulePublish,
  runOperations,
} from '../apps/server/src/operations.ts';

test('scheduled override preserves its approved reason and frozen revision at execution', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-preflight-schedule-'));
  const db = openDb(join(dir, 'blog.sqlite'));
  try {
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'unused');
    initAuthorization(db);
    const post = saveWriting(db, 'owner', {
      operationId: randomUUID(),
      content: {
        title: '待审核文章',
        path: '/scheduled-review',
        body: 'frozen',
      },
    });
    submitReview(db, resolveActor(db, 'owner'), post.id, {
      operationId: randomUUID(),
      revision: post.revision,
    });
    const input = {
      operationId: randomUUID(),
      contentId: post.id,
      revision: post.revision,
      scheduledAt: new Date(Date.now() + 3600000).toISOString(),
      targets: [],
    };
    assert.throws(
      () => schedulePublish(db, 'owner', input),
      (e: any) => e.code === 'OVERRIDE_REASON_REQUIRED',
    );
    const reason = '已核对正文，按既定时间发布';
    const schedule = schedulePublish(db, 'owner', { ...input, reason });
    saveWriting(db, 'owner', {
      operationId: randomUUID(),
      contentId: post.id,
      content: {
        ...post.content,
        body: 'new private draft',
        baseRevision: post.revision,
      },
    });
    db.prepare(
      "UPDATE ops_schedules SET scheduled_at='2000-01-01T00:00:00.000Z' WHERE id=?",
    ).run(schedule.id);
    await runOperations(db, { dataDir: dir });
    const result = db
      .prepare('SELECT state,error,release_id FROM ops_schedules WHERE id=?')
      .get(schedule.id) as any;
    assert.equal(result.state, 'queued', result.error);
    validateReleaseGrant(db, result.release_id);
    const grant = db
      .prepare(
        'SELECT g.reason FROM publication_grants g JOIN release_review_links l ON l.grant_id=g.id WHERE l.release_id=?',
      )
      .get(result.release_id) as any;
    assert.equal(grant.reason, reason);
    const release = db
      .prepare('SELECT bundle FROM releases WHERE id=?')
      .get(result.release_id) as any;
    assert.equal(JSON.parse(release.bundle).contents[0].body, 'frozen');
    await runOperations(db, { dataDir: dir });
    assert.equal(
      (db.prepare('SELECT count(*) n FROM releases').get() as any).n,
      1,
    );
  } finally {
    db.close();
    await rm(dir, { recursive: true, force: true });
  }
});

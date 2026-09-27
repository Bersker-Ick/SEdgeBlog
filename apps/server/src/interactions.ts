import { AdminCommentReplyInputSchema } from '@sedge/contracts';
import { queueServiceRefresh } from './reviews.ts';
import { CommentInputSchema, LikeInputSchema } from '@sedge/contracts';
import { type Db, uid, now, audit } from './db.ts';
import {
  publicSubject,
  snapshot,
  settings,
  invalidateReleases,
} from './content.ts';
import { hash, rateLimit } from './auth.ts';
import { fail } from './errors.ts';
import {
  spamReason,
  recordCommentPreferences,
  queueReplyNotification,
} from './moderation.ts';
export const ADMIN_COMMENT_PAGE_MAX = 200;
const commentCursorPrefix = 'c1.';
// 新建页的游标是 (created_at,id) 复合键，失效游标不会被当成"回到第一页"。
function encodeCommentCursor(row: { created_at: string; id: string }) {
  return (
    commentCursorPrefix +
    Buffer.from(`${row.created_at}\x1f${row.id}`).toString('base64url')
  );
}
function decodeCommentCursor(raw: string) {
  if (!raw.startsWith(commentCursorPrefix))
    fail(400, 'INVALID_CURSOR', '分页游标无效，请重新加载');
  const decoded = Buffer.from(raw.slice(commentCursorPrefix.length), 'base64url')
    .toString()
    .split('\x1f');
  if (decoded.length !== 2 || !decoded[0] || !decoded[1])
    fail(400, 'INVALID_CURSOR', '分页游标无效，请重新加载');
  return { createdAt: decoded[0], id: decoded[1] };
}
export type AdminCommentPage = {
  items: unknown[];
  nextCursor: string | null;
  hasMore: boolean;
};
export function adminCommentPage(
  db: Db,
  input: { status?: string; limit?: number | string; cursor?: string },
): AdminCommentPage {
  const status = input.status || '';
  if (status && !['pending', 'approved', 'hidden'].includes(status))
    fail(400, 'INVALID_STATUS', '审核状态无效');
  const limit = Math.min(
    ADMIN_COMMENT_PAGE_MAX,
    Math.max(1, Math.floor(Number(input.limit) || 50)),
  );
  const where: string[] = [],
    params: unknown[] = [];
  if (status) {
    where.push('status=?');
    params.push(status);
  }
  if (input.cursor) {
    const cursor = decodeCommentCursor(input.cursor);
    where.push('(created_at<? OR (created_at=? AND id<?))');
    params.push(cursor.createdAt, cursor.createdAt, cursor.id);
  }
  const clause = where.length ? ' WHERE ' + where.join(' AND ') : '';
  const rows = db
    .prepare(
      'SELECT id,subject_id,parent_id,name,email,website,body,status,is_admin,created_at FROM comments' +
        clause +
        ' ORDER BY created_at DESC,id DESC LIMIT ?',
    )
    .all(...params, limit + 1) as any[];
  const hasMore = rows.length > limit;
  const page = hasMore ? rows.slice(0, limit) : rows;
  return {
    items: decorateAdminComments(db, page),
    nextCursor:
      hasMore && page.length
        ? encodeCommentCursor(page[page.length - 1])
        : null,
    hasMore,
  };
}
export function adminComments(
  db: Db,
  status?: string,
): unknown[] {
  if (status && !['pending', 'approved', 'hidden'].includes(status))
    fail(400, 'INVALID_STATUS', '审核状态无效');
  const rows = db
    .prepare(
      'SELECT id,subject_id,parent_id,name,email,website,body,status,is_admin,created_at FROM comments' +
        (status ? ' WHERE status=?' : '') +
        ' ORDER BY created_at DESC,id DESC LIMIT 500',
    )
    .all(...(status ? [status] : [])) as any[];
  return decorateAdminComments(db, rows);
}
// Moderation reasons and subject titles are read for the whole page at once:
// a 500 comment backlog must not turn into a thousand single-row lookups.
function decorateAdminComments(db: Db, rows: any[]) {
  if (!rows.length) return [];
  const reasons = new Map(
    (
      db
        .prepare(
          `SELECT comment_id,reason FROM comment_preferences WHERE comment_id IN (${rows
            .map(() => '?')
            .join(',')})`,
        )
        .all(...rows.map((r) => r.id)) as any[]
    ).map((r) => [r.comment_id, r.reason]),
  );
  const subjectIds = [...new Set(rows.map((r) => r.subject_id))];
  const subjects = new Map(
    (
      db
        .prepare(
          `SELECT c.id,r.value FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.revision WHERE c.id IN (${subjectIds
            .map(() => '?')
            .join(',')})`,
        )
        .all(...subjectIds) as any[]
    ).map((r) => [
      r.id,
      (JSON.parse(r.value as string) as { title?: string }).title || '',
    ]),
  );
  return rows.map((r) => ({
    id: r.id,
    subjectId: r.subject_id,
    parentId: r.parent_id,
    name: r.name,
    email: r.email,
    website: r.website,
    body: r.body,
    status: r.status,
    isAdmin: !!r.is_admin,
    createdAt: r.created_at,
    moderationReason: reasons.get(r.id) || '',
    subjectTitle: subjects.get(r.subject_id) || '',
  }));
}
function previous(db: Db, actor: string, op: string, digest: string) {
  const r = db
    .prepare(
      'SELECT request_hash,result FROM operations WHERE actor=? AND operation_id=?',
    )
    .get(actor, op) as { request_hash: string; result: string } | undefined;
  if (r && r.request_hash !== digest)
    fail(
      409,
      'OPERATION_CONFLICT',
      '这次操作的内容已经改变，请恢复原内容重试或开始新操作',
    );
  return r ? JSON.parse(r.result) : null;
}
function remember(
  db: Db,
  actor: string,
  op: string,
  digest: string,
  result: unknown,
) {
  db.prepare('INSERT INTO operations VALUES(?,?,?,?,?)').run(
    actor,
    op,
    digest,
    JSON.stringify(result),
    now(),
  );
}
export function addComment(
  db: Db,
  subjectId: string,
  actor: string,
  raw: unknown,
) {
  const input = CommentInputSchema.parse(raw);
  const { notifyReplies, ...legacyInput } = input;
  const digest = hash(
    JSON.stringify({
      kind: 'comment',
      subjectId,
      ...legacyInput,
      ...(notifyReplies ? { notifyReplies } : {}),
    }),
  );
  return db.transaction(() => {
    const existing = previous(db, actor, input.operationId, digest);
    if (existing) return { data: existing, repeated: true };
    const content = publicSubject(db, subjectId);
    if (!content.commentEnabled)
      fail(403, 'COMMENTS_CLOSED', '这里已关闭新评论');
    if (input.honeypot) fail(400, 'INVALID_COMMENT', '评论未提交，请检查输入');
    rateLimit(db, `comment:${actor}`, 6, 600);
    if (input.parentId) {
      const parent = db
        .prepare('SELECT subject_id,status FROM comments WHERE id=?')
        .get(input.parentId) as
        { subject_id: string; status: string } | undefined;
      if (
        !parent ||
        parent.subject_id !== subjectId ||
        parent.status !== 'approved'
      )
        fail(400, 'INVALID_PARENT', '回复的评论不可用，请重新选择');
    }
    const id = uid();
    const stamp = now();
    const reason = spamReason(db, input, subjectId);
    db.prepare('INSERT INTO comments VALUES(?,?,?,?,?,?,?,?,?,?,?)').run(
      id,
      subjectId,
      input.parentId,
      actor,
      input.name,
      input.email,
      input.website,
      input.body,
      reason ? 'hidden' : 'pending',
      0,
      stamp,
    );
    recordCommentPreferences(db, id, input.notifyReplies, reason);
    const result = {
      operationId: input.operationId,
      commentId: id,
      status: 'pending',
      createdAt: stamp,
    };
    remember(db, actor, input.operationId, digest, result);
    return { data: result, repeated: false };
  })();
}
export function like(db: Db, subjectId: string, actor: string, raw: unknown) {
  const input = LikeInputSchema.parse(raw);
  const digest = hash(JSON.stringify({ kind: 'like', subjectId, ...input }));
  return db.transaction(() => {
    const existing = previous(db, actor, input.operationId, digest);
    if (existing) return existing;
    publicSubject(db, subjectId);
    rateLimit(db, `like:${actor}`, 120, 600);
    const old = db
      .prepare(
        'SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?',
      )
      .get(subjectId, actor) as { liked: number; sequence: number } | undefined;
    if (old && input.sequence === old.sequence && input.liked !== !!old.liked)
      fail(409, 'SEQUENCE_CONFLICT', '点赞状态已更新，请刷新后重试');
    if (!old || input.sequence > old.sequence)
      db.prepare(
        'INSERT INTO reactions VALUES(?,?,?,?) ON CONFLICT(subject_id,actor) DO UPDATE SET liked=excluded.liked,sequence=excluded.sequence',
      ).run(subjectId, actor, +input.liked, input.sequence);
    const current = db
      .prepare(
        'SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?',
      )
      .get(subjectId, actor) as { liked: number; sequence: number };
    db.prepare('INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)').run(
      Date.now(),
    );
    const result = {
      likes: snapshot(db, subjectId).likes,
      liked: !!current.liked,
      sequence: current.sequence,
    };
    remember(db, actor, input.operationId, digest, result);
    return result;
  })();
}
export function moderate(
  db: Db,
  id: string,
  status: 'pending' | 'approved' | 'hidden',
  targets: string[],
) {
  return db.transaction(() => {
    const row = db.prepare('SELECT status FROM comments WHERE id=?').get(id) as
      { status: string } | undefined;
    if (!row) fail(404, 'NOT_FOUND', '评论不存在');
    db.prepare('UPDATE comments SET status=? WHERE id=?').run(status, id);
    audit(db, 'comment.' + status, id);
    db.prepare('INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)').run(
      Date.now(),
    );
    if (row.status === 'approved' && status !== 'approved') {
      invalidateReleases(db, 'comment', id);
      return { updated: true, refreshes: queueServiceRefresh(db, targets) };
    }
    return { updated: true };
  })();
}

export function replyToComment(
  db: Db,
  parentId: string,
  username: string,
  raw: unknown,
) {
  const input = AdminCommentReplyInputSchema.parse(raw);
  const operationId = input.operationId || uid(),
    actor = 'admin:' + username,
    digest = hash(
      JSON.stringify({ kind: 'reply', parentId, body: input.body }),
    );
  return db.transaction(() => {
    const existing = previous(db, actor, operationId, digest);
    if (existing) return existing;
    const parent = db
      .prepare('SELECT subject_id,status FROM comments WHERE id=?')
      .get(parentId) as { subject_id: string; status: string } | undefined;
    if (!parent || parent.status !== 'approved')
      fail(400, 'INVALID_PARENT', '请先通过审核，再回复该评论');
    publicSubject(db, parent.subject_id);
    const id = uid(),
      stamp = now();
    db.prepare('INSERT INTO comments VALUES(?,?,?,?,?,?,?,?,?,?,?)').run(
      id,
      parent.subject_id,
      parentId,
      actor,
      settings(db).author,
      '',
      '',
      input.body,
      'approved',
      1,
      stamp,
    );
    audit(db, 'comment.reply', id);
    queueReplyNotification(db, id, parentId);
    db.prepare('INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)').run(
      Date.now(),
    );
    const result = {
      id,
      subjectId: parent.subject_id,
      parentId,
      body: input.body,
      status: 'approved',
      createdAt: stamp,
    };
    remember(db, actor, operationId, digest, result);
    return result;
  })();
}

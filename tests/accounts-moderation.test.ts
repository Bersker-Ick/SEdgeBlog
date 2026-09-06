import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { openDb } from '../apps/server/src/db.ts';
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
  resetModerationAfterRestore,
} from '../apps/server/src/moderation.ts';
import { MailSendError } from '../apps/server/src/extension-jobs.ts';
async function fixture() {
  const db = openDb(':memory:');
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'owner',
    await passwordHash('correct-password'),
  );
  const session = newSession(db, 'owner'),
    app = createApp(db);
  return {
    db,
    session,
    request: (path: string, method = 'GET', body?: unknown) =>
      app.request('/api/admin' + path, {
        method,
        headers: {
          cookie: `sedge_session=${session.token}`,
          'x-csrf-token': session.csrfToken,
          'content-type': 'application/json',
        },
        body: body === undefined ? undefined : JSON.stringify(body),
      }),
  };
}
test('account password proof, last/current protection and session revocation', async () => {
  const f = await fixture();
  try {
    assert.equal((await f.request('/accounts')).status, 200);
    assert.equal(
      (
        await f.request('/accounts', 'POST', {
          username: 'other',
          password: 'another-password',
          currentPassword: 'wrong',
        })
      ).status,
      403,
    );
    assert.equal(
      (
        await f.request('/accounts', 'POST', {
          username: 'other',
          password: 'another-password',
          currentPassword: 'correct-password',
        })
      ).status,
      201,
    );
    const other = newSession(f.db, 'other');
    assert.equal(
      (
        await f.request('/accounts/owner', 'DELETE', {
          currentPassword: 'correct-password',
        })
      ).status,
      400,
    );
    assert.equal(
      (
        await f.request('/accounts/other', 'DELETE', {
          currentPassword: 'correct-password',
        })
      ).status,
      200,
    );
    assert.equal(getSession(f.db, other.token), null);
    assert.equal(
      (
        await f.request('/accounts/password', 'PUT', {
          password: 'replacement-password',
          currentPassword: 'correct-password',
        })
      ).status,
      200,
    );
    assert.equal(getSession(f.db, f.session.token), null);
    assert.equal((await f.request('/accounts')).status, 401);
  } finally {
    f.db.close();
  }
});
function comment(body = '留言正文', notifyReplies = false) {
  return {
    operationId: randomUUID(),
    name: '读者',
    email: 'reader@example.invalid',
    website: '',
    body,
    notifyReplies,
  };
}
function publicPost(db: ReturnType<typeof openDb>) {
  const post = saveContent(db, {
    title: '测试文章',
    path: '/test',
    body: '正文',
  });
  queueRelease(db, [{ id: post.id, revision: post.revision }], []);
  return post.id;
}
test('spam quarantine retains evidence, duplicate operations do not trip duplicate filter', () => {
  const db = openDb(':memory:');
  try {
    const id = publicPost(db),
      input = comment();
    const one = addComment(db, id, 'reader', input);
    assert.equal(
      addComment(db, id, 'reader', input).data.commentId,
      one.data.commentId,
    );
    const two = addComment(db, id, 'reader', comment());
    assert.equal(
      (
        db
          .prepare('SELECT status FROM comments WHERE id=?')
          .get(two.data.commentId) as any
      ).status,
      'hidden',
    );
    assert.match(
      (
        db
          .prepare('SELECT reason FROM comment_preferences WHERE comment_id=?')
          .get(two.data.commentId) as any
      ).reason,
      /重复/,
    );
    moderate(db, two.data.commentId, 'approved', []);
    assert.equal(
      (
        db
          .prepare('SELECT status FROM comments WHERE id=?')
          .get(two.data.commentId) as any
      ).status,
      'approved',
    );
  } finally {
    db.close();
  }
});
test('reply mail requires opt-in, deduplicates and never retries unknown deliveries or restored jobs', async () => {
  const db = openDb(':memory:'),
    old = process.env.SEDGE_SMTP_FROM;
  process.env.SEDGE_SMTP_FROM = 'blog@example.invalid';
  try {
    const id = publicPost(db);
    db.prepare('UPDATE moderation_settings SET value=? WHERE id=1').run(
      JSON.stringify({ ...moderationSettings(db), replyNotifications: true }),
    );
    const parent = addComment(db, id, 'r', comment('需要通知', true)).data
      .commentId;
    moderate(db, parent, 'approved', []);
    const input = { operationId: randomUUID(), body: '博主回复' };
    replyToComment(db, parent, 'owner', input);
    replyToComment(db, parent, 'owner', input);
    assert.equal(
      (db.prepare('SELECT count(*) n FROM reply_notifications').get() as any).n,
      1,
    );
    let sent = 0;
    await runReplyNotification(db, async (m) => {
      sent++;
      assert.equal(m.to, 'reader@example.invalid');
      throw new MailSendError(true);
    });
    await runReplyNotification(db, async () => {
      sent++;
    });
    assert.equal(sent, 1);
    assert.equal(
      (db.prepare('SELECT state FROM reply_notifications').get() as any).state,
      'unknown',
    );
    const no = addComment(db, id, 'other', comment('无需通知')).data.commentId;
    moderate(db, no, 'approved', []);
    replyToComment(db, no, 'owner', { body: '回复' });
    assert.equal(
      (db.prepare('SELECT count(*) n FROM reply_notifications').get() as any).n,
      1,
    );
    resetModerationAfterRestore(db);
    assert.equal(
      (db.prepare('SELECT state FROM reply_notifications').get() as any).state,
      'cancelled',
    );
  } finally {
    if (old === undefined) delete process.env.SEDGE_SMTP_FROM;
    else process.env.SEDGE_SMTP_FROM = old;
    db.close();
  }
});

test('reply notification sends once and cancels when moderation withdraws parent',async()=>{
 const db=openDb(':memory:'),old=process.env.SEDGE_SMTP_FROM;process.env.SEDGE_SMTP_FROM='blog@example.invalid';
 try{const id=publicPost(db);db.prepare('UPDATE moderation_settings SET value=? WHERE id=1').run(JSON.stringify({...moderationSettings(db),replyNotifications:true}));
 const parent=addComment(db,id,'r',comment('通知成功',true)).data.commentId;moderate(db,parent,'approved',[]);replyToComment(db,parent,'owner',{body:'答复'});
 let count=0;await runReplyNotification(db,async m=>{count++;assert.match(m.text,/答复/);assert.match(m.messageId,/reply-/);});await runReplyNotification(db,async()=>{count++;});assert.equal(count,1);
 replyToComment(db,parent,'owner',{body:'再次答复'});moderate(db,parent,'hidden',[]);await runReplyNotification(db,async()=>{count++;});assert.equal(count,1);assert.equal((db.prepare("SELECT count(*) n FROM reply_notifications WHERE state='cancelled'").get() as any).n,1);
 }finally{if(old===undefined)delete process.env.SEDGE_SMTP_FROM;else process.env.SEDGE_SMTP_FROM=old;db.close();}
});

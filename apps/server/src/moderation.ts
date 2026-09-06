import type { Hono } from 'hono';
import { ModerationSettingsSchema } from '@sedge/contracts';
import { type Db, now, audit } from './db.ts';
import { sendSmtp, MailSendError, type MailMessage } from './extension-jobs.ts';
import { publicSubject, settings } from './content.ts';
import { fail } from './errors.ts';
export function initModeration(db: Db) {
  db.exec(`
CREATE TABLE IF NOT EXISTS moderation_settings(id INTEGER PRIMARY KEY CHECK(id=1),value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS comment_preferences(comment_id TEXT PRIMARY KEY REFERENCES comments(id),notify INTEGER NOT NULL,reason TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS reply_notifications(reply_id TEXT PRIMARY KEY REFERENCES comments(id),state TEXT NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,error TEXT);
`);
  db.prepare('INSERT OR IGNORE INTO moderation_settings VALUES(1,?)').run(
    JSON.stringify(ModerationSettingsSchema.parse({})),
  );
}
export function moderationSettings(db: Db) {
  return ModerationSettingsSchema.parse(
    JSON.parse(
      (
        db
          .prepare('SELECT value FROM moderation_settings WHERE id=1')
          .get() as any
      ).value,
    ),
  );
}
export function spamReason(
  db: Db,
  input: { body: string; email: string; website: string },
  subjectId: string,
) {
  const config = moderationSettings(db);
  if (!config.enabled) return '';
  if (config.blockedEmails.includes(input.email.toLowerCase()))
    return '命中屏蔽邮箱';
  const text = (input.body + ' ' + input.website).toLowerCase();
  if (config.blockedTerms.some((t) => text.includes(t.toLowerCase())))
    return '命中屏蔽词';
  if ((text.match(/https?:\/\//g) || []).length > config.maxLinks)
    return '链接数量过多';
  if (
    config.duplicateWindowSeconds &&
    db
      .prepare(
        'SELECT id FROM comments WHERE subject_id=? AND lower(email)=? AND body=? AND created_at>?',
      )
      .get(
        subjectId,
        input.email.toLowerCase(),
        input.body,
        new Date(
          Date.now() - config.duplicateWindowSeconds * 1000,
        ).toISOString(),
      )
  )
    return '短时间重复留言';
  return '';
}
export function recordCommentPreferences(
  db: Db,
  id: string,
  notify: boolean,
  reason: string,
) {
  db.prepare('INSERT INTO comment_preferences VALUES(?,?,?)').run(
    id,
    +notify,
    reason,
  );
}
export function queueReplyNotification(
  db: Db,
  replyId: string,
  parentId: string,
) {
  if (!moderationSettings(db).replyNotifications) return;
  if (
    !(
      db
        .prepare('SELECT notify FROM comment_preferences WHERE comment_id=?')
        .get(parentId) as any
    )?.notify
  )
    return;
  db.prepare(
    "INSERT OR IGNORE INTO reply_notifications VALUES(?,'queued',?,?,NULL)",
  ).run(replyId, now(), now());
}
export function resetModerationAfterRestore(db: Db) {
  db.prepare(
    "UPDATE reply_notifications SET state='cancelled',error='备份恢复后已取消旧通知',updated_at=? WHERE state IN ('queued','sending','failed','unknown')",
  ).run(now());
}
export async function runReplyNotification(
  db: Db,
  send: (message: MailMessage) => Promise<void> = sendSmtp,
  owns: () => boolean = () => true,
) {
  if (!owns()) return false;
  db.prepare(
    "UPDATE reply_notifications SET state='unknown',error='发送中断，请核对收件结果',updated_at=? WHERE state='sending'",
  ).run(now());
  if (!moderationSettings(db).replyNotifications) return false;
  const job = db
    .prepare(
      "SELECT reply_id FROM reply_notifications WHERE state='queued' ORDER BY created_at LIMIT 1",
    )
    .get() as { reply_id: string } | undefined;
  if (!job) return false;
  const row = db
    .prepare(
      'SELECT c.body,c.subject_id,c.status,p.status parent_status,p.email,p.id parent_id FROM comments c JOIN comments p ON p.id=c.parent_id WHERE c.id=?',
    )
    .get(job.reply_id) as any;
  let content;
  try {
    content = publicSubject(db, row.subject_id);
  } catch {
    content = null;
  }
  if (
    !row ||
    row.status !== 'approved' ||
    row.parent_status !== 'approved' ||
    !content ||
    !(
      db
        .prepare('SELECT notify FROM comment_preferences WHERE comment_id=?')
        .get(row.parent_id) as any
    )?.notify
  ) {
    db.prepare(
      "UPDATE reply_notifications SET state='cancelled',updated_at=? WHERE reply_id=?",
    ).run(now(), job.reply_id);
    return true;
  }
  db.prepare(
    "UPDATE reply_notifications SET state='sending',updated_at=?,error=NULL WHERE reply_id=?",
  ).run(now(), job.reply_id);
  try {
    const from = process.env.SEDGE_SMTP_FROM;
    if (!from) throw new MailSendError(false);
    await send({
      from,
      to: row.email,
      subject: `${settings(db).title}：你的留言有新回复`,
      text: `${row.body}\n\n查看回复：${new URL(content.path, settings(db).siteUrl).href}#comments-${row.subject_id}\n\n你在留言时选择了回复通知。本邮件仅通知这条留言的博主回复。`,
      messageId: `<reply-${job.reply_id}@sedgeblog.local>`,
    });
    if (!owns()) return true;
    db.prepare(
      "UPDATE reply_notifications SET state='sent',updated_at=? WHERE reply_id=?",
    ).run(now(), job.reply_id);
  } catch (e) {
    if (!owns()) return true;
    db.prepare(
      'UPDATE reply_notifications SET state=?,updated_at=?,error=? WHERE reply_id=?',
    ).run(
      e instanceof MailSendError && !e.uncertain ? 'failed' : 'unknown',
      now(),
      e instanceof MailSendError ? e.message : '发送结果未知，请核对收件结果',
      job.reply_id,
    );
  }
  return true;
}
type AdminApp = Hono<{
  Variables: { session: { username: string; csrfToken: string } };
}>;
export function registerModerationRoutes(app: AdminApp, db: Db) {
  app.get('/api/admin/moderation', (c) =>
    c.json({
      data: {
        settings: moderationSettings(db),
        mailConfigured: !!(
          process.env.SEDGE_SMTP_HOST && process.env.SEDGE_SMTP_FROM
        ),
        notifications: db
          .prepare(
            'SELECT reply_id as replyId,state,created_at as createdAt,updated_at as updatedAt,error FROM reply_notifications ORDER BY created_at DESC LIMIT 100',
          )
          .all(),
      },
    }),
  );
  app.put('/api/admin/moderation', async (c) => {
    const value = ModerationSettingsSchema.parse(await c.req.json());
    db.prepare('UPDATE moderation_settings SET value=? WHERE id=1').run(
      JSON.stringify(value),
    );
    audit(db, 'moderation.settings');
    return c.json({ data: value });
  });
  app.post('/api/admin/moderation/notifications/:id/retry', (c) => {
    if (
      !db
        .prepare(
          "UPDATE reply_notifications SET state='queued',error=NULL,updated_at=? WHERE reply_id=? AND state='failed'",
        )
        .run(now(), c.req.param('id')).changes
    )
      fail(
        409,
        'NOT_RETRYABLE',
        '仅明确未发送的通知可以重试；结果未知时请先核对',
      );
    return c.json({ data: { queued: true } });
  });
  app.delete('/api/admin/moderation/notifications/:id', (c) => {
    db.prepare(
      "UPDATE reply_notifications SET state='cancelled',updated_at=? WHERE reply_id=? AND state IN ('failed','unknown','queued')",
    ).run(now(), c.req.param('id'));
    return c.json({ data: { cancelled: true } });
  });
}

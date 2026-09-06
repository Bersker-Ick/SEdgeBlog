import { type Db, now } from './db.ts';
import { sendSmtp, MailSendError, type MailMessage } from './extension-jobs.ts';
export async function runSecurityJobs(
  db: Db,
  send: (message: MailMessage) => Promise<void> = sendSmtp,
  owns: () => boolean = () => true,
) {
  if (!owns()) return false;
  db.prepare(
    "UPDATE security_mail_jobs SET state='cancelled',body='',updated_at=? WHERE state='queued' AND event_id IN (SELECT id FROM auth_challenges WHERE expires_at<=? OR consumed_at IS NOT NULL)",
  ).run(now(), now());
  db.prepare('DELETE FROM auth_challenges WHERE expires_at<?').run(
    new Date(Date.now() - 86400_000).toISOString(),
  );
  // A worker crash after SMTP submission is uncertain; never automatically resend.
  db.prepare(
    "UPDATE security_mail_jobs SET state='unknown',body='',updated_at=?,error='发送结果未知，请核对收件端' WHERE state='sending' AND updated_at<?",
  ).run(now(), new Date(Date.now() - 120_000).toISOString());
  const job = db.transaction(() => {
    const row = db
      .prepare(
        "SELECT * FROM security_mail_jobs WHERE state='queued' ORDER BY created_at LIMIT 1",
      )
      .get() as any;
    if (!row) return null;
    if (
      !db
        .prepare(
          "UPDATE security_mail_jobs SET state='sending',updated_at=? WHERE id=? AND state='queued'",
        )
        .run(now(), row.id).changes
    )
      return null;
    return row;
  })();
  if (!job) return false;
  try {
    await send({
      from: process.env.SEDGE_SMTP_FROM || '',
      to: job.recipient,
      subject: job.subject,
      text: job.body,
      messageId: `<security-${job.event_id}@sedgeblog.local>`,
    });
    if (!owns()) return true;
    db.prepare(
      "UPDATE security_mail_jobs SET state='sent',body='',updated_at=? WHERE id=? AND state='sending'",
    ).run(now(), job.id);
  } catch (error) {
    if (!owns()) return true;
    const uncertain = !(error instanceof MailSendError) || error.uncertain;
    db.prepare(
      "UPDATE security_mail_jobs SET state=?,body='',updated_at=?,error=? WHERE id=? AND state='sending'",
    ).run(
      uncertain ? 'unknown' : 'failed',
      now(),
      uncertain ? '发送结果未知，请核对收件端' : '邮件未发送，请检查邮件服务',
      job.id,
    );
  }
  return true;
}

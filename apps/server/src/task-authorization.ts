import type { Db } from './db.ts';
import {
  authorize,
  type AccountActor,
  type Capability,
} from './authorization.ts';
import { fail } from './errors.ts';
export type TaskIdentity =
  | AccountActor
  | {
      service:
        | 'feed-scheduler'
        | 'subscription-mail'
        | 'publication-mail'
        | 'backup-scheduler';
    };
export function backgroundTasksReady(db: Db) {
  return (
    !(
      db
        .prepare('SELECT restore_locked FROM security_state WHERE id=1')
        .get() as any
    )?.restore_locked &&
    !(
      db
        .prepare('SELECT maintenance FROM authorization_state WHERE id=1')
        .get() as any
    )?.maintenance
  );
}
export function initTaskAuthorization(db: Db) {
  db.exec(
    'CREATE TABLE IF NOT EXISTS task_authorizations(kind TEXT NOT NULL,task_id TEXT NOT NULL,identity TEXT NOT NULL,capability TEXT NOT NULL,content_id TEXT,PRIMARY KEY(kind,task_id))',
  );
}
export function bindTask(
  db: Db,
  kind: 'extension' | 'backup',
  id: string,
  identity: TaskIdentity,
  capability: Capability,
  contentId?: string,
) {
  initTaskAuthorization(db);
  if (!identity)
    fail(403, 'TASK_ACTOR_REQUIRED', '请重新创建任务并确认操作账号');
  if (!('service' in identity))
    authorize(db, identity, capability, contentId ? { contentId } : {});
  db.prepare(
    'INSERT OR REPLACE INTO task_authorizations VALUES(?,?,?,?,?)',
  ).run(kind, id, JSON.stringify(identity), capability, contentId || null);
}
export function validateTask(
  db: Db,
  kind: 'extension' | 'backup',
  id: string,
  service?: string,
) {
  if (!backgroundTasksReady(db))
    fail(409, 'TASK_RECONFIRM', '恢复后请先完成站点安全检查');
  initTaskAuthorization(db);
  const row = db
    .prepare('SELECT * FROM task_authorizations WHERE kind=? AND task_id=?')
    .get(kind, id) as any;
  if (!row)
    fail(409, 'TASK_RECONFIRM', '旧任务缺少操作账号，请重新创建或确认任务');
  const identity = JSON.parse(row.identity) as TaskIdentity;
  if ('service' in identity) {
    if (identity.service !== service)
      fail(409, 'TASK_RECONFIRM', '后台任务身份与操作不匹配');
  } else
    authorize(
      db,
      identity,
      row.capability,
      row.content_id ? { contentId: row.content_id } : {},
    );
  return identity;
}

import { templateSnapshot } from './templates.ts';
import { resolveActor, authorize, ownContent } from './authorization.ts';
import { queueAuthorizedRelease } from './reviews.ts';
import {
  WritingSaveSchema,
  WritingBatchSchema,
} from '../../../packages/contracts/src/writing.ts';
import { type Db, now } from './db.ts';
import { hash } from './auth.ts';
import { fail } from './errors.ts';
import { getContent, saveContent } from './content.ts';
import { deploymentTargets } from './config.ts';
export function initWriting(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS writing_operations (
 username TEXT NOT NULL, operation_id TEXT NOT NULL, request_hash TEXT NOT NULL, result TEXT NOT NULL, created_at TEXT NOT NULL,
 PRIMARY KEY(username,operation_id));`);
}
export function writingReceipt(db: Db, username: string, operationId: string) {
  const row = db
    .prepare(
      'SELECT result FROM writing_operations WHERE username=? AND operation_id=?',
    )
    .get(username, operationId) as { result: string } | undefined;
  // 账号必须先能解析成 actor 才返回回执；具体授权在 authorizeResult 里做。
  resolveActor(db, username);
  if (!row) return null;
  const result = JSON.parse(row.result);
  authorizeResult(db, username, result);
  return result;
}
function authorizeResult(db: Db, username: string, result: any) {
  const actor = resolveActor(db, username);
  if (result.id) authorize(db, actor, 'content.read', { contentId: result.id });
  for (const content of result.contents ?? [])
    authorize(db, actor, 'content.read', { contentId: content.id });
  if (result.release) authorize(db, actor, 'content.publish');
}
function operate<T>(
  db: Db,
  username: string,
  id: string,
  request: unknown,
  run: () => T,
): T {
  return db.transaction(() => {
    const digest = hash(JSON.stringify(request)),
      row = db
        .prepare(
          'SELECT request_hash,result FROM writing_operations WHERE username=? AND operation_id=?',
        )
        .get(username, id) as
        { request_hash: string; result: string } | undefined;
    if (row) {
      if (row.request_hash !== digest)
        fail(
          409,
          'OPERATION_CONFLICT',
          '此保存操作对应不同内容，请先核对之前的结果',
        );
      const result = JSON.parse(row.result);
      authorizeResult(db, username, result);
      return result;
    }
    const result = run();
    db.prepare('INSERT INTO writing_operations VALUES(?,?,?,?,?)').run(
      username,
      id,
      digest,
      JSON.stringify(result),
      now(),
    );
    return result;
  })();
}
export function saveWriting(db: Db, username: string, raw: unknown) {
  const input = WritingSaveSchema.parse(raw);
  const actor = resolveActor(db, username);
  authorize(db, actor, 'content.write', { contentId: input.contentId });
  if (!input.contentId && input.templateId)
    templateSnapshot(db, actor, input.templateId, input.templateRevision ?? 0);
  return operate(
    db,
    username,
    input.operationId,
    { kind: 'save', ...input },
    () => {
      authorize(db, actor, 'content.write', { contentId: input.contentId });
      const saved = saveContent(db, input.content, input.contentId);
      ownContent(db, saved.id, actor);
      return saved;
    },
  );
}
export function batchWriting(db: Db, username: string, raw: unknown) {
  const input = WritingBatchSchema.parse(raw);
  const actor = resolveActor(db, username);
  for (const selection of input.selections)
    authorize(
      db,
      actor,
      input.action === 'publish' ? 'content.publish' : 'content.write',
      { contentId: selection.id },
    );
  return operate(
    db,
    username,
    input.operationId,
    { kind: 'batch', ...input },
    () => {
      const contents = input.selections.map((selection) => {
        const item = getContent(db, selection.id);
        if (item.revision !== selection.revision)
          fail(
            409,
            'REVISION_CONFLICT',
            '所选内容已有更新，请刷新列表后重新选择；整批未修改',
          );
        if (item.withdrawn)
          fail(409, 'WITHDRAWN', '所选内容已撤回，整批未修改');
        return item;
      });
      if (input.action === 'publish') {
        const configured = deploymentTargets();
        if (input.targets?.some((t) => !configured.includes(t)))
          fail(400, 'TARGET_UNKNOWN', '发布目标未配置');
        return {
          release: queueAuthorizedRelease(
            db,
            actor,
            input.selections,
            input.targets || configured,
            input.reason,
          ),
        };
      }
      const { group, pinned, ...patch } = input.patch;
      const saved = contents.map((item) => {
        const features = { ...item.content.features };
        if (pinned !== undefined) features.pinned = pinned;
        if (group !== undefined) {
          if (item.content.kind !== 'link' || !features.link)
            fail(400, 'GROUP_LINK_ONLY', '分组仅适用于友链，整批未修改');
          features.link = { ...features.link, group };
        }
        const saved = saveContent(
          db,
          { ...item.content, ...patch, features, baseRevision: item.revision },
          item.id,
        );
        ownContent(db, saved.id, actor);
        return saved;
      });
      return { contents: saved };
    },
  );
}

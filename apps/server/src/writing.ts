import {
  WritingSaveSchema,
  WritingBatchSchema,
} from '../../../packages/contracts/src/writing.ts';
import { type Db, now } from './db.ts';
import { hash } from './auth.ts';
import { fail } from './errors.ts';
import { getContent, saveContent, queueRelease } from './content.ts';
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
  return row ? JSON.parse(row.result) : null;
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
      return JSON.parse(row.result);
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
  return operate(
    db,
    username,
    input.operationId,
    { kind: 'save', ...input },
    () => saveContent(db, input.content, input.contentId),
  );
}
export function batchWriting(db: Db, username: string, raw: unknown) {
  const input = WritingBatchSchema.parse(raw);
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
          release: queueRelease(
            db,
            input.selections,
            input.targets || configured,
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
        return saveContent(
          db,
          { ...item.content, ...patch, features, baseRevision: item.revision },
          item.id,
        );
      });
      return { contents: saved };
    },
  );
}

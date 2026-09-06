import type { Hono } from 'hono';
import { createHash } from 'node:crypto';
import { authorizeAsset } from './assets.ts';
import { z } from 'zod';
import { type Db, now, uid, audit } from './db.ts';
import { fail } from './errors.ts';
import { authorize, resolveActor, type AccountActor } from './authorization.ts';
import {
  WritingTemplateInputSchema,
  WritingTemplateCreateSchema,
  WritingTemplateUpdateSchema,
  WritingTemplateDeleteSchema,
  type WritingTemplate,
  type WritingTemplateInput,
  type WritingTemplateSnapshot,
} from '../../../packages/contracts/src/editor.ts';
export function initTemplates(db: Db) {
  db.exec(
    `CREATE TABLE IF NOT EXISTS writing_templates(id TEXT PRIMARY KEY,name TEXT NOT NULL,description TEXT NOT NULL,kind TEXT NOT NULL,format TEXT NOT NULL,body TEXT NOT NULL,default_metadata TEXT NOT NULL,revision INTEGER NOT NULL,owner_id TEXT NOT NULL,shared INTEGER NOT NULL DEFAULT 0,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS writing_template_operations(account_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,template_id TEXT NOT NULL,PRIMARY KEY(account_id,operation_id));`,
  );
}
const builtins: WritingTemplate[] = [
  {
    id: 'builtin-tutorial',
    name: '技术教程',
    description: '从准备工作到完成验证，逐步讲清操作。',
    body: '# 要解决的问题\n\n\n\n## 准备工作\n\n- \n\n## 操作步骤\n\n### 第一步\n\n\n\n```sh\n\n```\n\n## 检查结果\n\n\n\n## 相关资料\n\n',
    kind: 'post',
    format: 'markdown',
    defaultMetadata: {},
    shared: true,
    revision: 1,
    builtin: true,
    editable: false,
  },
  {
    id: 'builtin-troubleshooting',
    name: '问题排查',
    description: '记录症状、判断依据、解决办法和复查结果。',
    body: '# 问题现象\n\n\n\n## 环境与复现\n\n\n\n## 排查过程\n\n| 检查项 | 观察结果 | 下一步 |\n| --- | --- | --- |\n|  |  |  |\n\n## 解决办法\n\n\n\n## 复查结果\n\n',
    kind: 'post',
    format: 'markdown',
    defaultMetadata: {},
    shared: true,
    revision: 1,
    builtin: true,
    editable: false,
  },
  {
    id: 'builtin-project-log',
    name: '项目日志',
    description: '写下本次进展、决定和接下来的工作。',
    body: '# 本次进展\n\n\n\n## 做了什么\n\n- [ ] \n\n## 关键决定\n\n\n\n## 下一步\n\n- [ ] \n',
    kind: 'post',
    format: 'markdown',
    defaultMetadata: {},
    shared: true,
    revision: 1,
    builtin: true,
    editable: false,
  },
  {
    id: 'builtin-essay',
    name: '普通随笔',
    description: '从一个片段开始，留出自由写作的空间。',
    body: '',
    kind: 'post',
    format: 'markdown',
    defaultMetadata: {},
    shared: true,
    revision: 1,
    builtin: true,
    editable: false,
  },
];
type TemplateRow = {
  id: string;
  name: string;
  description: string;
  kind: WritingTemplate['kind'];
  format: 'markdown' | 'html';
  body: string;
  default_metadata: string;
  revision: number;
  owner_id: string;
  shared: number;
  created_at: string;
  updated_at: string;
};
function canEdit(actor: AccountActor, row: TemplateRow) {
  return (
    row.owner_id === actor.accountId || ['owner', 'admin'].includes(actor.role)
  );
}
function view(row: TemplateRow, actor: AccountActor): WritingTemplate {
  return {
    id: row.id,
    name: row.name,
    description: row.description,
    kind: row.kind,
    format: row.format,
    body: row.body,
    defaultMetadata: JSON.parse(row.default_metadata),
    revision: row.revision,
    shared: !!row.shared,
    builtin: false,
    editable: canEdit(actor, row),
    createdAt: row.created_at,
    updatedAt: row.updated_at,
  };
}
function rowFor(db: Db, actor: AccountActor, id: string) {
  const row = db
    .prepare('SELECT * FROM writing_templates WHERE id=?')
    .get(id) as TemplateRow | undefined;
  if (
    !row ||
    (!row.shared &&
      row.owner_id !== actor.accountId &&
      !['owner', 'admin'].includes(actor.role))
  )
    fail(404, 'TEMPLATE_NOT_FOUND', '模板不存在或无权查看');
  return row;
}
function verifyReferences(
  db: Db,
  actor: AccountActor,
  input: Pick<WritingTemplateInput, 'body' | 'defaultMetadata'>,
) {
  const source = JSON.stringify(input);
  const rows = db.prepare('SELECT id,url,original_url FROM media').all() as {
    id: string;
    url: string;
    original_url: string;
  }[];
  for (const item of rows) {
    if (source.includes(item.url) || source.includes(item.original_url))
      authorize(db, actor, 'media.read', { mediaId: item.id });
  }
  const assets = db
    .prepare(
      'SELECT DISTINCT v.source_id,f.url FROM asset_files f JOIN asset_versions v ON v.id=f.version_id WHERE f.url IS NOT NULL',
    )
    .all() as { source_id: string; url: string }[];
  for (const asset of assets)
    if (source.includes(asset.url)) authorizeAsset(db, actor, asset.source_id);
}
export function listTemplates(db: Db, actor: AccountActor) {
  authorize(db, actor, 'template.read');
  const rows = db
    .prepare('SELECT * FROM writing_templates ORDER BY updated_at DESC,id')
    .all() as TemplateRow[];
  return [
    ...builtins.map((item) => ({
      ...item,
      defaultMetadata: { ...item.defaultMetadata },
    })),
    ...rows
      .filter(
        (row) =>
          row.shared ||
          row.owner_id === actor.accountId ||
          ['owner', 'admin'].includes(actor.role),
      )
      .map((row) => view(row, actor)),
  ].filter((item) => {
    try {
      verifyReferences(db, actor, item);
      return true;
    } catch {
      return false;
    }
  });
}
export function templateSnapshot(
  db: Db,
  actor: AccountActor,
  id: string,
  revision: number,
): WritingTemplateSnapshot {
  authorize(db, actor, 'template.read');
  const builtin = builtins.find((item) => item.id === id),
    item = builtin || view(rowFor(db, actor, id), actor);
  if (item.revision !== revision)
    fail(409, 'TEMPLATE_CONFLICT', '模板已更新，请重新选择后创建');
  verifyReferences(db, actor, item);
  return {
    templateId: item.id,
    templateRevision: item.revision,
    kind: item.kind,
    format: item.format,
    body: item.body,
    defaultMetadata: structuredClone(item.defaultMetadata),
  };
}
export function createTemplate(db: Db, actor: AccountActor, raw: unknown) {
  authorize(db, actor, 'template.write');
  const parsed = WritingTemplateCreateSchema.parse(raw),
    { operationId, ...input } = parsed;
  if (input.shared && actor.role === 'author')
    fail(403, 'TEMPLATE_SHARING_DENIED', '当前账号可以保存个人模板');
  return db.transaction(() => {
    verifyReferences(db, actor, input);
    const digest = createHash('sha256')
      .update(JSON.stringify(input))
      .digest('hex');
    if (operationId) {
      const previous = db
        .prepare(
          'SELECT * FROM writing_template_operations WHERE account_id=? AND operation_id=?',
        )
        .get(actor.accountId, operationId) as
        { request_hash: string; template_id: string } | undefined;
      if (previous) {
        if (previous.request_hash !== digest)
          fail(
            409,
            'TEMPLATE_OPERATION_CONFLICT',
            '此操作对应另一份模板内容，请先刷新列表核对',
          );
        return view(rowFor(db, actor, previous.template_id), actor);
      }
    }
    const id = uid(),
      stamp = now();
    db.prepare(
      'INSERT INTO writing_templates VALUES(?,?,?,?,?,?,?,?,?,?,?,?)',
    ).run(
      id,
      input.name,
      input.description,
      input.kind,
      input.format,
      input.body,
      JSON.stringify(input.defaultMetadata),
      1,
      actor.accountId,
      Number(input.shared),
      stamp,
      stamp,
    );
    if (operationId)
      db.prepare('INSERT INTO writing_template_operations VALUES(?,?,?,?)').run(
        actor.accountId,
        operationId,
        digest,
        id,
      );
    audit(db, 'template.create', id);
    return view(rowFor(db, actor, id), actor);
  })();
}

export function updateTemplate(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  authorize(db, actor, 'template.write');
  const input = WritingTemplateUpdateSchema.parse(raw);
  return db.transaction(() => {
    const row = rowFor(db, actor, id);
    if (!canEdit(actor, row))
      fail(403, 'TEMPLATE_FORBIDDEN', '只能修改自己的模板');
    if (row.revision !== input.baseRevision)
      fail(409, 'TEMPLATE_CONFLICT', '模板已更新，请刷新后重新编辑');
    if (input.shared && actor.role === 'author')
      fail(403, 'TEMPLATE_SHARING_DENIED', '当前账号可以保存个人模板');
    verifyReferences(db, actor, input);
    db.prepare(
      'UPDATE writing_templates SET name=?,description=?,kind=?,format=?,body=?,default_metadata=?,shared=?,revision=revision+1,updated_at=? WHERE id=?',
    ).run(
      input.name,
      input.description,
      input.kind,
      input.format,
      input.body,
      JSON.stringify(input.defaultMetadata),
      Number(input.shared),
      now(),
      id,
    );
    audit(db, 'template.update', id);
    return view(rowFor(db, actor, id), actor);
  })();
}
export function deleteTemplate(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  authorize(db, actor, 'template.write');
  const input = WritingTemplateDeleteSchema.parse(raw);
  db.transaction(() => {
    const row = rowFor(db, actor, id);
    if (!canEdit(actor, row))
      fail(403, 'TEMPLATE_FORBIDDEN', '只能删除自己的模板');
    if (row.revision !== input.baseRevision)
      fail(409, 'TEMPLATE_CONFLICT', '模板已更新，请刷新后再删除');
    db.prepare('DELETE FROM writing_templates WHERE id=?').run(id);
    audit(db, 'template.delete', id);
  })();
  return { deleted: true };
}
export function registerTemplateRoutes(app: Hono<any>, db: Db) {
  const actor = (c: any) => resolveActor(db, c.get('session').username);
  app.get('/api/admin/writing/templates', (c) =>
    c.json({ data: listTemplates(db, actor(c)) }),
  );
  app.post('/api/admin/writing/templates', async (c) =>
    c.json({ data: createTemplate(db, actor(c), await c.req.json()) }, 201),
  );
  app.patch('/api/admin/writing/templates/:id', async (c) =>
    c.json({
      data: updateTemplate(
        db,
        actor(c),
        z.string().uuid().parse(c.req.param('id')),
        await c.req.json(),
      ),
    }),
  );
  app.delete('/api/admin/writing/templates/:id', async (c) =>
    c.json({
      data: deleteTemplate(
        db,
        actor(c),
        z.string().uuid().parse(c.req.param('id')),
        await c.req.json(),
      ),
    }),
  );
}

import { writeFile } from 'node:fs/promises';
// Import only source logic; all databases and identities below are synthetic.
for (const key of Object.keys(process.env))
  if (/^(SEDGE_|OSS_|COS_|AWS_)/.test(key)) delete process.env[key];
const { openDb } = await import('../../apps/server/src/db.ts');
const { initAuthorization, resolveActor } =
  await import('../../apps/server/src/authorization.ts');
const { createApp } = await import('../../apps/server/src/app.ts');
const { listTemplates, createTemplate } =
  await import('../../apps/server/src/templates.ts');
const { saveWriting, batchWriting } =
  await import('../../apps/server/src/writing.ts');
const { ContentInputSchema } =
  await import('../../packages/contracts/src/index.ts');
const db = openDb(':memory:');
try {
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'synthetic-owner',
    'disabled-synthetic-password',
  );
  initAuthorization(db);
  createApp(db);
  const actor = resolveActor(db, 'synthetic-owner');
  await writeFile(
    'apps/core-go/internal/writing/builtins.generated.json',
    JSON.stringify(listTemplates(db, actor), null, 2) + '\n',
  );
  const contentId = '10000000-0000-4000-8000-000000000001';
  const content = ContentInputSchema.parse({
    title: 'Initial',
    path: '/writing-golden',
    body: '正文',
  });
  db.prepare(
    'INSERT INTO contents(id,path,revision,updated_at) VALUES(?,?,1,?)',
  ).run(contentId, content.path, '2026-01-01T00:00:00.000Z');
  db.prepare('INSERT INTO revisions VALUES(?,1,?,?)').run(
    contentId,
    JSON.stringify(content),
    '2026-01-01T00:00:00.000Z',
  );
  db.prepare('INSERT INTO content_ownership VALUES(?,?)').run(
    contentId,
    actor.accountId,
  );
  const vectors: any[] = [];
  const saveInput = {
    operationId: '20000000-0000-4000-8000-000000000001',
    contentId,
    content: {
      title: ' 第二版 ',
      path: '/writing-golden/',
      body: '<b>保留 HTML</b>',
      baseRevision: 1,
    },
  };
  saveWriting(db, actor.username, saveInput);
  vectors.push({
    kind: 'save',
    input: saveInput,
    requestHash: (
      db
        .prepare(
          'SELECT request_hash FROM writing_operations WHERE operation_id=?',
        )
        .get(saveInput.operationId) as any
    ).request_hash,
  });
  const batchInput = {
    operationId: '20000000-0000-4000-8000-000000000002',
    action: 'update',
    selections: [{ id: contentId, revision: 2 }],
    patch: { tags: [' 标签 '], pinned: true },
  };
  batchWriting(db, actor.username, batchInput);
  vectors.push({
    kind: 'batch',
    input: batchInput,
    requestHash: (
      db
        .prepare(
          'SELECT request_hash FROM writing_operations WHERE operation_id=?',
        )
        .get(batchInput.operationId) as any
    ).request_hash,
  });
  const templateInput = {
    operationId: '30000000-0000-4000-8000-000000000001',
    name: ' 模板 ',
    body: '<p>正文</p>',
    defaultMetadata: { title: '模板标题', tags: [' 技术 '] },
  };
  createTemplate(db, actor, templateInput);
  vectors.push({
    kind: 'template',
    input: templateInput,
    requestHash: (
      db
        .prepare(
          'SELECT request_hash FROM writing_template_operations WHERE operation_id=?',
        )
        .get(templateInput.operationId) as any
    ).request_hash,
  });
  await writeFile(
    'tests/fixtures/migration/writing-vectors.json',
    JSON.stringify(
      {
        syntheticOnly: true,
        initialContent: { id: contentId, content },
        vectors,
      },
      null,
      2,
    ) + '\n',
  );
  console.log(
    JSON.stringify({
      builtins: listTemplates(db, actor).filter((t) => t.builtin).length,
      vectors: vectors.length,
    }),
  );
} finally {
  db.close();
}

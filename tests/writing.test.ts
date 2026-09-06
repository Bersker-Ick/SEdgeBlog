import { newSession } from '../apps/server/src/auth.ts';
import { initAuthorization } from '../apps/server/src/authorization.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm, readFile, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { randomUUID } from 'node:crypto';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { Hono } from 'hono';
import { openDb } from '../apps/server/src/db.ts';
import {
  initWriting,
  saveWriting,
  writingReceipt,
  batchWriting,
} from '../apps/server/src/writing.ts';
import { registerWritingRoutes } from '../apps/server/src/writing-routes.ts';
import {
  saveContent,
  getContent,
  queueRelease,
} from '../apps/server/src/content.ts';
import {
  ContentInputSchema,
  ContentFeaturesSchema,
} from '../packages/contracts/src/index.ts';
const post = (path = '/draft') =>
  ContentInputSchema.parse({
    kind: 'post',
    format: 'markdown',
    path,
    title: '合成草稿',
    body: '第一行\n第二行',
  });
async function fixture() {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-writing-'));
  const db = openDb(join(dir, 'test.sqlite'));
  initWriting(db);
  db.prepare('INSERT INTO admins VALUES(?,?)').run('alice','not-a-login-fixture');
  initAuthorization(db);
  db.prepare('INSERT INTO admins VALUES(?,?)').run('bob','not-a-login-fixture');
  initAuthorization(db);
  return {
    db,
    dir,
    close: async () => {
      db.close();
      await rm(dir, { recursive: true, force: true });
    },
  };
}
test('保存操作与修订同事务，重复新建与重复更新仅生成一次，账号回执隔离', async () => {
  const f = await fixture();
  try {
    const operationId = randomUUID(),
      request = { operationId, content: post() };
    const created = saveWriting(f.db, 'alice', request);
    assert.deepEqual(saveWriting(f.db, 'alice', request), created);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM contents').get() as any).n,
      1,
    );
    assert.equal(writingReceipt(f.db, 'bob', operationId), null);
    assert.equal(writingReceipt(f.db, 'alice', operationId).id, created.id);
    assert.throws(
      () => saveWriting(f.db, 'alice', { ...request, content: post('/other') }),
      (e: any) => e.code === 'OPERATION_CONFLICT',
    );
    const update = {
      operationId: randomUUID(),
      contentId: created.id,
      content: { ...created.content, body: '新正文', baseRevision: 1 },
    };
    assert.equal(saveWriting(f.db, 'alice', update).revision, 2);
    assert.equal(saveWriting(f.db, 'alice', update).revision, 2);
    assert.equal(getContent(f.db, created.id).revision, 2);
  } finally {
    await f.close();
  }
});
test('保存回执写入失败回滚正文；数据库重开可核对未知的新建结果', async () => {
  const f = await fixture();
  try {
    f.db.exec(
      "CREATE TRIGGER reject_writing BEFORE INSERT ON writing_operations BEGIN SELECT RAISE(ABORT,'synthetic interruption'); END",
    );
    const req = { operationId: randomUUID(), content: post() };
    assert.throws(() => saveWriting(f.db, 'alice', req));
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM contents').get() as any).n,
      0,
    );
    f.db.exec('DROP TRIGGER reject_writing');
    const created = saveWriting(f.db, 'alice', req);
    const reopened = openDb(join(f.dir, 'test.sqlite'));
    try {
      initWriting(reopened);
      assert.equal(saveWriting(reopened, 'alice', req).id, created.id);
    } finally {
      reopened.close();
    }
  } finally {
    await f.close();
  }
});
test('旧标签页保存冲突不覆盖新修订且不留下成功回执', async () => {
  const f = await fixture();
  try {
    const c = saveContent(f.db, post());
    saveContent(
      f.db,
      { ...c.content, body: '另一个标签页', baseRevision: 1 },
      c.id,
    );
    const req = {
      operationId: randomUUID(),
      contentId: c.id,
      content: { ...c.content, body: '旧标签页编辑', baseRevision: 1 },
    };
    assert.throws(
      () => saveWriting(f.db, 'alice', req),
      (e: any) => e.code === 'REVISION_CONFLICT',
    );
    assert.equal(getContent(f.db, c.id).content.body, '另一个标签页');
    assert.equal(writingReceipt(f.db, 'alice', req.operationId), null);
  } finally {
    await f.close();
  }
});
test('批量先校验所有修订，后续保存失败整批回滚，成功操作重试不重复修订', async () => {
  const f = await fixture();
  try {
    const a = saveContent(f.db, post('/a')),
      b = saveContent(f.db, post('/b'));
    const request = {
      operationId: randomUUID(),
      action: 'update',
      selections: [
        { id: a.id, revision: 1 },
        { id: b.id, revision: 1 },
      ],
      patch: { tags: ['整理'], commentEnabled: false },
    };
    f.db
      .prepare(
        "CREATE TRIGGER reject_second BEFORE INSERT ON revisions WHEN NEW.content_id='" +
          b.id +
          "' AND NEW.revision=2 BEGIN SELECT RAISE(ABORT,'synthetic second failure'); END",
      )
      .run();
    assert.throws(() => batchWriting(f.db, 'alice', request));
    assert.equal(getContent(f.db, a.id).revision, 1);
    assert.equal(getContent(f.db, b.id).revision, 1);
    assert.equal(writingReceipt(f.db, 'alice', request.operationId), null);
    f.db.exec('DROP TRIGGER reject_second');
    batchWriting(f.db, 'alice', request);
    batchWriting(f.db, 'alice', request);
    assert.equal(getContent(f.db, a.id).revision, 2);
    assert.deepEqual(getContent(f.db, b.id).content.tags, ['整理']);
    assert.throws(
      () =>
        batchWriting(f.db, 'alice', {
          ...request,
          operationId: randomUUID(),
          selections: [
            { id: a.id, revision: 2 },
            { id: b.id, revision: 1 },
          ],
        }),
      (e: any) => e.code === 'REVISION_CONFLICT',
    );
    assert.equal(getContent(f.db, a.id).revision, 2);
  } finally {
    await f.close();
  }
});
test('批量发布冻结所选修订且同操作只排一次；SEO沿修订冻结，旧包不补字段', async () => {
  const f = await fixture();
  try {
    const old = saveContent(f.db, post());
    assert.equal(old.content.features?.seo, undefined);
    const updated = saveContent(
      f.db,
      {
        ...old.content,
        baseRevision: 1,
        features: {
          ...old.content.features,
          seo: {
            title: '搜索标题',
            description: '搜索描述',
            canonical: 'https://example.com/canonical',
            noindex: true,
          },
        },
      },
      old.id,
    );
    const req = {
      operationId: randomUUID(),
      action: 'publish',
      selections: [{ id: old.id, revision: updated.revision }],
      targets: [],
    };
    const released = batchWriting(f.db, 'alice', req);
    assert.deepEqual(batchWriting(f.db, 'alice', req), released);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM releases').get() as any).n,
      1,
    );
    saveContent(
      f.db,
      {
        ...updated.content,
        baseRevision: 2,
        features: { ...updated.content.features, seo: { title: '新私有标题' } },
      },
      old.id,
    );
    const frozen = JSON.parse(
      (f.db.prepare('SELECT bundle FROM releases').get() as any).bundle,
    );
    assert.equal(frozen.contents[0].features.seo.title, '搜索标题');
    assert.equal(frozen.contents[0].features.seo.noindex, true);
    assert.throws(() =>
      ContentFeaturesSchema.parse({
        seo: { canonical: 'javascript:alert(1)' },
      }),
    );
    assert.throws(() =>
      ContentFeaturesSchema.parse({
        seo: { canonical: 'https://user:pass@example.org' },
      }),
    );
  } finally {
    await f.close();
  }
});
test('写作路由按当前会话账号读取操作回执', async () => {
  const f = await fixture();
  try {
    const app = new Hono<any>();
    app.use('*', async (c, next) => {
      c.set('session', newSession(f.db,c.req.header('x-test-account') || 'alice'));
      await next();
    });
    registerWritingRoutes(app, f.db);
    const req = { operationId: randomUUID(), content: post() };
    const saved = await app.request('/api/admin/writing/save', {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify(req),
    });
    assert.equal(saved.status, 200);
    const own = await (
      await app.request('/api/admin/writing/operations/' + req.operationId)
    ).json();
    const other = await (
      await app.request('/api/admin/writing/operations/' + req.operationId, {
        headers: { 'x-test-account': 'bob' },
      })
    ).json();
    assert(own.data.id);
    assert.equal(other.data, null);
  } finally {
    await f.close();
  }
});
test('SEO字段在静态head输出，未配置内容保持既有标题和规范网址', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-writing-seo-'));
  try {
    const bundle = JSON.parse(
      await readFile('tests/fixtures/content/bundle.json', 'utf8'),
    );
    bundle.settings.apiUrl = '';
    bundle.preview = false;
    const first = bundle.contents[0];
    first.features = ContentFeaturesSchema.parse({
      seo: {
        title: '自定义搜索标题',
        description: '自定义搜索描述',
        canonical: 'https://example.com/preferred',
        noindex: true,
      },
    });
    const legacy = {
      ...structuredClone(first),
      id: randomUUID(),
      path: '/legacy-writing-seo',
      title: '旧文章标题',
      features: undefined,
    };
    bundle.contents.push(legacy);
    const input = join(dir, 'bundle.json'),
      output = join(dir, 'site');
    await writeFile(input, JSON.stringify(bundle));
    await promisify(execFile)(
      process.execPath,
      ['apps/site/scripts/build.mjs'],
      {
        cwd: resolve('.'),
        env: {
          ...process.env,
          SEDGE_BUNDLE_PATH: input,
          SEDGE_OUTPUT_DIR: output,
        },
        maxBuffer: 4 * 1024 * 1024,
      },
    );
    const html = await readFile(
      join(output, first.path.slice(1), 'index.html'),
      'utf8',
    );
    assert.match(html, /<title>自定义搜索标题<\/title>/);
    assert.match(html, /name="description" content="自定义搜索描述"/);
    assert.match(
      html,
      /rel="canonical" href="https:\/\/example.com\/preferred"/,
    );
    assert.match(html, /name="robots" content="noindex,follow"/);
    const sitemap = await readFile(join(output, 'sitemap.xml'), 'utf8');
    assert(
      !sitemap.includes(new URL(first.path, bundle.settings.siteUrl).href),
    );
    assert(sitemap.includes('/legacy-writing-seo'));
    assert.match(html, /property="og:title" content="自定义搜索标题"/);
    assert.match(
      html,
      /property="og:url" content="https:\/\/example.com\/preferred"/,
    );
    assert(html.includes('"mainEntityOfPage":"https://example.com/preferred"'));
    const old = await readFile(
      join(output, 'legacy-writing-seo/index.html'),
      'utf8',
    );
    assert(old.includes('旧文章标题 · ' + bundle.settings.title));
    assert(!old.includes('noindex,follow'));
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

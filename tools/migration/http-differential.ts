/** Real socket reference tests. Candidate must point at a disposable synthetic database. */
import assert from 'node:assert/strict';
import { mkdtemp, rm, access, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { spawn } from 'node:child_process';
import { scryptSync } from 'node:crypto';

const user = 'synthetic-owner';
const password = 'Synthetic-Only-Migration-123!';
async function prepare(path: string) {
  await access(path).then(
    () => {
      throw new Error('Refusing to overwrite existing database');
    },
    () => undefined,
  );
  for (const key of Object.keys(process.env))
    if (
      /^(SEDGE_|OSS_|COS_|AWS_|CF_|CLOUDFLARE_|EDGEONE_|TENCENT_|TRUST_PROXY|ALLOWED_ORIGINS)/.test(
        key,
      )
    )
      delete process.env[key];
  process.env.SEDGE_DATA_DIR = dirname(path);
  process.env.SEDGE_THEMES_ROOT = join(dirname(path), 'themes');
  const { openDb } = await import('../../apps/server/src/db.ts');
  const { createApp } = await import('../../apps/server/src/app.ts');
  const { initAuthorization } =
    await import('../../apps/server/src/authorization.ts');
  const db = openDb(path);
  const salt = '00000000000000000000000000000001';
  const encoded = `scrypt:${salt}:${scryptSync(password, salt, 64).toString('hex')}`;
  db.prepare('INSERT INTO admins VALUES(?,?)').run(user, encoded);
  db.prepare('INSERT INTO account_ids VALUES(?,?)').run(
    user,
    '10000000-0000-4000-8000-000000000001',
  );
  initAuthorization(db);
  const { maintainAnalytics } = await import('../../apps/server/src/analytics.ts');
  maintainAnalytics(db);
  const app = createApp(db);
  return { db, app };
}
if (process.argv[2] === '--prepare') {
  assert(process.argv[3], 'Specify a nonexistent database path');
  const { db } = await prepare(resolve(process.argv[3]));
  db.close();
  console.log(
    JSON.stringify({
      syntheticOnly: true,
      db: resolve(process.argv[3]),
      username: user,
      password,
    }),
  );
} else if (process.argv[2] === '--reference-server') {
  const { db, app } = await prepare(process.argv[3]);
  const { serve } = await import('@hono/node-server');
  const server = serve(
    { fetch: app.fetch, hostname: '127.0.0.1', port: 0 },
    (info) =>
      console.log(JSON.stringify({ url: `http://127.0.0.1:${info.port}` })),
  );
  process.on('SIGTERM', () =>
    server.close(() => {
      db.close();
      process.exit(0);
    }),
  );
} else {
  const candidate = process.env.SEDGE_TEST_BASE_URL;
  const output = process.env.SEDGE_TEST_REPORT;
  const scratch = await mkdtemp(join(tmpdir(), 'sedge-http-migration-'));
  const child = spawn(
    process.execPath,
    [
      '--import',
      'tsx',
      'tools/migration/http-differential.ts',
      '--reference-server',
      join(scratch, 'reference.sqlite'),
    ],
    { stdio: ['ignore', 'pipe', 'inherit'] },
  );
  try {
    const url = await new Promise<string>((resolveURL, reject) => {
      let buffer = '';
      child.stdout.on('data', (chunk) => {
        buffer += String(chunk);
        const line = buffer.split('\n')[0];
        try {
          const parsed = JSON.parse(line);
          if (parsed.url) resolveURL(parsed.url);
        } catch {
          /* wait for complete line */
        }
      });
      child.once('error', reject);
      child.once('exit', (code) =>
        reject(new Error(`Reference exited before listening (${code})`)),
      );
    });
    const run = async (base: string) => {
      let cookie = '',
        csrf = '';
      const transcript: unknown[] = [];
      const aliases = new Map<string, string>();
      const normalize = (value: unknown): unknown => {
        if (typeof value === 'string') {
          if (/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(value))
            return '<timestamp>';
          if (
            /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(
              value,
            )
          ) {
            if (!aliases.has(value))
              aliases.set(value, `<id-${aliases.size + 1}>`);
            return aliases.get(value);
          }
          return value;
        }
        if (Array.isArray(value)) return value.map(normalize);
        if (value && typeof value === 'object')
          return Object.fromEntries(
            Object.entries(value).map(([key, item]) => [
              key,
              key === 'csrfToken' ? '<csrf>' : normalize(item),
            ]),
          );
        return value;
      };
      const request = async (
        id: string,
        method: string,
        path: string,
        body?: unknown,
        expected = 200,
      ) => {
        const response = await fetch(new URL(path, base), {
          method,
          headers: {
            Origin: 'http://localhost:3000',
            'Content-Type': 'application/json',
            ...(cookie ? { Cookie: cookie } : {}),
            ...(csrf ? { 'X-CSRF-Token': csrf } : {}),
          },
          ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
          signal: AbortSignal.timeout(15000),
        });
        const rawResponse=await response.text();
        let data:any;
        try { data=JSON.parse(rawResponse); } catch { throw new Error(`${id} ${base} ${response.status}: ${rawResponse.slice(0,200)}`); }
        assert.equal(
          response.status,
          expected,
          `${id}: ${JSON.stringify(data)}`,
        );
        const setCookie = response.headers.get('set-cookie');
        if (setCookie) cookie = setCookie.split(';')[0];
        if (data.data?.csrfToken) csrf = data.data.csrfToken;
        transcript.push({
          id,
          status: response.status,
          headers: Object.fromEntries(
            ['content-type', 'cache-control', 'x-content-type-options'].map(
              (key) => [key, response.headers.get(key)],
            ),
          ),
          body: normalize(data),
        });
        return data.data;
      };
      await request('health', 'GET', '/health');
      await request(
        'unauthenticated',
        'GET',
        '/api/admin/session',
        undefined,
        401,
      );
      await request('login', 'POST', '/api/auth/login', {
        username: user,
        password,
      });
      await request('session', 'GET', '/api/admin/session');
      const content = {
        title: ' 合成文章 ',
        path: '/migration-http',
        body: '# 合成正文',
        tags: [' 标签 '],
      };
      const saved = await request(
        'create',
        'POST',
        '/api/admin/contents',
        content,
        201,
      );
      assert.equal(saved.revision, 1);
      await request('read', 'GET', `/api/admin/contents/${saved.id}`);
      const updated = await request(
        'update',
        'PUT',
        `/api/admin/contents/${saved.id}`,
        { ...content, title: '第二版', baseRevision: 1 },
      );
      assert.equal(updated.id, saved.id);
      assert.equal(updated.revision, 2);
      await request(
        'revision-conflict',
        'PUT',
        `/api/admin/contents/${saved.id}`,
        { ...content, baseRevision: 1 },
        409,
      );
      const writing = {
        operationId: '20000000-0000-4000-8000-000000000001',
        contentId: saved.id,
        content: { ...content, title: '第三版', baseRevision: 2 },
      };
      const receipt = await request(
        'writing-save',
        'POST',
        '/api/admin/writing/save',
        writing,
      );
      const repeated = await request(
        'writing-idempotent',
        'POST',
        '/api/admin/writing/save',
        writing,
      );
      assert.deepEqual(
        repeated,
        receipt,
        'Idempotent replay must preserve exact receipt',
      );
      await request(
        'writing-conflict',
        'POST',
        '/api/admin/writing/save',
        { ...writing, content: { ...writing.content, title: '不同请求' } },
        409,
      );
      await request(
        'writing-receipt',
        'GET',
        `/api/admin/writing/operations/${writing.operationId}`,
      );
      await request(
        'revisions',
        'GET',
        `/api/admin/contents/${saved.id}/revisions`,
      );
      const batch = {
        operationId: '20000000-0000-4000-8000-000000000002',
        action: 'update',
        selections: [{ id: saved.id, revision: 3 }],
        patch: { pinned: true, tags: ['migration'] },
      };
      const batchReceipt = await request(
        'writing-batch',
        'POST',
        '/api/admin/writing/batch',
        batch,
      );
      const batchRepeated = await request(
        'writing-batch-idempotent',
        'POST',
        '/api/admin/writing/batch',
        batch,
      );
      assert.deepEqual(batchRepeated, batchReceipt);
      await request(
        'writing-batch-stale',
        'POST',
        '/api/admin/writing/batch',
        { ...batch, operationId: '20000000-0000-4000-8000-000000000003' },
        409,
      );
      await request(
        'templates-builtins',
        'GET',
        '/api/admin/writing/templates',
      );
      const templateInput = {
        operationId: '30000000-0000-4000-8000-000000000001',
        name: ' 合成模板 ',
        body: '<p>模板正文</p>',
        shared: true,
        defaultMetadata: { tags: [' 技术 '] },
      };
      const template = await request(
        'template-create',
        'POST',
        '/api/admin/writing/templates',
        templateInput,
        201,
      );
      const templateReplay = await request(
        'template-idempotent',
        'POST',
        '/api/admin/writing/templates',
        templateInput,
        201,
      );
      assert.equal(templateReplay.id, template.id);
      await request(
        'template-conflicting-operation',
        'POST',
        '/api/admin/writing/templates',
        { ...templateInput, name: '不同模板' },
        409,
      );
      const templateUpdate = {
        name: '新版模板',
        body: '# 新正文',
        baseRevision: 1,
      };
      const templateUpdated = await request(
        'template-update',
        'PATCH',
        `/api/admin/writing/templates/${template.id}`,
        templateUpdate,
      );
      assert.equal(templateUpdated.revision, 2);
      await request(
        'template-stale-update',
        'PATCH',
        `/api/admin/writing/templates/${template.id}`,
        templateUpdate,
        409,
      );
      await request(
        'template-stale-delete',
        'DELETE',
        `/api/admin/writing/templates/${template.id}`,
        { baseRevision: 1 },
        409,
      );
      await request(
        'template-delete',
        'DELETE',
        `/api/admin/writing/templates/${template.id}`,
        { baseRevision: 2 },
      );
      for (const [id,path] of [
        ['preview-context','/api/admin/preview-context'],
        ['writing-plugins','/api/admin/writing/plugins'],
        ['settings','/api/admin/settings'],
        ['reviews','/api/admin/reviews'],
        ['releases','/api/admin/releases'],
        ['comments','/api/admin/comments'],
        ['plugins','/api/admin/plugins'],
        ['feeds','/api/admin/feeds'],
        ['extension-jobs','/api/admin/extension-jobs'],
        ['subscribers','/api/admin/subscribers'],
        ['analytics-settings','/api/admin/analytics/settings'],
        ['storage-policies','/api/admin/storage-policies'],
      ]) await request(id,'GET',path);
      return transcript;
    };
    const reference = await run(url);
    const actual = candidate ? await run(candidate) : undefined;

    const report = {
      referenceTransport: 'real loopback HTTP socket',
      candidateCompared: !!candidate,
      cases: reference.length,
      reference,
      ...(actual ? { candidate: actual } : {}),
    };
    if (output) await writeFile(output, JSON.stringify(report, null, 2) + '\n');
    if (actual) assert.deepEqual(actual,reference,'Candidate HTTP behavior differs from Node reference');
    console.log(
      JSON.stringify({
        cases: reference.length,
        candidateCompared: !!candidate,
        passed: true,
      }),
    );
  } finally {
    child.kill('SIGTERM');
    if (child.exitCode === null)
      await new Promise<void>((done) => child.once('exit', () => done()));
    await rm(scratch, { recursive: true, force: true });
  }
}

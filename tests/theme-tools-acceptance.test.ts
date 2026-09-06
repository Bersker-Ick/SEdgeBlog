import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createServer } from 'node:http';
import { spawnSync } from 'node:child_process';
import { openDb } from '../apps/server/src/db.ts';
import { installTheme, themeScreenshot } from '../apps/server/src/themes.ts';
import {
  packTheme,
  inspectThemeDirectory,
} from '../packages/theme-tools/src/index.ts';
import { validateArtifactFiles } from '../packages/theme-tools/src/build.ts';
import { runnerRequest } from '../packages/theme-tools/src/runner-client.ts';
import { readZip } from '../packages/theme-tools/src/zip.ts';
import { createThemeProject } from '../tools/create-theme.ts';

test('配置 schema 在有超时保护的子进程内拒绝组合回溯表达式', () => {
  const settingsUrl = new URL(
    '../packages/theme-tools/src/settings.ts',
    import.meta.url,
  ).href;
  const script = `import assert from 'node:assert/strict';
    import { inspectSettingsSchema } from ${JSON.stringify(settingsUrl)};
    for (const pattern of ['^a?a?a?a?a?a?a?a?a?a?a?a?a?a?a?a?a?a?a?a?b$', '^a{0,2000}a{0,2000}a{0,2000}b$', '^(a+)+b$', '^.*.*.*b$']) {
      assert.throws(() => inspectSettingsSchema({type:'object',additionalProperties:false,properties:{value:{type:'string',title:'值',default:'a'.repeat(80),pattern}}}), error => error.code === 'THEME_SCHEMA_INVALID');
    }`;
  const result = spawnSync(
    process.execPath,
    ['--import', 'tsx', '--input-type=module', '-e', script],
    { timeout: 4000, maxBuffer: 2048, encoding: 'utf8' },
  );
  assert.equal(result.error, undefined);
  assert.equal(result.status, 0, result.stderr);
});

test('合法 WebP 截图安装后按原字节与 image/webp 读取', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-webp-acceptance-'));
  const previous = process.env.SEDGE_DATA_DIR;
  process.env.SEDGE_DATA_DIR = root;
  const db = openDb(join(root, 'blog.sqlite'));
  try {
    const source = join(root, 'source');
    await mkdir(join(source, 'src'), { recursive: true });
    await writeFile(
      join(source, 'theme.json'),
      JSON.stringify({
        schemaVersion: 1,
        id: 'example.webp-acceptance',
        name: 'WebP 验收',
        version: '1.0.0',
        themeApi: '^1.0.0',
        runtimeProfile: 'astro-static-v1',
        entry: './src/theme.ts',
        settings: './settings.schema.json',
        settingsSchemaVersion: 1,
        license: 'MIT',
        screenshot: './screenshot.webp',
      }),
    );
    await writeFile(
      join(source, 'settings.schema.json'),
      JSON.stringify({
        type: 'object',
        additionalProperties: false,
        properties: {},
      }),
    );
    await writeFile(join(source, 'LICENSE'), 'MIT License');
    await writeFile(
      join(source, 'src/theme.ts'),
      "export { default as Layout, default as Home, default as Article, default as Page, default as Listing, default as Archive, default as Taxonomy, default as Search, default as Guestbook, default as NotFound } from './Template.astro';",
    );
    await writeFile(join(source, 'src/Template.astro'), '<slot />');
    const screenshot = Buffer.from(
      'UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA',
      'base64',
    );
    await writeFile(join(source, 'screenshot.webp'), screenshot);
    const installed = await installTheme(
      db,
      await packTheme(source),
      'acceptance-test',
    );
    assert.deepEqual(themeScreenshot(db, installed.packageDigest), {
      bytes: screenshot,
      type: 'image/webp',
    });
  } finally {
    db.close();
    if (previous === undefined) delete process.env.SEDGE_DATA_DIR;
    else process.env.SEDGE_DATA_DIR = previous;
    await rm(root, { recursive: true, force: true });
  }
});

test('独立起步项目可直接检查打包，开发工具与配置样例不进入 ZIP', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-starter-acceptance-'));
  try {
    const source = await createThemeProject(join(root, 'standalone'));
    await writeFile(
      join(source, 'theme-options.json'),
      '{"private":"local-only"}',
    );
    assert.equal(inspectThemeDirectory(source).manifest.id, 'example.my-theme');
    const files = readZip(await packTheme(source));
    assert.ok(files.has('src/theme.ts'));
    assert.equal(
      [...files.keys()].some((name) =>
        /(^|\/)(\.gitignore|\.sedge-toolchain|theme-options\.json|package\.json)(\/|$)/.test(
          name,
        ),
      ),
      false,
    );
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('页面注释与脚本文本中的标签样例不会被误判为重复 head', async () => {
  const bundle = JSON.parse(
    await readFile(
      new URL('./fixtures/content/bundle.json', import.meta.url),
      'utf8',
    ),
  );
  bundle.contents = [];
  bundle.redirects = [];
  const html =
    '<!doctype html><html><head><title>有效页面</title><script>const example = "<html><head><title>";</script></head><body><!-- <html><head><title> --><main>正文</main></body></html>';
  const files = new Map(
    [
      'index.html',
      'index/page/1/index.html',
      'archives/index.html',
      'tags/index.html',
      'categories/index.html',
      'search/index.html',
      'ly/index.html',
      '404.html',
    ].map((name) => [name, Buffer.from(html)]),
  );
  for (const name of [
    'rss.xml',
    'sitemap.xml',
    'robots.txt',
    'pagefind/pagefind.js',
  ])
    files.set(name, Buffer.from('test'));
  assert.doesNotThrow(() => validateArtifactFiles(files, bundle));
  files.delete('index/page/1/index.html');
  assert.throws(
    () => validateArtifactFiles(files, bundle),
    (error: any) => error.code === 'THEME_OUTPUT_ROUTES',
  );
  files.set('index/page/1/index.html', Buffer.from(html));
  for (const duplicate of [
    '<head></head>',
    '<html></html>',
    '<title>重复标题</title>',
  ]) {
    files.set(
      'index.html',
      Buffer.from(
        `<!doctype html><html><head><title>页面</title></head><body>${duplicate}</body></html>`,
      ),
    );
    assert.throws(
      () => validateArtifactFiles(files, bundle),
      (error: any) => error.code === 'THEME_OUTPUT_HEAD',
    );
  }
});

test('文章只在注释中声明正文与 canonical 时不能通过产物检查', async () => {
  const bundle = JSON.parse(
    await readFile(
      new URL('./fixtures/content/bundle.json', import.meta.url),
      'utf8',
    ),
  );
  bundle.contents[0].tags = [];
  bundle.contents[0].categories = [];
  const html =
    '<!doctype html><html><head><title>页面</title></head><body><!-- <main data-pagefind-body></main><link rel="canonical" href="/archives/250"> --><main>正文没有搜索标记</main></body></html>';
  const files = new Map(
    [
      'index.html',
      'index/page/1/index.html',
      'archives/index.html',
      'tags/index.html',
      'categories/index.html',
      'search/index.html',
      'ly/index.html',
      '404.html',
      'archives/250/index.html',
    ].map((name) => [name, Buffer.from(html)]),
  );
  for (const name of [
    'rss.xml',
    'sitemap.xml',
    'robots.txt',
    'pagefind/pagefind.js',
  ])
    files.set(name, Buffer.from('test'));
  assert.throws(
    () => validateArtifactFiles(files, bundle),
    (error: any) =>
      ['THEME_OUTPUT_BODY', 'THEME_OUTPUT_HEAD'].includes(error.code),
  );
});

test('允许的 IPv6 回环 runner 地址可以完成请求', async (t) => {
  const server = createServer((_request, response) =>
    response.end('runner-ok'),
  );
  try {
    await new Promise<void>((accept, reject) => {
      server.once('error', reject);
      server.listen(0, '::1', accept);
    });
  } catch (error: any) {
    if (['EAFNOSUPPORT', 'EADDRNOTAVAIL'].includes(error.code))
      return t.skip('此环境未启用 IPv6 回环');
    throw error;
  }
  const previous = {
    url: process.env.SEDGE_THEME_RUNNER_URL,
    socket: process.env.SEDGE_THEME_RUNNER_SOCKET,
    token: process.env.SEDGE_THEME_RUNNER_TOKEN,
  };
  try {
    const address = server.address();
    assert.ok(address && typeof address !== 'string');
    process.env.SEDGE_THEME_RUNNER_URL = `http://[::1]:${address.port}`;
    process.env.SEDGE_THEME_RUNNER_TOKEN =
      'acceptance-local-test-token-000000000000';
    delete process.env.SEDGE_THEME_RUNNER_SOCKET;
    assert.equal((await runnerRequest('/v1/runtime')).toString(), 'runner-ok');
  } finally {
    for (const [name, value] of Object.entries({
      SEDGE_THEME_RUNNER_URL: previous.url,
      SEDGE_THEME_RUNNER_SOCKET: previous.socket,
      SEDGE_THEME_RUNNER_TOKEN: previous.token,
    })) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
    await new Promise<void>((accept, reject) =>
      server.close((error) => (error ? reject(error) : accept())),
    );
  }
});

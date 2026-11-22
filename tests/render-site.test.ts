import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, writeFile, rm, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { resolve, join } from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { renderContent } from '../packages/render/src/index.ts';
import type { ContentBundle } from '../packages/contracts/src/index.ts';
import { publicComments, taxonomyPath } from '../apps/site/src/lib/content.ts';
const exec = promisify(execFile);
test('静态构建只保留公开留言字段，待审核内容与联系方式不会进入产物', () => {
  const comments = publicComments([
    {
      id: 'a',
      subjectId: 's',
      parentId: null,
      name: '读者',
      website: '',
      body: '公开留言',
      createdAt: '2026-01-01T00:00:00.000Z',
      isAdmin: false,
    },
    {
      id: 'b',
      subjectId: 's',
      parentId: null,
      name: '待审核',
      website: '',
      body: '不该发布',
      email: 'reader@example.invalid',
      status: 'pending',
      createdAt: '2026-01-01T00:00:00.000Z',
      isAdmin: false,
    },
    {
      id: 'c',
      subjectId: 's',
      parentId: null,
      name: '已隐藏',
      website: '',
      body: '不该发布',
      status: 'hidden',
      createdAt: '2026-01-01T00:00:00.000Z',
      isAdmin: false,
    },
    {
      id: 'd',
      subjectId: 's',
      parentId: 'b',
      name: '带私有字段',
      website: '',
      body: '回复',
      status: 'approved',
      email: 'other@example.invalid',
      actor: 'private-actor-key',
      createdAt: '2026-01-01T00:00:00.000Z',
      isAdmin: false,
    },
    {
      id: 'e',
      subjectId: 's',
      parentId: null,
      name: '登录读者',
      website: '',
      body: '来自第三方账号',
      provider: 'github',
      subject: '42',
      email: 'signed@example.invalid',
      status: 'approved',
      createdAt: '2026-01-01T00:00:00.000Z',
      isAdmin: false,
    },
  ] as never);
  assert.deepEqual(
    comments.map((c) => c.id),
    ['a', 'd', 'e'],
  );
  // Reserved identity is forwarded when present, so a future core that writes it
  // is not silently stripped; an anonymous comment still carries neither key.
  assert.equal(comments[2]!.provider, 'github');
  assert.equal(comments[2]!.subject, '42');
  assert.equal(comments[0]!.provider, undefined);
  assert.equal('provider' in comments[0]!, false);
  assert.equal(JSON.stringify(comments).includes('example.invalid'), false);
  assert.equal(JSON.stringify(comments).includes('private-actor-key'), false);
  // A reply whose parent was dropped must not point at a hidden comment.
  assert.equal(comments[1]!.parentId, 'b');
});
test('taxonomy names cannot create nested or colliding paths', () => {
  assert.equal(taxonomyPath('tags', 'a/b'), '/tags/a~2f~b');
  assert.notEqual(taxonomyPath('tags', 'a/b'), taxonomyPath('tags', 'a~2f~b'));
});

test('shared renderer builds Chinese headings, math, highlighted code and safe HTML', async () => {
  const rendered = await renderContent(
    'markdown',
    '## 中文标题\n\n## 中文标题\n\n$$E=mc^2$$\n\n```typescript\nconst greeting = "你好";\n```\n\n<details><summary>更多</summary>保留内容</details>\n\n| 列 | 值 |\n|---|---|\n| A | B |',
  );
  assert.deepEqual(
    rendered.toc.map((h) => h.id),
    ['content-中文标题', 'content-中文标题-2'],
  );
  assert.match(rendered.html, /class="katex"/);
  assert.match(rendered.html, /class="shiki/);
  assert.match(rendered.html, /<details>/);
  assert.match(rendered.html, /<table>/);
  assert.match(rendered.text, /你好/);
});
test('untrusted HTML cannot inject scripts, handlers, clobbering ids or unsafe links', async () => {
  const rendered = await renderContent(
    'html',
    '<h2 id="location">安全</h2><script>alert(1)</script><img src="https://example.com/photo.jpg" onerror="alert(1)"><a href="javascript:alert(1)">bad</a><iframe src="https://example.com"></iframe><div style="position:fixed">safe</div><input id="document" name="cookie"><a href="https://example.com">good</a>',
  );
  assert.doesNotMatch(
    rendered.html,
    /<script|onerror|javascript:|<iframe|position:fixed|\sid="location"|name="cookie"/,
  );
  assert.match(rendered.html, /https:\/\/example.com\/photo.jpg/);
  assert.match(rendered.html, /rel="noopener noreferrer"/);
  assert.match(rendered.html, /id="content-安全"/);
  assert.ok(rendered.warnings.some((w) => w.includes('iframe')));
});
test('math refuses trusted HTML commands and unknown code languages remain readable', async () => {
  const rendered = await renderContent(
    'markdown',
    '$$\\href{javascript:alert(1)}{x}$$\n\n```unknownlang\n<script>alert("text")</script>\n```',
  );
  assert.doesNotMatch(rendered.html, /href="javascript:/);
  assert.doesNotMatch(rendered.html, /<script>/);
  assert.match(rendered.html, /(?:&lt;|&#x3C;)script/);
  assert.ok(rendered.warnings.some((w) => w.includes('unknownlang')));
});
test('legacy HTML fragment links follow sanitized heading ids', async () => {
  const rendered = await renderContent(
    'html',
    '<a href="#old-title">跳转</a><h2 id="old-title">原文标题</h2>',
  );
  assert.match(rendered.html, /href="#content-原文标题"/);
  assert.match(rendered.html, /data-legacy-id="old-title"/);
  assert.doesNotMatch(rendered.html, /\sid="old-title"(?:\s|>)/);
});
test('static bundle builds original URLs, both pagination routes, feeds, search and local math assets', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-site-test-'));
  try {
    const fixture = JSON.parse(
      await readFile(resolve('tests/fixtures/content/bundle.json'), 'utf8'),
    ) as ContentBundle;
    fixture.settings.pageSize = 5;
    fixture.contents = Array.from({ length: 6 }, (_, i) => ({
      ...fixture.contents[0]!,
      id: `fixture-${i}`,
      path: `/archives/${250 + i}`,
      title: `静态文章 ${i}`,
    }));
    fixture.contents[0]!.snapshot.comments = [
      {
        id: 'comment-a',
        subjectId: 'fixture-0',
        name: '读者',
        website: '',
        body: '离线仍可阅读的留言',
        createdAt: fixture.generatedAt,
        parentId: null,
        isAdmin: false,
      },
    ];
    const input = join(dir, 'bundle.json'),
      output = join(dir, 'dist');
    await writeFile(input, JSON.stringify(fixture));
    await exec(process.execPath, ['scripts/build.mjs'], {
      cwd: resolve('apps/site'),
      env: {
        ...process.env,
        SEDGE_BUNDLE_PATH: input,
        SEDGE_OUTPUT_DIR: output,
      },
      timeout: 90000,
      maxBuffer: 2e6,
    });
    const article = await readFile(
      join(output, 'archives/250/index.html'),
      'utf8',
    );
    assert.match(article, /静态文章 0/);
    assert.match(article, /离线仍可阅读的留言/);
    assert.match(article, /class="katex"/);
    assert.match(article, /const/);
    assert.doesNotMatch(article, /X-Visitor-Token|"email"\s*:/);
    assert.match(
      await readFile(join(output, 'index/page/1/index.html'), 'utf8'),
      /url=\//,
    );
    assert.match(
      await readFile(join(output, 'index/page/2/index.html'), 'utf8'),
      /url=\/page\/2/,
    );
    assert.match(
      await readFile(join(output, 'page/2/index.html'), 'utf8'),
      /静态文章 5/,
    );
    for (const file of [
      'rss.xml',
      'sitemap.xml',
      'robots.txt',
      '404.html',
      'tags/技术/index.html',
      'categories/编程/index.html',
      'pagefind/pagefind.js',
      'pagefind/pagefind-entry.json',
    ])
      assert.ok((await stat(join(output, file))).isFile());
    const cssPath = article.match(/href="(\/_astro\/[^"]+\.css)"/)?.[1];
    assert.ok(cssPath);
    const css = await readFile(join(output, cssPath), 'utf8');
    assert.match(css, /KaTeX_Main-Regular/);
    assert.doesNotMatch(css, /fonts\.googleapis/);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

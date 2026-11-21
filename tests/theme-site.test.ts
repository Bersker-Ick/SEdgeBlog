import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, writeFile, rm, stat, cp } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { resolve, join } from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { insertAtCursor } from '../packages/theme-sdk/src/emoji.ts';
const exec = promisify(execFile);

test('preview interaction initialization performs no network or storage access', async () => {
  const source = await readFile(
    resolve('packages/theme-sdk/src/scripts/interactions.ts'),
    'utf8',
  );
  const code = ts.transpile(source, {
    target: ts.ScriptTarget.ES2023,
    module: ts.ModuleKind.None,
  });
  let initialized = 0;
  const root = {
    dataset: { readOnly: 'true' },
    querySelector() {
      throw Error('preview touched interactive controls');
    },
  };
  runInNewContext(code, {
    exports: {},
    // 转译后的脚本会把模块导入变成 require；这里只放行已知的纯函数依赖。
    require: (id: string) => {
      if (id === '../emoji') return { insertAtCursor };
      throw Error(`unexpected require: ${id}`);
    },
    document: {
      querySelectorAll() {
        initialized++;
        return [root];
      },
    },
    fetch() {
      throw Error('preview requested network');
    },
    localStorage: new Proxy(
      {},
      {
        get() {
          throw Error('preview accessed storage');
        },
      },
    ),
  });
  assert.equal(initialized, 1);
});

test('both theme packages build every public page from an external directory with frozen options and assets', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-theme-site-'));
  try {
    const original = JSON.parse(
      await readFile(resolve('tests/fixtures/content/bundle.json'), 'utf8'),
    );
    const fixture = { ...original, schemaVersion: 2, preview: true };
    fixture.settings.pageSize = 5;
    fixture.settings.apiUrl = 'https://api.example.invalid';
    fixture.contents = Array.from({ length: 6 }, (_, i) => ({
      ...structuredClone(original.contents[0]),
      id: `theme-fixture-${i}`,
      path: `/archives/${250 + i}`,
      title: `主题测试文章 ${i}`,
    }));
    // UTC crosses a day and year here, while both timestamps share a Shanghai day.
    fixture.contents[0].publishedAt = '2026-12-31T18:00:00.000Z';
    fixture.contents[0].updatedAt = '2027-01-01T01:00:00.000Z';
    fixture.contents[0].excerpt = `https://example.invalid/${'long-url-segment'.repeat(20)}`;
    fixture.contents[1].publishedAt = '2026-09-05T14:00:00.000Z';
    fixture.contents[1].updatedAt = '2026-09-05T18:00:00.000Z';
    fixture.contents.push({
      ...structuredClone(original.contents[0]),
      id: 'theme-page',
      kind: 'page',
      path: '/about',
      title: '关于作者',
    });
    fixture.contents.push({
      ...structuredClone(original.contents[0]),
      id: 'theme-guestbook',
      kind: 'page',
      path: '/ly',
      title: '留言',
    });
    fixture.redirects = [{ from: '/old-article', to: '/archives/250' }];
    fixture.contents[0].snapshot.comments = [
      {
        id: 'theme-comment',
        subjectId: 'theme-fixture-0',
        name: '读者',
        website: '',
        body: '预览保留公开留言快照',
        createdAt: fixture.generatedAt,
        parentId: null,
        isAdmin: false,
      },
    ];
    const rendered: string[] = [];
    for (const name of ['paper', 'column']) {
      const digest = (name === 'paper' ? 'a' : 'b').repeat(64);
      fixture.theme = {
        id: `sedge.${name}`,
        version: JSON.parse(
          await readFile(resolve(`themes/${name}/theme.json`), 'utf8'),
        ).version,
        packageDigest: digest,
        themeApiVersion: '1.0.0',
        settingsSchemaVersion: 1,
        configRevision: 3,
        options: { accent: '#123456', showToc: false, readingWidth: 700 },
        runtimeDigest: 'c'.repeat(64),
      };
      const themeDir = join(dir, name),
        output = join(dir, `${name}-dist`),
        input = join(dir, `${name}.json`);
      await cp(resolve(`themes/${name}`), themeDir, { recursive: true });
      if (name === 'paper') {
        const layoutPath = join(themeDir, 'src/Layout.astro');
        await writeFile(
          layoutPath,
          (await readFile(layoutPath, 'utf8')) +
            `\n<script>import { registerPageMount } from '@sedge/theme-sdk';registerPageMount((signal) => { document.documentElement.dataset.testLifecycle = 'mounted'; return () => {}; });</script>\n`,
        );
        const templatePath = join(themeDir, 'src/Content.astro');
        const template = await readFile(templatePath, 'utf8');
        const independent = template
          .replace('  Interactions,', '  LikeButton,\n  Comments,')
          .replaceAll("'@sedge/theme-sdk'", "'@sedge/theme-sdk/components'")
          .replace(
            '<Interactions subject={page.interactions} />',
            '<>{page.kind !== "guestbook" && <LikeButton subject={page.interactions} />}{page.kind !== "page" && <Comments subject={page.interactions} />}</>',
          );
        assert.notEqual(independent, template);
        await writeFile(templatePath, independent);
      }
      await writeFile(input, JSON.stringify(fixture));
      await exec(process.execPath, ['scripts/build.mjs'], {
        cwd: resolve('apps/site'),
        env: {
          ...process.env,
          SEDGE_BUNDLE_PATH: input,
          SEDGE_OUTPUT_DIR: output,
          SEDGE_THEME_DIR: themeDir,
          SEDGE_THEME_WORK_DIR: join(dir, `${name}-cache`),
        },
        timeout: 90000,
        maxBuffer: 2e6,
      });
      const article = await readFile(
        join(output, 'archives/250/index.html'),
        'utf8',
      );
      assert.match(article, /class="katex"/);
      assert.doesNotMatch(article, /<p>更新于/);
      assert.match(
        await readFile(join(output, 'archives/251/index.html'), 'utf8'),
        /<p>更新于 2026年9月6日<\/p>/,
      );
      assert.equal((article.match(/data-like(?:\s|=|>)/g) ?? []).length, 1);
      assert.equal(
        (article.match(/data-comment-list(?:\s|=|>)/g) ?? []).length,
        1,
      );
      const ids = [...article.matchAll(/\sid="([^"]+)"/g)].map(
        (match) => match[1],
      );
      assert.equal(
        new Set(ids).size,
        ids.length,
        '组合组件不能生成重复的文档 id',
      );
      if (name === 'paper') {
        const standaloneLike = await readFile(
          join(output, 'about/index.html'),
          'utf8',
        );
        const standaloneComments = await readFile(
          join(output, 'ly/index.html'),
          'utf8',
        );
        assert.match(standaloneLike, /data-like(?:\s|=|>)/);
        assert.doesNotMatch(standaloneLike, /data-comment-list/);
        assert.match(standaloneComments, /data-comment-list/);
        assert.doesNotMatch(standaloneComments, /data-like(?:\s|=|>)/);
      }

      assert.match(article, /预览保留公开留言快照/);
      assert.match(article, /data-read-only="true"/);
      assert.doesNotMatch(article, /<form data-comment-form/);
      assert.doesNotMatch(article, /class="desktop-toc"|class="mobile-toc"/);
      assert.match(article, /noindex,follow/);
      assert.match(article, /--theme-accent:#123456;--reading-width:700px/);
      assert.equal((article.match(/<html\b/g) ?? []).length, 1);
      assert.equal((article.match(/<h1\b/g) ?? []).length, 1);
      assert.match(article, new RegExp(`data-site-theme="sedge.${name}"`));
      for (const file of [
        'index.html',
        'page/2/index.html',
        'index/page/2/index.html',
        'about/index.html',
        'ly/index.html',
        'archives/index.html',
        'tags/index.html',
        'categories/index.html',
        'tags/技术/index.html',
        'categories/编程/index.html',
        'search/index.html',
        '404.html',
        'rss.xml',
        'robots.txt',
        'sitemap.xml',
        'pagefind/pagefind.js',
        `_themes/${digest}/mark.svg`,
      ])
        assert.ok(
          (await stat(join(output, file))).isFile(),
          `${name}: ${file}`,
        );
      assert.match(
        await readFile(join(output, 'old-article/index.html'), 'utf8'),
        /url=\/archives\/250/,
      );
      const home = await readFile(join(output, 'index.html'), 'utf8');
      const archives = await readFile(
        join(output, 'archives/index.html'),
        'utf8',
      );
      assert.match(archives, /<h2>2027<\/h2>/);
      assert.match(
        archives,
        /datetime="2026-12-31T18:00:00.000Z">\s*01-01\s*<\/time>/,
      );
      if (name === 'column') {
        assert.match(
          home,
          /datetime="2026-12-31T18:00:00.000Z">\s*2027-01-01\s*<\/time>/,
        );
      }
      rendered.push(home);
      assert.match(
        home,
        name === 'paper' ? /class="site-header"/ : /class="column-rail"/,
      );
    }
    assert.notEqual(rendered[0], rendered[1]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

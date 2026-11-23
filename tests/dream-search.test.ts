import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, writeFile, rm, realpath } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve, relative, isAbsolute, sep } from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { Window } from 'happy-dom';
import { COMMENT_EMOJIS } from '../packages/theme-sdk/src/emoji.ts';

const exec = promisify(execFile);

/**
 * 搜索索引的端到端检查：真实构建一份带「瞬间」的站点，再核对产物里的
 * Pagefind 标记与页面计数。
 *
 * 两条不变量：
 * 1. 列表页只索引标题与说明，条目一律 `data-pagefind-ignore` —— 否则一次
 *    查询会同时返回列表页和单条内容页，摘要还是整页拼接的。
 * 2. 单条瞬间有自己的页面、自己的 `data-pagefind-body` 与类型标记，因此能被
 *    单独搜到，不必依赖列表页锚点。
 */
test(
  'Dream 站点：瞬间单独成页并被索引，列表页条目不重复计入',
  { timeout: 150_000 },
  async () => {
    // 用 TMPDIR 而不是硬编码 /tmp：CI 的 /workspace 与 / 是两个设备，站点构建
    // 会把 .astro 里的产物 rename 到 outDir，跨设备直接 EXDEV。CI 已把 TMPDIR
    // 指到 /workspace/.local/tmp，走 tmpdir() 才能落在同一个设备上。
    const systemTemporary = tmpdir();
    const directory = await realpath(
      await mkdtemp(join(systemTemporary, 'sedge-dream-search-')),
    );
    const relativeToRepo = relative(resolve('.'), directory);
    // CI 把 TMPDIR 指到 <repo>/.local/tmp，让构建产物与 Astro 的工作目录落在
    // 同一设备（/workspace 与 / 是两个设备，跨设备 rename 会 EXDEV）。.local/
    // 已在 .gitignore 与 .dockerignore 里，产物不会被当成仓库内容，因此允许。
    const inPrivateLocal =
      relativeToRepo === '.local' || relativeToRepo.startsWith(`.local${sep}`);
    assert(
      relativeToRepo.startsWith('..') || isAbsolute(relativeToRepo) || inPrivateLocal,
      '临时目录要在仓库外，或位于已被忽略的 .local/ 下',
    );
    try {
      const original = JSON.parse(
        await readFile('tests/fixtures/content/bundle.json', 'utf8'),
      );
      const post = structuredClone(original.contents[0]);
      const container = {
        ...structuredClone(post),
        id: 'fixture-moments-page',
        kind: 'page',
        title: '瞬间',
        path: '/moments',
        body: '随手记录工作与生活里的片段。',
        excerpt: '',
        tags: [],
        categories: [],
        features: { template: 'moments' },
      };
      const moment = {
        ...structuredClone(post),
        id: 'fixture-moment-display',
        kind: 'moment',
        title: '换了新的显示器',
        path: '/moments/display',
        body: '4K 27 寸，写代码和看图纸都舒服多了，就是字体要调到 125%。',
        excerpt: '',
        tags: [],
        categories: [],
        features: { template: 'default' },
      };
      const bundle = {
        ...original,
        contents: [post, container, moment],
        extensions: {
          schemaVersion: 1,
          plugins: [{ id: 'moments', version: '1.0.0', revision: 1 }],
          capabilities: [],
          feeds: [],
          music: [],
          collections: { moments: { title: '瞬间', pageSize: 10 } },
        },
      };
      const input = join(directory, 'bundle.json');
      const output = join(directory, 'output');
      await writeFile(input, JSON.stringify(bundle));
      await exec(process.execPath, ['scripts/build.mjs'], {
        cwd: resolve('apps/site'),
        env: {
          ...process.env,
          TMPDIR: directory,
          SEDGE_BUNDLE_PATH: input,
          SEDGE_THEME_DIR: resolve('themes/dream'),
          SEDGE_OUTPUT_DIR: output,
          SEDGE_THEME_WORK_DIR: join(directory, 'work'),
        },
        timeout: 120_000,
        maxBuffer: 4 * 1024 * 1024,
      });

      const window = new Window();
      const parse = (html: string) =>
        new window.DOMParser().parseFromString(html, 'text/html');

      const listHtml = await readFile(
        join(output, 'moments/index.html'),
        'utf8',
      );
      const list = parse(listHtml);
      const items = [...list.querySelectorAll('.sdk-collection li')];
      assert.equal(items.length, 1, '列表页应渲染一条瞬间');
      assert(
        items.every((item) => item.hasAttribute('data-pagefind-ignore')),
        '列表页的瞬间条目必须排除在索引之外',
      );
      assert.equal(
        list.querySelector('h1')!.getAttribute('data-pagefind-meta'),
        'title',
      );
      assert.equal(
        list
          .querySelector('[data-pagefind-meta^="type:"]')!
          .getAttribute('data-pagefind-meta'),
        'type:moments',
        '类型标记用机器值的内联形式，不会把标签文字带进正文摘录',
      );

      const momentHtml = await readFile(
        join(output, 'moments/display/index.html'),
        'utf8',
      );
      const detail = parse(momentHtml);
      assert(
        detail.querySelector('[data-pagefind-body]'),
        '单条瞬间要有索引正文',
      );
      assert.equal(
        detail
          .querySelector('[data-pagefind-meta^="type:"]')!
          .getAttribute('data-pagefind-meta'),
        'type:moment',
        '单条瞬间的类型标记决定搜索结果里的徽标',
      );
      assert.equal(
        detail.querySelector('h1')!.textContent!.trim(),
        '换了新的显示器',
      );

      // 评论表情：面板默认收起，24 个表情全部是按钮，键盘可达。
      const toggle = detail.querySelector('[data-emoji-toggle]')!;
      const picker = detail.querySelector('[data-emoji-picker]')!;
      assert(toggle, '评论表单要有表情入口');
      assert.equal(toggle.getAttribute('aria-expanded'), 'false');
      assert(picker.hasAttribute('hidden'), '表情面板默认收起');
      assert.equal(
        toggle.getAttribute('aria-controls'),
        picker.getAttribute('id'),
      );
      const emojiButtons = [...picker.querySelectorAll('button[data-emoji]')];
      assert.equal(emojiButtons.length, COMMENT_EMOJIS.length);
      assert(
        emojiButtons.every((button) =>
          button.getAttribute('aria-label')?.startsWith('插入 '),
        ),
        '每个表情按钮都要有可读名称',
      );

      const entryPath = join(output, 'pagefind/pagefind-entry.json');
      const entryText = await readFile(entryPath, 'utf8');
      assert(
        entryText.length > 0,
        `Pagefind 索引元数据为空：${entryPath}；产物可能被截断，或临时目录落在与工作区不同的设备上`,
      );
      const entry = JSON.parse(entryText);
      assert.equal(
        entry.languages['zh-cn'].page_count,
        3,
        '索引应恰好包含文章、瞬间列表页与单条瞬间三个页面',
      );
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
);

import test from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  readFile,
  writeFile,
  mkdir,
  rm,
  cp,
  realpath,
  readdir,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve, relative, isAbsolute, sep } from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { Window } from 'happy-dom';
import {
  THEME_API_VERSION,
  type ContentBundle,
} from '../packages/contracts/src/index.ts';
import {
  inspectThemeDirectory,
  validateThemeOptions,
  readZip,
} from '../packages/theme-tools/src/index.ts';
import {
  collectArtifact,
  validateArtifactFiles,
} from '../packages/theme-tools/src/build.ts';

const exec = promisify(execFile);

test(
  'Dream 主题：仓库外冻结主题在四种布局下构建完整可校验静态产物',
  { timeout: 150_000 },
  async (t) => {
    // Do not inherit a repository-local TMPDIR: this catches Astro's external
    // component client-script resolution, not just a same-tree source build.
    // 同 dream-search：走 TMPDIR，避免在 CI 上把构建产物放到另一个设备。
    const systemTemporary = tmpdir();
    const directory = await realpath(
      await mkdtemp(join(systemTemporary, 'sedge-dream-site-')),
    );
    const relativeToRepo = relative(resolve('.'), directory);
    // 同 dream-search：CI 的 TMPDIR 在 <repo>/.local/tmp，产物要和工作目录
    // 同设备，而 .local/ 已被 Git 与 Docker 忽略，允许作为构建临时区。
    const inPrivateLocal =
      relativeToRepo === '.local' || relativeToRepo.startsWith(`.local${sep}`);
    assert(
      relativeToRepo.startsWith('..') || isAbsolute(relativeToRepo) || inPrivateLocal,
      '临时目录要在仓库外，或位于已被忽略的 .local/ 下',
    );
    try {
      const themeDirectory = join(directory, 'external-theme');
      await cp(resolve('themes/dream'), themeDirectory, { recursive: true });
      await mkdir(join(themeDirectory, 'public'), { recursive: true });
      for (const [filename, color] of [
        ['desktop.svg', '#23778b'],
        ['mobile.svg', '#b96736'],
      ] as const) {
        await writeFile(
          join(themeDirectory, 'public', filename),
          `<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180" viewBox="0 0 320 180"><rect width="320" height="180" fill="${color}"/><path d="M0 180 130 40 320 180" fill="#e9ece7"/></svg>`,
        );
      }
      const layoutSource = await readFile(
        join(themeDirectory, 'src/Layout.astro'),
        'utf8',
      );
      assert.match(layoutSource, /<script\s+src="\.\/reading\.ts"/);
      const theme = inspectThemeDirectory(themeDirectory);
      const assetBase = `/_themes/${theme.packageDigest}/`;
      const original = JSON.parse(
        await readFile('tests/fixtures/content/bundle.json', 'utf8'),
      );
      const oldImageUrl =
        'https://legacy-media.example.invalid/photos/original-image.png';
      const mainPost = {
        ...structuredClone(original.contents[0]),
        id: 'dream-public-post',
        title: '迁移后的公开教程',
        body: `## 阅读起点\n\n迁移摘录唯一标记，记录原有教程的阅读内容。\n\n![旧图地址](${oldImageUrl})\n\n## 安装步骤\n\n正文仍有公式 $E=mc^2$ 和代码。\n\n\`\`\`typescript\nconst title = '公开教程';\n\`\`\`\n\n## 后续记录\n\n继续保留原来的文章路径。`,
        excerpt: '',
        cover: oldImageUrl,
        tags: ['迁移', '教程'],
        categories: ['技术'],
      };
      const related = {
        ...structuredClone(mainPost),
        id: 'dream-related-public',
        path: '/archives/251',
        title: '相关的公开教程',
        excerpt: '公开的关联摘要',
        body: '相关教程公开正文。',
        publishedAt: '2026-09-04T00:00:00.000Z',
        tags: ['迁移'],
        cover: '',
      };
      const unrelated = {
        ...structuredClone(related),
        id: 'dream-unrelated-public',
        path: '/archives/252',
        title: '另一篇无关随笔',
        tags: ['生活'],
        categories: ['随笔'],
      };
      // A synthetic private sibling is deliberately outside both frozen inputs.
      // No production export or unpublished record is read into this test.
      await writeFile(
        join(directory, 'private-source.txt'),
        '未进入公开快照的私有标记',
      );
      for (const layout of ['three', 'left', 'right', 'single'] as const) {
        await t.test(layout, async () => {
          const bundle: ContentBundle = {
            ...structuredClone(original),
            schemaVersion: 2,
            preview: true,
            releaseId: `dream-static-${layout}`,
            settings: {
              ...original.settings,
              title: '迁移阅读日志',
              description: '写下技术，也记录生活。',
              author: '合成作者',
              siteUrl: 'https://new-blog.example.invalid',
              apiUrl: '',
              adminUrl: 'https://admin.example.invalid/console',
              pageSize: 5,
              footer: '记录每一次新的发现',
              navigation: [
                { label: '首页', href: '/' },
                { label: '归档', href: '/archives' },
                { label: '留言', href: '/ly' },
              ],
            },
            contents: [mainPost, related, unrelated],
            redirects: [{ from: '/legacy-article', to: mainPost.path }],
            theme: {
              id: theme.manifest.id,
              version: theme.manifest.version,
              packageDigest: theme.packageDigest,
              themeApiVersion: THEME_API_VERSION,
              settingsSchemaVersion: theme.manifest.settingsSchemaVersion,
              configRevision: 7,
              runtimeDigest: 'c'.repeat(64),
              options: validateThemeOptions(theme.settingsSchema, {
                layout,
                hero: {
                  image: `${assetBase}desktop.svg`,
                  mobileImage: `${assetBase}mobile.svg`,
                  video: 'https://media.example.invalid/landscape.mp4',
                  title: '走过山海，留下文字',
                },
                banners: [
                  {
                    title: '精选旧教程',
                    url: mainPost.path,
                    image: `${assetBase}desktop.svg`,
                  },
                  {
                    title: '另一篇精选',
                    url: related.path,
                    image: `${assetBase}mobile.svg`,
                  },
                ],
                announcement: {
                  text: '近期整理旧文章，欢迎继续阅读。',
                  url: '/archives',
                  label: '翻阅归档',
                },
                footer: {
                  copyright: '合成版权文字',
                  icp: '测试ICP备案',
                  police: '测试公安备案',
                  policeUrl: 'https://beian.example.invalid/record',
                  startDate: '2020-01-02',
                  startDateStyle: 'uptime',
                  stats: ['posts', 'views'],
                },
                article: { shareChannels: ['qq', 'weibo', 'link'] },
              }),
            },
          };
          const input = join(directory, `${layout}.json`);
          const output = join(directory, `${layout}-output`);
          await writeFile(input, JSON.stringify(bundle));
          await exec(process.execPath, ['scripts/build.mjs'], {
            cwd: resolve('apps/site'),
            env: {
              ...process.env,
              TMPDIR: directory,
              SEDGE_BUNDLE_PATH: input,
              SEDGE_THEME_DIR: themeDirectory,
              SEDGE_OUTPUT_DIR: output,
              SEDGE_THEME_WORK_DIR: join(directory, `${layout}-work`),
            },
            timeout: 90_000,
            maxBuffer: 4 * 1024 * 1024,
          });
          const files = await collectArtifact(output);
          validateArtifactFiles(files, bundle);
          const homeHtml = files.get('index.html')!.toString();
          const articleHtml = files.get('archives/250/index.html')!.toString();
          const win = new Window({
            settings: {
              disableCSSFileLoading: true,
              disableJavaScriptFileLoading: true,
              disableJavaScriptEvaluation: true,
            },
          });
          try {
            const home = new win.DOMParser().parseFromString(
              homeHtml,
              'text/html',
            );
            const article = new win.DOMParser().parseFromString(
              articleHtml,
              'text/html',
            );
            assert(home.querySelector(`.dream-layout-${layout}`));
            assert.equal(
              Boolean(home.querySelector('.dream-left')),
              layout === 'three' || layout === 'left',
            );
            assert.equal(
              Boolean(home.querySelector('.dream-right')),
              layout === 'three' || layout === 'right',
            );
            assert.equal(
              article.querySelectorAll('.desktop-toc').length,
              layout === 'single' ? 0 : 1,
            );
            if (layout !== 'single')
              assert(
                article.querySelector(
                  `${layout === 'left' ? '.dream-left' : '.dream-right'} .desktop-toc`,
                ),
              );
            assert.equal(article.querySelectorAll('.mobile-toc').length, 1);
            assert.equal(home.querySelectorAll('h1').length, 1);
            // 列表卡的四项元信息与旧站一致：访问 / 评论 / 赞 / 热度
            const cards = home.querySelectorAll('.dream-post .post-meta');
            assert.equal(cards.length, 3);
            for (const card of cards)
              assert.equal(card.querySelectorAll('.sdk-metric').length, 4);
            const snapshotOf = (post: { snapshot?: unknown }) =>
              post.snapshot as {
                views: number;
                likes: number;
                comments: unknown[];
              };
            const expectedHeat = new Set(
              [mainPost, related, unrelated].map((post) => {
                const snapshot = snapshotOf(post);
                return `${(
                  Math.round(
                    (snapshot.views / 10 +
                      snapshot.likes * 2 +
                      snapshot.comments.length * 3 +
                      24) *
                      10,
                  ) / 10
                ).toFixed(1)}℃`;
              }),
            );
            const renderedHeat = home.querySelectorAll(
              '.sdk-metric-heat .sdk-metric-value',
            );
            assert.equal(renderedHeat.length, 3);
            for (const node of renderedHeat)
              assert(expectedHeat.has(node.textContent!), node.textContent!);
            // 文章页：面包屑三层、元信息含评论数
            assert.equal(
              article.querySelectorAll('.sdk-breadcrumb li').length,
              3,
            );
            assert.match(
              article.querySelector('.article-header .post-meta')!.textContent!,
              /条评论/,
            );
            // 分享渠道：两个外链渠道 + 复制链接按钮，未配置的渠道不出现
            assert.equal(article.querySelectorAll('.sdk-share a').length, 2);
            assert(article.querySelector('[data-share-copy]'));
            assert.equal(
              article.querySelectorAll('.sdk-share-wechat').length,
              0,
            );
            // 海报：按钮携带标题与站点，二维码在构建期内联，运行时无需再请求
            const posterButton = article.querySelector('[data-share-poster]')!;
            assert.equal(
              posterButton.getAttribute('data-poster-title'),
              mainPost.title,
            );
            assert.equal(
              posterButton.getAttribute('data-poster-site'),
              '迁移阅读日志',
            );
            assert.match(
              article.querySelector('template[data-share-poster-qr]')!
                .innerHTML,
              /<svg/,
            );
            // 登录入口：地址来自站点设置，仅在有值时出现
            const adminLink = home.querySelector('.dream-admin-link')!;
            assert.equal(
              adminLink.getAttribute('href'),
              'https://admin.example.invalid/console',
            );
            assert.equal(adminLink.getAttribute('rel'), 'noopener');
            assert.match(adminLink.getAttribute('aria-label')!, /登录/);
            // 页脚：构建期统计与“已运行”占位（脚本禁用时显示起始日期）
            const footerStats = home.querySelector('.dream-footer-stats');
            assert(footerStats);
            assert.match(footerStats.textContent!, /文章 3/);
            assert.match(footerStats.textContent!, /阅读 \d+/);
            assert(home.querySelector('[data-uptime]'));
            assert.equal(article.querySelectorAll('h1').length, 1);
            assert.equal(
              article.querySelector('h1')!.textContent,
              mainPost.title,
            );
            assert.equal(
              article.querySelector('[data-pagefind-body] h1'),
              article.querySelector('h1'),
            );
            assert.equal(
              home.querySelector('.dream-hero-title')!.textContent,
              '走过山海，留下文字',
            );
            assert.equal(
              home.querySelector('picture source')!.getAttribute('srcset'),
              `${assetBase}mobile.svg`,
            );
            assert.equal(
              home.querySelector('picture source')!.getAttribute('media'),
              '(max-width: 760px)',
            );
            const video = home.querySelector('video')!;
            assert.equal(video.hasAttribute('autoplay'), false);
            assert.equal(video.getAttribute('data-autoplay'), 'false');
            assert.equal(video.getAttribute('preload'), 'none');
            assert(video.hasAttribute('controls'));
            const slides = [...home.querySelectorAll('[data-slide]')];
            assert.equal(slides.length, 2);
            assert.deepEqual(
              slides.map((slide) => slide.getAttribute('href')),
              [mainPost.path, related.path],
            );
            assert(
              slides.every(
                (slide) =>
                  !slide.hasAttribute('hidden') &&
                  slide.getAttribute('aria-hidden') !== 'true',
              ),
            );
            assert(
              home
                .querySelector('[data-carousel-controls]')!
                .hasAttribute('hidden'),
            );
            assert.match(
              home.querySelector('.dream-home-announcement')!.textContent,
              /近期整理旧文章/,
            );
            assert.equal(
              home
                .querySelector('.dream-home-announcement a')!
                .getAttribute('href'),
              '/archives',
            );
            assert.equal(
              home
                .querySelector('.dream-footer time')!
                .getAttribute('datetime'),
              '2020-01-02',
            );
            assert.match(
              home.querySelector('.dream-footer')!.textContent,
              /合成版权文字/,
            );
            assert.match(
              home.querySelector('.dream-filing')!.textContent,
              /测试ICP备案.*测试公安备案/,
            );
            assert.equal(
              article.querySelector('.dream-related a')!.getAttribute('href'),
              related.path,
            );
            assert.doesNotMatch(
              article.querySelector('.dream-related')!.textContent,
              /另一篇无关随笔/,
            );
            assert.equal(
              article.querySelector('.prose img')!.getAttribute('src'),
              oldImageUrl,
            );
            assert.equal(
              article.querySelector('.article-cover')!.getAttribute('src'),
              oldImageUrl,
            );
            assert.match(
              home.querySelector('.dream-post-text p')!.textContent,
              /迁移摘录唯一标记/,
            );
            assert(article.querySelector('.prose .katex'));
            assert(article.querySelector('.prose pre code'));
            const ids = [...article.querySelectorAll('[id]')].map(
              (element) => element.id,
            );
            assert.equal(ids.length, new Set(ids).size);
            assert.equal(
              article
                .querySelector('link[rel="canonical"]')!
                .getAttribute('href'),
              `https://new-blog.example.invalid${mainPost.path}`,
            );
            assert.equal(article.querySelector('.dream-hero'), null);
          } finally {
            await win.happyDOM.close();
          }
          for (const alias of ['index/page/1/index.html']) {
            assert(files.has(alias), `missing legacy alias ${alias}`);
            assert.match(files.get(alias)!.toString(), /http-equiv="refresh"/);
            assert.match(files.get(alias)!.toString(), /url=\//);
          }
          assert.match(
            files.get('legacy-article/index.html')!.toString(),
            /url=\/archives\/250/,
          );
          assert(files.has(`${assetBase.slice(1)}desktop.svg`));
          assert(files.has(`${assetBase.slice(1)}mobile.svg`));
          assert(
            [...files].some(
              ([path, bytes]) =>
                path.endsWith('.js') &&
                bytes.toString().includes('播放背景视频') &&
                bytes.toString().includes('data-mobile-navigation'),
            ),
            'the external theme reading script must compile into the artifact',
          );
          for (const [path, bytes] of files) {
            assert(!path.startsWith('private-source'));
            if (path.endsWith('.html'))
              assert.doesNotMatch(bytes.toString(), /未进入公开快照的私有标记/);
          }
          assert.equal(
            inspectThemeDirectory(themeDirectory).packageDigest,
            theme.packageDigest,
            'build must not rewrite the frozen external theme',
          );
        });
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
);

test(
  'Dream 主题：pack 入口在主题自身 .sedge 内检查构建并排除开发缓存',
  { timeout: 120_000 },
  async () => {
    const directory = await realpath(
      await mkdtemp(join(tmpdir(), 'sedge-dream-pack-')),
    );
    try {
      const project = join(directory, 'dream');
      await cp(resolve('themes/dream'), project, {
        recursive: true,
        filter: (source) =>
          !['.sedge', '.astro', 'node_modules'].includes(
            source.split(/[\\/]/).at(-1)!,
          ),
      });
      const original = inspectThemeDirectory(project);
      await mkdir(join(project, '.sedge'), { recursive: true });
      await writeFile(join(project, '.sedge', 'keep.txt'), '已有开发记录');
      // The public CLI invokes checkTheme before packTheme. checkTheme's work,
      // output and nested Astro cache are all descendants of this source theme.
      const { stdout } = await exec(
        process.execPath,
        ['--import', 'tsx', resolve('tools/theme.ts'), 'pack', project],
        {
          cwd: resolve('.'),
          env: { ...process.env, TMPDIR: directory },
          timeout: 90_000,
          maxBuffer: 2 * 1024 * 1024,
        },
      );
      assert.match(stdout, /主题已打包/);
      const archiveName = `${original.manifest.id}-${original.manifest.version}.sedge-theme.zip`;
      const files = readZip(
        await readFile(join(project, '.sedge', archiveName)),
      );
      assert(files.has('theme.json'));
      assert(files.has('src/reading.ts'));
      assert.match(
        files.get('src/Layout.astro')!.toString(),
        /<script\s+src="\.\/reading\.ts"/,
      );
      assert(
        ![...files.keys()].some((path) =>
          /(^|\/)(\.sedge|\.astro|node_modules)(\/|$)/.test(path),
        ),
      );
      assert.equal(
        await readFile(join(project, '.sedge', 'keep.txt'), 'utf8'),
        '已有开发记录',
      );
      assert.deepEqual(
        (await readdir(join(project, '.sedge'))).sort(),
        [archiveName, 'keep.txt'].sort(),
      );
      assert.equal(
        inspectThemeDirectory(project).packageDigest,
        original.packageDigest,
      );
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
);

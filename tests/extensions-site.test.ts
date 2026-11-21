import test from 'node:test';
import { runInNewContext } from 'node:vm';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { ContentFeaturesSchema } from '../packages/contracts/src/index.ts';
import {
  inspectThemeDirectory,
  validateThemeOptions,
} from '../packages/theme-tools/src/index.ts';
const exec = promisify(execFile);

test('扩展静态构建：三主题集合、模板容器、分页、搜索与宿主PWA从同一公开快照生成', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-extensions-site-'));
  try {
    const fixture = JSON.parse(
      await readFile('tests/fixtures/content/bundle.json', 'utf8'),
    );
    fixture.schemaVersion = 2;
    fixture.releaseId = 'extension-test-public';
    fixture.preview = false;
    fixture.settings.pageSize = 5;
    fixture.settings.apiUrl = '';
    fixture.settings.enhancements = {
      navigation: true,
      pwa: true,
      safeLinks: true,
      codeFold: true,
      imageFold: true,
      safeLinkDomains: [],
      donateImages: [],
    };
    fixture.settings.categoryDefinitions = [
      { name: '技术根' },
      { name: '编程', parent: '技术根' },
      { name: '待写' },
    ];
    fixture.settings.authors = [
      {
        id: 'writer',
        name: '合成作者',
        avatar: '',
        bio: '写作与观察',
        website: '',
      },
    ];
    fixture.settings.navigation = [
      {
        label: '发现',
        href: '/',
        children: [
          {
            label: '生活',
            href: '/moments',
            children: [{ label: '图库', href: '/photos' }],
          },
        ],
      },
    ];
    const article = fixture.contents[0];
    article.features = ContentFeaturesSchema.parse({
      authorId: 'writer',
      sourceName: '原始记录',
      sourceUrl: 'https://example.org/source',
      summary: '公开摘要',
      translationKey: 'parallel',
    });
    const clone = (
      id: string,
      kind: string,
      path: string,
      title: string,
      features: unknown = {},
    ) => ({
      ...structuredClone(article),
      id,
      kind,
      path,
      title,
      body: `公开正文 ${title}`,
      features: ContentFeaturesSchema.parse(features),
      snapshot: {
        ...structuredClone(article.snapshot),
        comments: [],
        likes: 0,
        views: 0,
      },
    });
    fixture.contents.push(
      ...Array.from({ length: 6 }, (_, i) =>
        clone(`moment-${i}`, 'moment', `/moments/entry-${i}`, `瞬间唯一词${i}`),
      ),
    );
    fixture.contents.push(
      clone('link-one', 'link', '/links/one', '好友灯塔', {
        link: { url: 'https://example.org', group: '技术' },
      }),
    );
    fixture.contents.push(
      clone('album-one', 'album', '/photos/one', '相册观察', {
        photos: [
          {
            url: 'https://example.org/photo.jpg',
            alt: '合成照片',
            caption: '测试图注',
          },
        ],
      }),
    );
    fixture.contents.push(
      clone('container', 'page', '/journal', '生活笔记', {
        template: 'moments',
      }),
    );
    fixture.contents.push(
      clone('parallel-en', 'post', '/english', 'English reading', {
        locale: 'en',
        translationKey: 'parallel',
      }),
    );
    fixture.extensions = {
      schemaVersion: 1,
      plugins: ['links', 'moments', 'photos', 'feeds', 'music', 'mail'].map(
        (id) => ({
          id,
          version: '1.0.0',
          revision: 1,
        }),
      ),
      capabilities: ['subscription'],
      collections: { moments: { title: '此刻', pageSize: 5 } },
      feeds: Array.from({ length: 6 }, (_, i) => ({
        id: `feed-${i}`,
        sourceId: 'source',
        sourceTitle: '友人日志',
        title: `外部动态${i}`,
        url: `https://example.org/${i}`,
        excerpt: '冻结的公开摘录',
        publishedAt: article.publishedAt,
      })),
      music: [
        {
          title: '测试音轨',
          artist: '合成',
          url: 'https://example.org/audio.mp3',
          cover: '',
        },
      ],
    };
    for (const name of ['paper', 'column', 'dream']) {
      const theme = inspectThemeDirectory(resolve(`themes/${name}`));
      fixture.theme = {
        id: theme.manifest.id,
        version: theme.manifest.version,
        packageDigest: theme.packageDigest,
        themeApiVersion: '1.0.0',
        settingsSchemaVersion: theme.manifest.settingsSchemaVersion,
        configRevision: 1,
        options: validateThemeOptions(
          theme.settingsSchema,
          name === 'dream'
            ? { banners: [{ title: '测试横幅', image: '', url: '/moments' }] }
            : {},
        ),
        runtimeDigest: 'b'.repeat(64),
      };
      const bundle = join(directory, 'bundle.json'),
        out = join(directory, name);
      await writeFile(bundle, JSON.stringify(fixture));
      await exec(process.execPath, ['scripts/build.mjs'], {
        cwd: resolve('apps/site'),
        env: {
          ...process.env,
          SEDGE_BUNDLE_PATH: bundle,
          SEDGE_THEME_DIR: theme.directory,
          SEDGE_OUTPUT_DIR: out,
        },
        maxBuffer: 8 * 1024 * 1024,
      });
      for (const path of [
        'links',
        'links/one',
        'moments',
        'moments/page/2',
        'photos',
        'photos/one',
        'friends',
        'friends/page/2',
        'journal',
        'journal/page/2',
        'out',
        'english',
        'categories/技术根',
        'categories/待写',
      ])
        await readFile(join(out, path, 'index.html'));
      const home = await readFile(join(out, 'index.html'), 'utf8');
      assert.doesNotMatch(home, /瞬间唯一词/);
      assert.match(home, /sdk-navigation/);
      assert.doesNotMatch(home, /<img[^>]*src="http:\/\/localhost:4321\/"/);
      assert.match(home, /data-sedge-persist="music"/);
      assert.match(home, /data-subscription/);
      assert.match(home, /确认后才接收文章更新/);
      const photos = await readFile(join(out, 'photos/index.html'), 'utf8');
      assert.match(
        photos,
        /<a[^>]*href="\/photos\/one"[^>]*aria-label="查看相册观察"/,
      );
      const page = await readFile(
        join(out, article.path, 'index.html'),
        'utf8',
      );
      assert.match(page, /合成作者/);
      assert.match(page, /公开摘要/);
      // 分享区默认给微信二维码，二维码由构建期生成、随页面一起发出。
      assert.match(page, /sdk-share-qr/);
      assert.match(page, /hreflang="en"/);
      const feed = await readFile(
        join(out, 'friends/page/2/index.html'),
        'utf8',
      );
      assert.match(feed, /外部动态5/);
      assert.doesNotMatch(feed, /外部动态0/);
      const container = await readFile(join(out, 'journal/index.html'), 'utf8');
      assert.match(container, /生活笔记/);
      assert.match(container, /瞬间唯一词/);
      const parentCategory = await readFile(
        join(out, 'categories/技术根/index.html'),
        'utf8',
      );
      assert.match(parentCategory, /English reading/);
      assert.ok(parentCategory.includes(article.title));
      const rss = await readFile(join(out, 'rss.xml'), 'utf8');
      assert.doesNotMatch(rss, /瞬间唯一词|好友灯塔|相册观察/);
      const sitemap = await readFile(join(out, 'sitemap.xml'), 'utf8');
      assert.match(sitemap, /journal\/page\/2/);
      assert.doesNotMatch(sitemap, />https?:[^<]*\/out</);
      const sw = await readFile(join(out, 'sw.js'), 'utf8');
      assert.match(sw, /extension-test-public/);
      assert.match(sw, /release-version.json/);
      assert.match(sw, /caches.delete\(CACHE\)/);
      assert.doesNotMatch(sw, /api\.example|visitor-token/);
      if (name === 'dream') await verifyServiceWorker(sw);
      assert.equal(
        JSON.parse(await readFile(join(out, 'manifest.webmanifest'), 'utf8'))
          .start_url,
        '/',
      );
      await readFile(join(out, 'pagefind/pagefind.js'));
    }
    fixture.preview = true;
    const previewInput = join(directory, 'preview.json'),
      previewOut = join(directory, 'preview');
    await writeFile(previewInput, JSON.stringify(fixture));
    await exec(process.execPath, ['scripts/build.mjs'], {
      cwd: resolve('apps/site'),
      env: {
        ...process.env,
        SEDGE_BUNDLE_PATH: previewInput,
        SEDGE_THEME_DIR: resolve('themes/dream'),
        SEDGE_OUTPUT_DIR: previewOut,
      },
      maxBuffer: 8 * 1024 * 1024,
    });
    await assert.rejects(readFile(join(previewOut, 'sw.js')), /ENOENT/);
    await assert.rejects(
      readFile(join(previewOut, 'manifest.webmanifest')),
      /ENOENT/,
    );
    assert.match(
      await readFile(join(previewOut, 'index.html'), 'utf8'),
      /data-sedge-preview="true"/,
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

async function verifyServiceWorker(source: string) {
  const handlers: Record<string, (event: any) => void> = {};
  const stored = new Map<string, Response>();
  let offline = true,
    version = 'extension-test-public',
    pageStatus = 200,
    deletions = 0;
  const cache = {
    match: async (request: any) => stored.get(request.url || request)?.clone(),
    put: async (request: any, response: Response) => {
      stored.set(request.url || request, response);
    },
    delete: async (request: any) => stored.delete(request.url || request),
    addAll: async () => {},
  };
  const url = 'https://blog.example/journal/';
  stored.set(url, new Response('旧公开副本'));
  stored.set('https://blog.example/', new Response('首页副本'));
  const categoryUrl = `https://blog.example/categories/${encodeURIComponent('技术根')}/`;
  stored.set(categoryUrl, new Response('分类副本'));
  runInNewContext(source, {
    URL,
    Response,
    Set,
    self: {
      location: { origin: 'https://blog.example' },
      addEventListener: (name: string, handler: any) => {
        handlers[name] = handler;
      },
      skipWaiting: async () => {},
      clients: { claim: async () => {} },
    },
    caches: {
      open: async () => cache,
      match: async (request: any) =>
        stored.get(request.url || request)?.clone(),
      keys: async () => ['sedge-public-extension-test-public'],
      delete: async () => {
        deletions++;
        stored.clear();
      },
    },
    fetch: async (input: any) => {
      if (offline) throw Error('offline');
      if (input === '/release-version.json')
        return new Response(
          JSON.stringify({ releaseId: version, preview: false }),
        );
      return new Response(pageStatus === 200 ? '当前公开内容' : '未找到', {
        status: pageStatus,
      });
    },
  });
  const request = async (path: string) => {
    let result: Promise<Response> | undefined;
    handlers.fetch({
      request: {
        method: 'GET',
        mode: 'navigate',
        url: 'https://blog.example' + path,
      },
      respondWith: (value: Promise<Response>) => {
        result = value;
      },
    });
    return result ? await result : undefined;
  };
  for (const path of ['/journal', '/journal/', '/journal/index.html'])
    assert.equal(await (await request(path))!.text(), '旧公开副本');
  for (const path of ['/', '/index.html'])
    assert.equal(await (await request(path))!.text(), '首页副本');
  for (const suffix of ['', '/', '/index.html'])
    assert.equal(
      await (await request(
        `/categories/${encodeURIComponent('技术根')}${suffix}`,
      ))!.text(),
      '分类副本',
    );
  assert.equal(await request('/favicon.svg/'), undefined);
  for (const path of [
    '/api/public/comments',
    '/admin',
    '/preview/private',
    '/journal/?token=secret',
  ])
    assert.equal(await request(path), undefined);
  offline = false;
  pageStatus = 200;
  assert.equal((await request('/journal'))!.status, 200);
  assert.equal(await stored.get(url)!.clone().text(), '当前公开内容');
  assert.equal(stored.has('https://blog.example/journal'), false);
  pageStatus = 404;
  assert.equal((await request('/journal/index.html'))!.status, 404);
  assert.equal(stored.has(url), false);
  stored.set(url, new Response('已撤回副本'));
  version = 'new-release';
  assert.equal((await request('/journal/'))!.status, 404);
  assert.ok(deletions > 0);
  assert.equal(stored.size, 0);
  offline = true;
  assert.equal((await request('/journal/'))!.status, 503);
}

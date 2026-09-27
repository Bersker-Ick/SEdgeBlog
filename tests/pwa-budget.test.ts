import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { runInNewContext } from 'node:vm';
// pwa.mjs is plain build-time JavaScript; keep the import indirect like
// tests/frontend-review.test.ts so the checked-in tsconfig stays untouched.
const pwaModule = '../apps/site/scripts/pwa.mjs';
const {
  PRECACHE_BUDGET,
  PRECACHE_RULES,
  classify,
  writePwa,
}: {
  PRECACHE_BUDGET: Record<string, number>;
  PRECACHE_RULES: {
    id: string;
    class: string;
    reason: string;
    critical?: boolean;
  }[];
  classify: (
    path: string,
    bytes: number,
    budget?: Record<string, number>,
  ) => { id: string; class: string; reason: string; critical: boolean };
  writePwa: (
    outDir: string,
    bundle: unknown,
    options?: { budget?: Record<string, number> },
  ) => Promise<void>;
} = await import(pwaModule);

const bundle = {
  releaseId: 'budget-release',
  settings: {
    title: '预算测试',
    accent: '#123456',
    enhancements: { pwa: true },
  },
};

const MEDIA_BYTES = 1200 * 1024;

// A synthetic output tree shaped like a real build: a small renderable shell,
// one heavy media payload, and one optional script that the host will 404.
async function fixture() {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-pwa-budget-'));
  await mkdir(join(directory, '_astro'), { recursive: true });
  await mkdir(join(directory, '_media'), { recursive: true });
  await mkdir(join(directory, 'article/hello'), { recursive: true });
  await mkdir(join(directory, 'index/page/2'), { recursive: true });
  await mkdir(join(directory, 'pagefind'), { recursive: true });
  await mkdir(join(directory, 'api/private'), { recursive: true });
  await writeFile(
    join(directory, 'index.html'),
    '<!doctype html><title>首页</title>',
  );
  await writeFile(
    join(directory, 'favicon.svg'),
    '<svg xmlns="http://www.w3.org/2000/svg"/>',
  );
  await writeFile(join(directory, '_astro/page-model.css'), 'body{margin:0}');
  await writeFile(
    join(directory, '_astro/optional-extra.js'),
    'export const t=1;',
  );
  await writeFile(
    join(directory, 'article/hello/index.html'),
    '<!doctype html><title>文章</title>',
  );
  await writeFile(
    join(directory, 'index/page/2/index.html'),
    '<!doctype html><title>第二页</title>',
  );
  await writeFile(
    join(directory, '_media/clip.mp4'),
    Buffer.alloc(MEDIA_BYTES, 7),
  );
  await writeFile(join(directory, 'rss.xml'), '<rss/>');
  await writeFile(join(directory, 'sitemap.xml'), '<urlset/>');
  await writeFile(join(directory, 'pagefind/pagefind.js'), 'export const p=1;');
  await writeFile(
    join(directory, '404.html'),
    '<!doctype html><title>404</title>',
  );
  await writeFile(
    join(directory, 'release-version.json'),
    '{"releaseId":"budget-release"}',
  );
  await writeFile(join(directory, 'api/private/notes.json'), '{}');
  return directory;
}

interface Harness {
  handlers: Record<string, (event: any) => void>;
  stored: Map<string, Response>;
  warnings: string[];
  missing: (path: string) => void;
  install: () => Promise<unknown>;
  get: (path: string) => Promise<string | undefined>;
  urls: () => string[];
}

async function loadWorker(directory: string, missing: string[] = []) {
  const source = await readFile(join(directory, 'sw.js'), 'utf8');
  const handlers: Record<string, (event: any) => void> = {};
  const stored = new Map<string, Response>();
  const warnings: string[] = [];
  const unavailable = new Set(missing);
  const key = (request: any) =>
    typeof request === 'string' ? request : request.url;
  const cache = {
    match: async (request: any) => stored.get(key(request))?.clone(),
    put: async (request: any, response: Response) => {
      stored.set(key(request), response);
    },
    delete: async (request: any) => stored.delete(key(request)),
    keys: async () =>
      [...stored.keys()].map((url) => ({ url })) as unknown as Request[],
  };
  runInNewContext(source, {
    URL,
    Response,
    console: { warn: (...args: unknown[]) => warnings.push(args.join(' ')) },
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
      keys: async () => ['sedge-public-budget-release'],
      delete: async () => {
        stored.clear();
        return true;
      },
    },
    fetch: async (input: any) => {
      const url = typeof input === 'string' ? input : input.url;
      const path = new URL(url, 'https://blog.example').pathname;
      if (unavailable.has(path))
        return new Response('missing', { status: 404 });
      if (path === '/release-version.json')
        return new Response(
          JSON.stringify({ releaseId: 'budget-release', preview: false }),
        );
      return new Response('网络正文', { status: 200 });
    },
  });
  const install = () => {
    let result: Promise<unknown> | undefined;
    handlers.install!({
      waitUntil: (promise: Promise<unknown>) => (result = promise),
    });
    assert.ok(result, 'install 必须通过 waitUntil 交接 promise');
    return result!;
  };
  const harness: Harness = {
    handlers,
    stored,
    warnings,
    missing: (path: string) => unavailable.add(path),
    install,
    get: async (path: string) => {
      const response = stored.get('https://blog.example' + path);
      return response ? await response.text() : undefined;
    },
    urls: () => [...stored.keys()],
  };
  return harness;
}

test('预缓存只包含应用外壳，文章页与媒体一律按需加载', async () => {
  const directory = await fixture();
  try {
    await writePwa(directory, bundle);
    const report = JSON.parse(
      await readFile(join(directory, 'pwa-precache.json'), 'utf8'),
    );
    const shell = report.shell.urls as string[];
    assert.deepEqual(shell.sort(), [
      '/',
      '/_astro/optional-extra.js',
      '/_astro/page-model.css',
      '/favicon.svg',
      '/manifest.webmanifest',
    ]);
    assert.deepEqual(report.critical, [
      '/_astro/page-model.css',
      '/favicon.svg',
      '/',
      '/manifest.webmanifest',
    ]);
    assert.equal(report.shell.count, 5);
    assert.ok(
      report.shell.totalBytes < MEDIA_BYTES,
      '外壳必须明显小于单个媒体文件',
    );
    assert.ok(report.shell.totalBytes <= report.budget.maxTotalBytes);
    assert.deepEqual(report.onDemand.reasons, {
      'content-page': 2,
      media: 1,
      'feed-or-index': 2,
      'search-index': 1,
    });
    for (const url of [
      '/article/hello/',
      '/index/page/2/',
      '/_media/clip.mp4',
      '/rss.xml',
      '/sitemap.xml',
      '/pagefind/pagefind.js',
    ])
      assert.ok(!shell.includes(url), `${url} 不应进入预缓存`);
    assert.equal(report.excluded.reasons['private-path'], 1);
    assert.equal(report.excluded.reasons['release-probe'], 1);
    assert.equal(report.excluded.reasons['error-page'], 1);
    const source = await readFile(join(directory, 'sw.js'), 'utf8');
    const generated = JSON.parse(
      source.match(/const SHELL=(\[.*?\]);/s)![1]!,
    ) as string[];
    assert.deepEqual(generated.sort(), shell.sort());
    assert.ok(
      !source.includes('cache.addAll('),
      '不得再使用全有或全无的 addAll',
    );
    assert.match(source, /caches\.delete\(CACHE\)/);
    assert.match(source, /\(api\|admin\|preview\|_preview\)/);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('分类规则显式声明：超大负载即使无扩展名也不进入外壳', () => {
  assert.equal(
    classify('/blob', PRECACHE_BUDGET.onDemandMaxFileBytes, PRECACHE_BUDGET)
      .reason,
    'oversize',
  );
  assert.equal(
    classify('/blob', PRECACHE_BUDGET.onDemandMaxFileBytes - 1, PRECACHE_BUDGET)
      .reason,
    'unclassified',
  );
  assert.equal(classify('/_astro/a.css', 1024, PRECACHE_BUDGET).class, 'shell');
  assert.equal(
    classify('/_astro/a.js', 1024, PRECACHE_BUDGET).critical,
    false,
    '脚本条目是可选的',
  );
  assert.equal(PRECACHE_RULES[0]!.id, 'private');
  assert.equal(classify('/api/x', 1, PRECACHE_BUDGET).class, 'excluded');
  assert.equal(classify('/404.html', 1, PRECACHE_BUDGET).class, 'excluded');
  assert.equal(
    classify('/release-version.json', 1, PRECACHE_BUDGET).class,
    'excluded',
  );
});

test('外壳超出总量或单文件预算时构建失败并点名文件', async () => {
  const directory = await fixture();
  try {
    await assert.rejects(
      writePwa(directory, bundle, { budget: { maxTotalBytes: 64 } }),
      /PWA 预缓存总量超限[\s\S]*page-model\.css/,
    );
    await assert.rejects(
      writePwa(directory, bundle, { budget: { maxFileBytes: 12 } }),
      /PWA 预缓存单文件预算超限[\s\S]*page-model\.css/,
    );
    // A failed budget must not leave a half-written service worker behind.
    await assert.rejects(readFile(join(directory, 'sw.js')), /ENOENT/);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('可选预缓存条目返回 404 时离线外壳仍然安装完成', async () => {
  const directory = await fixture();
  try {
    await writePwa(directory, bundle);
    const worker = await loadWorker(directory, ['/_astro/optional-extra.js']);
    await worker.install();
    assert.equal(await worker.get('/'), '网络正文');
    assert.equal(await worker.get('/_astro/page-model.css'), '网络正文');
    assert.equal(await worker.get('/_astro/optional-extra.js'), undefined);
    assert.equal(worker.warnings.length, 1);
    assert.match(worker.warnings[0]!, /optional-extra\.js/);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('关键外壳条目缺失时安装失败，不会静默降级', async () => {
  const directory = await fixture();
  try {
    await writePwa(directory, bundle);
    const worker = await loadWorker(directory, ['/_astro/page-model.css']);
    await assert.rejects(worker.install(), /HTTP 404/);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('按需内容进入有上限的运行时缓存，外壳条目不会被淘汰', async () => {
  const directory = await fixture();
  try {
    // 5 precached shell entries plus room for exactly two on-demand pages.
    await writePwa(directory, bundle, { budget: { runtimeMaxEntries: 7 } });
    const worker = await loadWorker(directory);
    await worker.install();
    const visit = async (path: string) => {
      let result: Promise<Response> | undefined;
      worker.handlers.fetch!({
        request: {
          method: 'GET',
          mode: 'navigate',
          url: 'https://blog.example' + path,
        },
        respondWith: (value: Promise<Response>) => {
          result = value;
        },
      });
      assert.ok(result, `${path} 应被服务 Worker 接管`);
      return result!;
    };
    for (const path of ['/article/hello/', '/index/page/2/']) await visit(path);
    assert.ok(worker.urls().includes('https://blog.example/article/hello/'));
    assert.ok(worker.urls().includes('https://blog.example/index/page/2/'));
    for (const path of ['/_media/clip.mp4', '/rss.xml', '/sitemap.xml'])
      await visit(path);
    const remaining = worker.urls();
    assert.ok(
      remaining.length <= 7,
      `运行时缓存必须收敛到上限，实际 ${remaining.length}`,
    );
    assert.ok(remaining.includes('https://blog.example/'), '首页必须保留');
    assert.ok(remaining.includes('https://blog.example/_astro/page-model.css'));
    assert.ok(
      !remaining.includes('https://blog.example/article/hello/'),
      '最旧的按需条目应被淘汰',
    );
    assert.ok(remaining.includes('https://blog.example/sitemap.xml'));
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

// The manifest link and the worker registration in Layout.astro and
// navigation.ts are only correct when writePwa actually ran. The publish gate
// in packages/theme-tools is what turns a missed generation into a build
// failure instead of a silent 404 on a live site.
test('PWA 产物缺失时发布校验失败，生成齐备与预览构建都通过', async () => {
  const { validateArtifactFiles } =
    await import('../packages/theme-tools/src/build.ts');
  const bundle = JSON.parse(
    await readFile(
      new URL('./fixtures/content/bundle.json', import.meta.url),
      'utf8',
    ),
  );
  bundle.contents = [];
  bundle.redirects = [];
  bundle.settings.enhancements = { pwa: true };
  const html =
    '<!doctype html><html><head><title>页面</title></head><body><main>正文</main></body></html>';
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
      'rss.xml',
      'sitemap.xml',
      'robots.txt',
      'pagefind/pagefind.js',
    ].map((name) => [
      name,
      Buffer.from(name.endsWith('.html') ? html : 'test'),
    ]),
  );
  for (const name of ['manifest.webmanifest', 'sw.js', 'release-version.json'])
    files.set(name, Buffer.from('{}'));
  assert.doesNotThrow(() => validateArtifactFiles(files, bundle));
  for (const name of [
    'manifest.webmanifest',
    'sw.js',
    'release-version.json',
  ]) {
    const missing = new Map(files);
    missing.delete(name);
    assert.throws(
      () => validateArtifactFiles(missing, bundle),
      (error: { code?: string; message?: string }) =>
        error.code === 'THEME_OUTPUT_REQUIRED' &&
        /离线访问资源/.test(error.message ?? ''),
      `缺少 ${name} 必须阻止发布`,
    );
  }
  // A preview build never emits the offline assets, and Layout.astro omits the
  // manifest link there, so the gate must not demand them.
  const preview = { ...bundle, preview: true };
  const previewFiles = new Map(files);
  for (const name of ['manifest.webmanifest', 'sw.js', 'release-version.json'])
    previewFiles.delete(name);
  assert.doesNotThrow(() => validateArtifactFiles(previewFiles, preview));
});

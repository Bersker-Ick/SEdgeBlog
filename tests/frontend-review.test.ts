import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile, mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { runInNewContext } from 'node:vm';
import { Window } from 'happy-dom';
import ts from 'typescript';
const pwaModule = '../apps/site/scripts/pwa.mjs';
const { writePwa } = await import(pwaModule);

const compile = (source: string) =>
  ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2023,
    },
  }).outputText;

async function navigationFixture(responseUrl: string, head = '') {
  const win = new Window({ url: 'https://blog.example/start' });
  const calls = { assigned: [] as string[], mounted: 0 };
  win.document.documentElement.dataset.sedgeRelease = 'review-release';
  win.document.documentElement.dataset.sedgePreview = 'false';
  win.document.body.innerHTML =
    '<div data-sedge-page><main>原正文</main></div>';
  const exported: any = {};
  runInNewContext(
    compile(
      (await readFile('packages/theme-sdk/src/scripts/navigation.ts', 'utf8')) +
        '\nexports.navigate = navigate;',
    ),
    {
      exports: exported,
      require: () => ({
        unmountPage: () => {},
        mountPage: () => calls.mounted++,
      }),
      window: win,
      document: win.document,
      location: {
        get href() {
          return win.location.href;
        },
        get origin() {
          return win.location.origin;
        },
        assign: (url: string) => calls.assigned.push(url),
      },
      history: win.history,
      navigator: {},
      scrollX: 0,
      scrollY: 0,
      URL,
      crypto,
      CustomEvent: win.CustomEvent,
      DOMParser: win.DOMParser,
      AbortController: win.AbortController,
      fetch: async () => ({
        ok: true,
        url: responseUrl,
        headers: { get: () => 'text/html' },
        text: async () =>
          `<html data-sedge-release="review-release" data-sedge-preview="false"><head>${head}</head><body><div data-sedge-page><main><h1 id="section">最终正文</h1><a href="relative">正文链接</a></main></div></body></html>`,
      }),
    },
  );
  return {
    win,
    calls,
    navigate: exported.navigate,
    close: () => win.happyDOM.close(),
  };
}

test('局部导航的 HTTP 重定向使用最终路径并保留章节片段', async () => {
  const h = await navigationFixture('https://blog.example/articles/current/');
  try {
    await h.navigate(new URL('https://blog.example/old#section'));
    assert.equal(h.calls.assigned.length, 0);
    assert.equal(h.calls.mounted, 1);
    assert.equal(
      h.win.location.href,
      'https://blog.example/articles/current/#section',
    );
    assert.equal(
      h.win.document.querySelector('a')!.href,
      'https://blog.example/articles/current/relative',
    );
  } finally {
    await h.close();
  }
});

test('局部导航遇到静态 meta refresh 使用浏览器完整导航并保留现有正文', async () => {
  const h = await navigationFixture(
    'https://blog.example/index',
    '<meta http-equiv="refresh" content="0;url=/">',
  );
  try {
    await h.navigate(new URL('https://blog.example/index'));
    assert.deepEqual(h.calls.assigned, ['https://blog.example/index']);
    assert.equal(h.calls.mounted, 0);
    assert.equal(h.win.document.querySelector('main')!.textContent, '原正文');
  } finally {
    await h.close();
  }
});

test('后退经过 HTTP 重定向只替换当前历史项', async () => {
  const h = await navigationFixture('https://blog.example/current/');
  try {
    const length = h.win.history.length;
    await h.navigate(new URL('https://blog.example/old'), true, [0, 120]);
    assert.equal(h.win.location.pathname, '/current/');
    assert.equal(h.win.history.length, length);
    assert.equal(h.calls.mounted, 1);
  } finally {
    await h.close();
  }
});

test('离线缓存配额或权限失败不会替换成功的网络正文，离线仍明确提示恢复网络', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-pwa-review-'));
  try {
    await mkdir(join(directory, 'article'));
    await writeFile(join(directory, 'article/index.html'), '正文');
    await writePwa(directory, {
      releaseId: 'review-release',
      settings: {
        title: '测试',
        accent: '#123456',
        enhancements: { pwa: true },
      },
    });
    const handlers: Record<string, (event: any) => void> = {};
    let online = true,
      storageAvailable = true,
      networkStatus = 200;
    runInNewContext(await readFile(join(directory, 'sw.js'), 'utf8'), {
      URL,
      Response,
      self: {
        location: { origin: 'https://blog.example' },
        addEventListener: (name: string, handler: any) => {
          handlers[name] = handler;
        },
      },
      caches: {
        open: async () => {
          if (!storageAvailable) throw new Error('SecurityError');
          return {
            put: async () => {
              throw new Error('QuotaExceededError');
            },
            delete: async () => {
              throw new Error('SecurityError');
            },
            match: async () => new Response('旧缓存正文'),
          };
        },
      },
      fetch: async (request: any) => {
        if (!online) throw new Error('Offline');
        return new Response('最新网络正文', { status: networkStatus });
      },
    });
    const request = async () => {
      let result!: Promise<Response>;
      handlers.fetch!({
        request: {
          method: 'GET',
          mode: 'same-origin',
          url: 'https://blog.example/article/',
        },
        respondWith: (value: Promise<Response>) => {
          result = value;
        },
      });
      return result;
    };
    assert.equal(await (await request()).text(), '最新网络正文');
    storageAvailable = false;
    assert.equal(await (await request()).text(), '最新网络正文');
    networkStatus = 404;
    assert.equal((await request()).status, 404);
    online = false;
    const unavailable = await request();
    assert.equal(unavailable.status, 503);
    assert.match(await unavailable.text(), /恢复网络/);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('RSS 使用站点语言设置并保持旧配置默认中文', async () => {
  const settings: any = {
    title: '博客',
    siteUrl: 'https://blog.example',
    description: '',
    locale: 'en',
  };
  const exported: any = {};
  runInNewContext(
    compile(await readFile('apps/site/src/pages/rss.xml.ts', 'utf8')),
    {
      exports: exported,
      require: () => ({
        bundle: { settings },
        posts: [],
        xml: (s: string) => s,
      }),
      Response,
    },
  );
  assert.match(await exported.GET().text(), /<language>en<\/language>/);
  delete settings.locale;
  assert.match(await exported.GET().text(), /<language>zh-CN<\/language>/);
});

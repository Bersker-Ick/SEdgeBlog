import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { randomUUID } from 'node:crypto';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { insertAtCursor } from '../packages/theme-sdk/src/emoji.ts';
import { openDb } from '../apps/server/src/db.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import { createApp } from '../apps/server/src/app.ts';

// A deliberately small DOM adapter drives the browser controller against the real
// in-process Hono API and SQLite database. It does not stand in for visual/browser QA.
class Element {
  [key: string]: any;
  dataset: Record<string, string> = {};
  children: Element[] = [];
  attributes = new Map<string, string>();
  queries = new Map<string, Element>();
  listeners = new Map<string, ((event: any) => unknown)[]>();
  textContent = '';
  value = '';
  disabled = false;
  hidden = false;
  readOnly = false;
  querySelector(selector: string) {
    return this.queries.get(selector) ?? null;
  }
  querySelectorAll(_selector: string) {
    return [] as Element[];
  }
  addEventListener(name: string, listener: (event: any) => unknown) {
    this.listeners.set(name, [...(this.listeners.get(name) ?? []), listener]);
  }
  async fire(name: string) {
    for (const listener of this.listeners.get(name) ?? [])
      await listener({ preventDefault() {}, target: this });
  }
  append(...children: Element[]) {
    this.children.push(...children);
  }
  replaceChildren(...children: Element[]) {
    this.children = children;
  }
  after(_child: Element) {}
  remove() {}
  focus() {}
  setAttribute(name: string, value: string) {
    this.attributes.set(name, value);
  }
}
class Form extends Element {
  fields = new Map<string, Element>();
  elements = { namedItem: (name: string) => this.fields.get(name) };
  constructor() {
    super();
    for (const [name, value] of Object.entries({
      name: '合成读者',
      email: 'reader@example.invalid',
      website: '',
      body: '独立组件提交的合成留言',
      parentId: '',
      honeypot: '',
    })) {
      const field = new Element();
      field.value = value;
      this.fields.set(name, field);
    }
    const submit = new Element();
    submit.disabled = true;
    this.queries.set('[type=submit]', submit);
    this.queries.set('[data-cancel-reply]', new Element());
    this.queries.set('textarea', this.fields.get('body')!);
    const label = new Element();
    label.hidden = true;
    label.queries.set('span', new Element());
    this.queries.set('[data-reply-label]', label);
  }
  override querySelectorAll(_selector: string) {
    return [...this.fields.values()];
  }
}
function controls(
  kind: 'likes' | 'comments',
  subject: string,
  preview = false,
) {
  const root = new Element();
  root.dataset = {
    api: 'http://sdk.example.test',
    subject,
    readOnly: String(preview),
  };
  root.queries.set('[data-connection]', new Element());
  root.queries.set('[data-reconnect]', new Element());
  if (kind === 'likes') {
    const button = new Element();
    button.disabled = true;
    root.queries.set('[data-like]', button);
    root.queries.set('[data-likes]', new Element());
    root.queries.set('[data-views]', new Element());
  } else {
    root.queries.set('[data-comment-form]', new Form());
    root.queries.set('[data-comment-list]', new Element());
    root.queries.set('[data-more]', new Element());
    root.queries.set('[data-comment-count]', new Element());
    root.queries.set('[data-submit-status]', new Element());
  }
  return root;
}
async function controller(
  storage: Map<string, string>,
  fetcher: typeof fetch,
  denyStorage = false,
  lifecycle?: { roots: Element[]; listeners: Map<string, () => void> },
) {
  const source = await readFile(
    resolve('packages/theme-sdk/src/scripts/interactions.ts'),
    'utf8',
  );
  const code = ts.transpile(source, {
    target: ts.ScriptTarget.ES2023,
    module: ts.ModuleKind.CommonJS,
  });
  return runInNewContext(code + '\ninitialize;', {
    exports: {},
    // 转译成 CommonJS 后，脚本会 require 纯函数依赖；只放行已知模块。
    require: (id: string) => {
      if (id === '../emoji') return { insertAtCursor };
      throw Error(`unexpected require: ${id}`);
    },
    document: {
      querySelectorAll() {
        return lifecycle?.roots ?? [];
      },
      addEventListener(name: string, listener: () => void) {
        lifecycle?.listeners.set(name, listener);
      },
      createElement() {
        return new Element();
      },
    },
    localStorage: {
      get length() {
        return storage.size;
      },
      key(index: number) {
        return [...storage.keys()][index] ?? null;
      },
      getItem(key: string) {
        return storage.get(key) ?? null;
      },
      setItem(key: string, value: string) {
        if (denyStorage) throw Error('Storage denied');
        storage.set(key, value);
      },
      removeItem(key: string) {
        storage.delete(key);
      },
    },
    fetch: fetcher,
    AbortSignal,
    crypto: { randomUUID },
    location: { reload() {} },
    FormData: class {
      constructor(private form: Form) {}
      get(name: string) {
        return this.form.fields.get(name)?.value;
      }
    },
  }) as (root: Element) => Promise<void>;
}
async function fixture() {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-sdk-'));
  const previous = process.env.SEDGE_DATA_DIR;
  process.env.SEDGE_DATA_DIR = directory;
  const db = openDb(join(directory, 'blog.sqlite'));
  const post = saveContent(db, {
    title: 'SDK 验收文章',
    path: '/articles/sdk',
    body: '仅供测试',
  });
  queueRelease(db, [{ id: post.id, revision: 1 }], []);
  const app = createApp(db),
    requests: {
      url: string;
      method: string;
      body?: string;
      visitor?: string;
    }[] = [];
  const fetcher = (async (url: string | URL | Request, init?: RequestInit) => {
    const headers = new Headers(init?.headers),
      value = String(url);
    requests.push({
      url: value,
      method: init?.method ?? 'GET',
      ...(typeof init?.body === 'string' ? { body: init.body } : {}),
      visitor: headers.get('X-Visitor-Token') ?? undefined,
    });
    return app.request(value, init);
  }) as typeof fetch;
  return {
    db,
    post,
    fetcher,
    requests,
    async close() {
      db.close();
      if (previous === undefined) delete process.env.SEDGE_DATA_DIR;
      else process.env.SEDGE_DATA_DIR = previous;
      await rm(directory, { recursive: true, force: true });
    },
  };
}
const settle = () => new Promise<void>((done) => setImmediate(done));

test('SDK：过期访客并发初始化只重建一次身份，并继续正常互动', async () => {
  const f = await fixture();
  try {
    const storage = new Map<string, string>();
    await (
      await controller(storage, f.fetcher)
    )(controls('likes', f.post.id));
    await settle();
    const oldToken = storage.get('sedge-visitor:http://sdk.example.test');
    const otherApiPending = `sedge:http://sdk.example.test:8443:${f.post.id}:pending`;
    storage.set(
      otherApiPending,
      JSON.stringify({ operationId: randomUUID(), body: '其他来源的未知提交' }),
    );
    f.db.prepare("UPDATE visitors SET expires_at='2000-01-01T00:00:00Z'").run();
    const initialize = await controller(storage, f.fetcher),
      likes = controls('likes', f.post.id),
      comments = controls('comments', f.post.id);
    await Promise.all([initialize(likes), initialize(comments)]);
    await settle();
    assert.notEqual(
      storage.get('sedge-visitor:http://sdk.example.test'),
      oldToken,
    );
    assert.equal(storage.has(`${otherApiPending}:visitor`), false);
    assert.equal(
      f.requests.filter((r) => r.url.endsWith('/visitor')).length,
      2,
    );
    await comments.querySelector('[data-comment-form]')!.fire('submit');
    assert.equal(
      (f.db.prepare('SELECT COUNT(*) n FROM comments').get() as any).n,
      1,
    );
  } finally {
    await f.close();
  }
});

test('SDK：其他文章更新身份前绑定旧版未知留言和喜欢，刷新重试不能换身份重发', async () => {
  const f = await fixture();
  try {
    const storage = new Map<string, string>(),
      original = controls('comments', f.post.id);
    const unreliable = (async (url: any, init: any) => {
      const response = await f.fetcher(url, init);
      if (String(url).endsWith('/comments') && init?.method === 'POST')
        throw Error('lost response');
      return response;
    }) as typeof fetch;
    await (
      await controller(storage, unreliable)
    )(original);
    await settle();
    await original.querySelector('[data-comment-form]')!.fire('submit');
    const prefix = `sedge:http://sdk.example.test:${f.post.id}`;
    storage.delete(`${prefix}:pending:visitor`); // Simulate a pending record from an older SDK.
    const token = storage.get('sedge-visitor:http://sdk.example.test');
    storage.set(
      `${prefix}:like`,
      JSON.stringify({ operationId: randomUUID(), liked: true, sequence: 1 }),
    );
    f.db.prepare("UPDATE visitors SET expires_at='2000-01-01T00:00:00Z'").run();
    const other = saveContent(f.db, {
      title: '其他文章',
      path: '/other-sdk',
      body: '正文',
    });
    queueRelease(f.db, [{ id: other.id, revision: 1 }], []);
    await (
      await controller(storage, f.fetcher)
    )(controls('likes', other.id));
    await settle();
    assert.equal(storage.get(`${prefix}:pending:visitor`), token);
    assert.equal(storage.get(`${prefix}:like:visitor`), token);
    const reloaded = controls('comments', f.post.id),
      likes = controls('likes', f.post.id),
      initialize = await controller(storage, f.fetcher);
    await Promise.all([initialize(reloaded), initialize(likes)]);
    await reloaded.querySelector('[data-comment-form]')!.fire('submit');
    await likes.querySelector('[data-like]')!.fire('click');
    assert.equal(
      (f.db.prepare('SELECT COUNT(*) n FROM comments').get() as any).n,
      1,
    );
    assert.equal(
      (f.db.prepare('SELECT COUNT(*) n FROM reactions').get() as any).n,
      0,
    );
    assert.equal(
      f.requests.filter(
        (r) => r.url.endsWith('/comments') && r.method === 'POST',
      ).length,
      1,
    );
    assert.match(
      reloaded.querySelector('[data-submit-status]')!.textContent,
      /原发送身份已失效/,
    );
    assert.ok(storage.has(`${prefix}:pending`));
    assert.ok(storage.has(`${prefix}:like`));
    assert.equal(
      reloaded.querySelector('[data-comment-form]')!.fields.get('body').value,
      '独立组件提交的合成留言',
    );
  } finally {
    await f.close();
  }
});

test('SDK：页面保持打开期间身份过期，首次新留言和喜欢先安全更新身份', async () => {
  const f = await fixture();
  try {
    const storage = new Map<string, string>(),
      initialize = await controller(storage, f.fetcher),
      comments = controls('comments', f.post.id),
      likes = controls('likes', f.post.id);
    await Promise.all([initialize(comments), initialize(likes)]);
    await settle();
    f.db.prepare("UPDATE visitors SET expires_at='2000-01-01T00:00:00Z'").run();
    await comments.querySelector('[data-comment-form]')!.fire('submit');
    f.db.prepare("UPDATE visitors SET expires_at='2000-01-01T00:00:00Z'").run();
    await likes.querySelector('[data-like]')!.fire('click');
    assert.equal(
      (f.db.prepare('SELECT COUNT(*) n FROM comments').get() as any).n,
      1,
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT COUNT(*) n FROM reactions WHERE liked=1')
          .get() as any
      ).n,
      1,
    );
    assert.equal(
      [...storage.keys()].filter((key) => /:(pending|like)$/.test(key)).length,
      0,
    );
  } finally {
    await f.close();
  }
});

test('SDK：旧未知发送缺少原token时不能绑定新创建的身份', async () => {
  const f = await fixture();
  try {
    const prefix = `sedge:http://sdk.example.test:${f.post.id}`,
      storage = new Map<string, string>([
        [
          `${prefix}:pending`,
          JSON.stringify({
            operationId: randomUUID(),
            name: '读者',
            email: '',
            website: '',
            body: '必须保留的未知留言',
            parentId: null,
            honeypot: '',
          }),
        ],
      ]),
      root = controls('comments', f.post.id);
    // Visiting a different article first must also protect this legacy record.
    const other = saveContent(f.db, {
      title: '另一文章',
      path: '/missing-token-other',
      body: '正文',
    });
    queueRelease(f.db, [{ id: other.id, revision: 1 }], []);
    await (
      await controller(storage, f.fetcher)
    )(controls('likes', other.id));
    await (
      await controller(storage, f.fetcher)
    )(root);
    await root.querySelector('[data-comment-form]')!.fire('submit');
    assert.equal(
      (f.db.prepare('SELECT COUNT(*) n FROM comments').get() as any).n,
      0,
    );
    assert.ok(storage.has(`${prefix}:pending`));
    assert.match(
      root.querySelector('[data-submit-status]')!.textContent,
      /原发送身份已失效/,
    );
  } finally {
    await f.close();
  }
});

test('SDK：独立 Likes 与 Comments 并发初始化共享单个访客，均可真实提交', async () => {
  const f = await fixture();
  try {
    const storage = new Map<string, string>(),
      initialize = await controller(storage, f.fetcher);
    const likes = controls('likes', f.post.id),
      comments = controls('comments', f.post.id);
    await Promise.all([initialize(likes), initialize(comments)]);
    await settle();
    assert.equal(
      f.requests.filter((request) => request.url.endsWith('/visitor')).length,
      1,
    );
    assert.equal(
      f.requests.filter((request) => request.url.endsWith('/view')).length,
      1,
    );
    assert.equal(likes.querySelector('[data-like]')!.disabled, false);
    await likes.querySelector('[data-like]')!.fire('click');
    const form = comments.querySelector('[data-comment-form]')!;
    assert.equal(form.querySelector('[type=submit]')!.disabled, false);
    await form.fire('submit');
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM reactions WHERE liked=1')
          .get() as { n: number }
      ).n,
      1,
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM comments').get() as { n: number })
        .n,
      1,
    );
    assert.equal(
      new Set(
        f.requests
          .filter((request) => request.visitor)
          .map((request) => request.visitor),
      ).size,
      1,
    );
    assert.equal(likes.querySelector('[data-likes]')!.textContent, '1');
    assert.match(
      comments.querySelector('[data-submit-status]')!.textContent,
      /留言已收到/,
    );
  } finally {
    await f.close();
  }
});

test('SDK：Comments 单独使用时可提交；丢失响应并刷新后查询原回执，不创建访客或重复留言', async () => {
  const f = await fixture();
  try {
    let loseResponse = true;
    const unreliable = (async (
      url: string | URL | Request,
      init?: RequestInit,
    ) => {
      const response = await f.fetcher(url, init);
      if (
        loseResponse &&
        String(url).endsWith('/comments') &&
        init?.method === 'POST'
      ) {
        loseResponse = false;
        throw new TypeError('Synthetic lost response');
      }
      return response;
    }) as typeof fetch;
    const storage = new Map<string, string>(),
      first = controls('comments', f.post.id);
    await (
      await controller(storage, unreliable)
    )(first);
    await settle();
    await first.querySelector('[data-comment-form]')!.fire('submit');
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM comments').get() as { n: number })
        .n,
      1,
    );
    assert.match(
      first.querySelector('[data-submit-status]')!.textContent,
      /尚未确认发送结果/,
    );
    assert.ok([...storage.keys()].some((key) => key.endsWith(':pending')));
    const reloaded = controls('comments', f.post.id);
    await (
      await controller(storage, unreliable)
    )(reloaded);
    await settle();
    assert.equal(
      reloaded.querySelector('[data-comment-form]')!.fields.get('body')
        .readOnly,
      true,
    );
    await reloaded.querySelector('[data-comment-form]')!.fire('submit');
    assert.equal(
      f.requests.filter((request) => request.url.endsWith('/visitor')).length,
      1,
    );
    assert.equal(
      f.requests.filter(
        (request) =>
          request.url.endsWith('/comments') && request.method === 'POST',
      ).length,
      1,
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM comments').get() as { n: number })
        .n,
      1,
    );
    assert.ok(![...storage.keys()].some((key) => key.endsWith(':pending')));
    assert.match(
      reloaded.querySelector('[data-submit-status]')!.textContent,
      /留言已收到/,
    );
  } finally {
    await f.close();
  }
});

test('SDK：LikeButton 单独使用时重试原操作，丢失响应后不会反转已经保存的喜欢', async () => {
  const f = await fixture();
  try {
    let loseResponse = true;
    const unreliable = (async (
      url: string | URL | Request,
      init?: RequestInit,
    ) => {
      const response = await f.fetcher(url, init);
      if (
        loseResponse &&
        String(url).endsWith('/like') &&
        init?.method === 'PUT'
      ) {
        loseResponse = false;
        throw new TypeError('Synthetic lost response');
      }
      return response;
    }) as typeof fetch;
    const storage = new Map<string, string>(),
      first = controls('likes', f.post.id);
    await (
      await controller(storage, unreliable)
    )(first);
    await settle();
    await first.querySelector('[data-like]')!.fire('click');
    assert.match(
      first.querySelector('[data-connection]')!.textContent,
      /状态尚未确认/,
    );
    const reloaded = controls('likes', f.post.id);
    await (
      await controller(storage, unreliable)
    )(reloaded);
    await settle();
    await reloaded.querySelector('[data-like]')!.fire('click');
    const requests = f.requests.filter((request) =>
      request.url.endsWith('/like'),
    );
    assert.equal(requests.length, 2);
    assert.equal(requests[0].body, requests[1].body);
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM reactions WHERE liked=1')
          .get() as { n: number }
      ).n,
      1,
    );
    assert.equal(
      reloaded.querySelector('[data-like]')!.attributes.get('aria-pressed'),
      'true',
    );
    assert.equal(
      f.requests.filter((request) => request.url.endsWith('/comments')).length,
      0,
    );
  } finally {
    await f.close();
  }
});

test('SDK：访客身份无法持久化时，独立组件均不发送喜欢、浏览或留言写入', async () => {
  const f = await fixture();
  try {
    const storage = new Map<string, string>(),
      initialize = await controller(storage, f.fetcher, true);
    const likes = controls('likes', f.post.id),
      comments = controls('comments', f.post.id);
    await Promise.all([initialize(likes), initialize(comments)]);
    await settle();
    assert.equal(likes.querySelector('[data-like]')!.disabled, true);
    await comments.querySelector('[data-comment-form]')!.fire('submit');
    assert.equal(
      f.requests.filter((request) => request.url.endsWith('/visitor')).length,
      1,
    );
    assert.equal(
      f.requests.filter(
        (request) =>
          request.method !== 'GET' && !request.url.endsWith('/visitor'),
      ).length,
      0,
    );
    assert.match(
      comments.querySelector('[data-submit-status]')!.textContent,
      /本地存储/,
    );
    assert.equal(
      comments.querySelector('[data-comment-form]')!.fields.get('body').value,
      '独立组件提交的合成留言',
    );
  } finally {
    await f.close();
  }
});

test('SDK：局部导航重新挂载组件共享访客和浏览回执，重复mount不重复绑定', async () => {
  const f = await fixture();
  try {
    const state = {
      roots: [] as Element[],
      listeners: new Map<string, () => void>(),
    };
    await controller(new Map(), f.fetcher, false, state);
    const first = controls('likes', f.post.id);
    state.roots = [first];
    state.listeners.get('sedge:mount')!();
    for (let n = 0; n < 50 && first.querySelector('[data-like]')!.disabled; n++)
      await settle();
    assert.equal(first.querySelector('[data-like]')!.disabled, false);
    const second = controls('likes', f.post.id);
    state.roots = [second];
    state.listeners.get('sedge:mount')!();
    state.listeners.get('sedge:mount')!();
    for (
      let n = 0;
      n < 50 && second.querySelector('[data-like]')!.disabled;
      n++
    )
      await settle();
    await second.querySelector('[data-like]')!.fire('click');
    assert.equal(
      f.requests.filter((r) => r.url.endsWith('/visitor')).length,
      1,
    );
    assert.equal(f.requests.filter((r) => r.url.endsWith('/view')).length, 1);
    assert.equal(
      f.requests.filter((r) => r.method === 'PUT' && r.url.endsWith('/like'))
        .length,
      1,
    );
  } finally {
    await f.close();
  }
});

async function subscriptionController(
  root: Element,
  storage: Map<string, string>,
  fetcher: typeof fetch,
) {
  const source = await readFile(
    resolve('packages/theme-sdk/src/scripts/subscription.ts'),
    'utf8',
  );
  runInNewContext(
    ts.transpile(source, {
      target: ts.ScriptTarget.ES2023,
      module: ts.ModuleKind.CommonJS,
    }),
    {
      exports: {},
      require: () => ({
        analyticsAttribution: () => undefined,
        trackAnalytics: () => {},
        registerPageMount: (mount: any) => mount(new AbortController().signal),
      }),
      document: { querySelectorAll: () => [root] },
      sessionStorage: {
        getItem: (key: string) => storage.get(key) || null,
        setItem: (key: string, value: string) => storage.set(key, value),
        removeItem: (key: string) => storage.delete(key),
      },
      crypto: { randomUUID },
      fetch: fetcher,
      AbortSignal,
    },
  );
}
function subscriptionControls(preview = false) {
  const root = new Element(),
    form = new Form(),
    status = new Element();
  root.dataset = { api: 'https://sdk.test', readOnly: String(preview) };
  form.queries.set('button', form.queries.get('[type=submit]')!);
  root.queries.set('form', form);
  root.queries.set('[data-subscription-status]', status);
  return { root, form, status };
}
test('订阅SDK：未知结果重载后原操作重试只保留一条订阅和确认任务，预览不读写', async () => {
  const f = await fixture();
  const variables = [
    'SEDGE_SMTP_HOST',
    'SEDGE_SMTP_PORT',
    'SEDGE_SMTP_USER',
    'SEDGE_SMTP_PASSWORD',
  ];
  const previous = variables.map((key) => process.env[key]);
  try {
    process.env.SEDGE_SMTP_HOST = 'smtp.example.invalid';
    process.env.SEDGE_SMTP_PORT = '465';
    delete process.env.SEDGE_SMTP_USER;
    delete process.env.SEDGE_SMTP_PASSWORD;
    const { updatePlugin } = await import('../apps/server/src/extensions.ts');
    updatePlugin(f.db, 'mail', {
      baseRevision: 1,
      enabled: true,
      settings: { from: 'test@example.invalid' },
    });
    const storage = new Map<string, string>(),
      first = subscriptionControls();
    let lose = true;
    const transport = (async (url: any, init: any) => {
      const response = await f.fetcher(url, init);
      if (lose) {
        lose = false;
        throw Error('Synthetic lost response');
      }
      return response;
    }) as typeof fetch;
    await subscriptionController(first.root, storage, transport);
    await first.form.fire('submit');
    assert.match(first.status.textContent, /无法确认结果/);
    assert.equal(first.form.fields.get('email')!.readOnly, true);
    const second = subscriptionControls();
    await subscriptionController(second.root, storage, f.fetcher);
    assert.equal(second.form.fields.get('email')!.readOnly, true);
    await second.form.fire('submit');
    assert.match(second.status.textContent, /请求已收到/);
    const requests = f.requests.filter((r) => r.url.endsWith('/subscriptions'));
    assert.equal(requests.length, 2);
    assert.equal(requests[0].body, requests[1].body);
    assert.equal(
      (f.db.prepare('SELECT COUNT(*) n FROM subscribers').get() as any).n,
      1,
    );
    assert.equal(
      (
        f.db
          .prepare(
            "SELECT COUNT(*) n FROM extension_jobs WHERE kind='mail.confirm'",
          )
          .get() as any
      ).n,
      1,
    );
    const preview = subscriptionControls(true);
    await subscriptionController(
      preview.root,
      new Proxy(storage, {
        get() {
          throw Error('preview storage access');
        },
      }),
      (async () => {
        throw Error('preview network');
      }) as typeof fetch,
    );
    assert.equal(preview.form.listeners.size, 0);
  } finally {
    variables.forEach((key, index) => {
      if (previous[index] === undefined) delete process.env[key];
      else process.env[key] = previous[index];
    });
    await f.close();
  }
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { runInNewContext } from 'node:vm';
import {
  Window,
  type HTMLButtonElement,
  type HTMLImageElement,
  type HTMLDialogElement,
  type HTMLAnchorElement,
  type HTMLLinkElement,
  type HTMLElement,
  type DOMRect,
} from 'happy-dom';
import ts from 'typescript';

const source = async (name: string) =>
  ts.transpileModule(
    await readFile(`packages/theme-sdk/src/scripts/${name}.ts`, 'utf8'),
    {
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2022,
      },
    },
  ).outputText;
const settle = () => new Promise<void>((resolve) => setImmediate(resolve));

async function fixture(
  html: string,
  options: { dark?: boolean; clipboard?: () => Promise<void> } = {},
) {
  const win = new Window({ url: 'https://blog.example/post' });
  win.document.body.innerHTML = html;
  const media = new win.EventTarget() as any;
  media.matches = options.dark ?? false;
  const timers = new Map<number, () => void>();
  const frames = new Map<number, () => void>();
  let sequence = 0;
  let mount: (signal: AbortSignal) => (() => void) | void;
  let controller: InstanceType<typeof win.AbortController>;
  let cleanup: (() => void) | void;
  const install = () => {
    controller = new win.AbortController();
    cleanup = mount(controller.signal as unknown as AbortSignal);
  };
  const uninstall = () => {
    controller.abort();
    cleanup?.();
  };
  runInNewContext(await source('enhancements'), {
    exports: {},
    require: () => ({
      registerPageMount: (callback: typeof mount) => {
        mount = callback;
        install();
      },
    }),
    document: win.document,
    window: win,
    matchMedia: () => media,
    localStorage: win.localStorage,
    location: win.location,
    history: win.history,
    navigator: {
      clipboard: { writeText: options.clipboard ?? (async () => {}) },
    },
    URL,
    DOMException: win.DOMException,
    CustomEvent: win.CustomEvent,
    IntersectionObserver: win.IntersectionObserver,
    setTimeout: (callback: () => void) => {
      const id = ++sequence;
      timers.set(id, callback);
      return id;
    },
    clearTimeout: (id: number) => timers.delete(id),
    requestAnimationFrame: (callback: () => void) => {
      const id = ++sequence;
      frames.set(id, callback);
      return id;
    },
    cancelAnimationFrame: (id: number) => frames.delete(id),
  });
  return {
    win,
    media,
    timers,
    unmount: uninstall,
    remount: () => {
      uninstall();
      install();
    },
    frame: () => {
      const callbacks = [...frames.values()];
      frames.clear();
      callbacks.forEach((callback) => callback());
    },
    close: async () => {
      uninstall();
      await win.happyDOM.close();
    },
  };
}

test('Dream SDK：多处亮暗按钮同步初始偏好、点击与跨页签偏好，重挂载只切换一次', async () => {
  const f = await fixture(
    '<button data-color-mode-toggle></button><button data-color-mode-toggle></button>',
    { dark: true },
  );
  try {
    const buttons = [...f.win.document.querySelectorAll('button')];
    assert(
      buttons.every(
        (button) => button.getAttribute('aria-label') === '切换为亮色模式',
      ),
    );
    buttons[1]!.click();
    assert.equal(f.win.document.documentElement.dataset.theme, 'light');
    assert.equal(f.win.localStorage.getItem('sedge-color-mode'), 'light');
    assert(buttons.every((button) => button.title === '切换为暗色模式'));
    f.remount();
    buttons[0]!.click();
    assert.equal(f.win.document.documentElement.dataset.theme, 'dark');
    f.win.dispatchEvent(
      new f.win.StorageEvent('storage', {
        key: 'sedge-color-mode',
        newValue: 'light',
      }),
    );
    assert(buttons.every((button) => button.title === '切换为暗色模式'));
    f.unmount();
    buttons[0]!.click();
    assert.equal(f.win.document.documentElement.dataset.theme, 'light');
  } finally {
    await f.close();
  }
});

test('Dream SDK：代码复制计时器与折叠包装在卸载时清理，重挂载不生成重复按钮', async () => {
  let copied = 0;
  const f = await fixture(
    '<div class="prose"><pre><code>const n = 1;</code></pre></div>',
    {
      clipboard: async () => {
        copied++;
      },
    },
  );
  try {
    f.win.document.documentElement.dataset.sedgeCodeFold = 'true';
    f.remount();
    f.win.document.querySelector<HTMLButtonElement>('.copy-button')!.click();
    await settle();
    assert.equal(copied, 1);
    assert.equal(f.timers.size, 1);
    assert.equal(f.win.document.querySelectorAll('.sdk-fold').length, 1);
    f.remount();
    assert.equal(f.timers.size, 0);
    assert.equal(f.win.document.querySelectorAll('.copy-button').length, 1);
    assert.equal(f.win.document.querySelectorAll('.sdk-fold').length, 1);
    f.unmount();
    assert.equal(
      f.win.document.querySelectorAll('.copy-button, .sdk-fold').length,
      0,
    );
    assert.equal(
      f.win.document.querySelector('pre code')!.textContent,
      'const n = 1;',
    );
  } finally {
    await f.close();
  }
});

test('Dream SDK：复制中的页面卸载不会写入旧按钮或新建计时器', async () => {
  let resolveCopy!: () => void;
  const f = await fixture(
    '<div class="prose"><pre><code>x</code></pre></div>',
    {
      clipboard: () =>
        new Promise<void>((resolve) => {
          resolveCopy = resolve;
        }),
    },
  );
  try {
    const button =
      f.win.document.querySelector<HTMLButtonElement>('.copy-button')!;
    button.click();
    f.unmount();
    resolveCopy();
    await settle();
    assert.equal(button.textContent, '复制');
    assert.equal(f.timers.size, 0);
  } finally {
    await f.close();
  }
});

const viewerMarkup =
  '<dialog id="image-viewer"><button data-viewer-close class="viewer-close">关闭</button><img><p></p><button data-viewer-previous>上一张</button><span data-viewer-count></span><button data-viewer-next>下一张</button></dialog>';
test('Dream SDK：图片键盘开启、相邻图循环、关闭后焦点回到原图且卸载恢复语义', async () => {
  const f = await fixture(
    '<div class="prose"><img src="/one.png" alt="第一张"><img src="/two.png" alt="第二张"></div>' +
      viewerMarkup,
  );
  try {
    const image = f.win.document.querySelector<HTMLImageElement>('.prose img')!;
    const dialog = f.win.document.querySelector<HTMLDialogElement>('dialog')!;
    image.focus();
    image.dispatchEvent(
      new f.win.KeyboardEvent('keydown', { key: 'Enter', bubbles: true }),
    );
    assert.equal(dialog.open, true);
    assert.equal(
      f.win.document.activeElement,
      dialog.querySelector('[data-viewer-close]'),
    );
    dialog.dispatchEvent(
      new f.win.KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }),
    );
    assert.equal(dialog.querySelector('img')!.alt, '第二张');
    assert.equal(
      dialog.querySelector('[data-viewer-count]')!.textContent,
      '2 / 2',
    );
    dialog.querySelector<HTMLButtonElement>('[data-viewer-next]')!.click();
    assert.equal(dialog.querySelector('img')!.alt, '第一张');
    dialog.querySelector<HTMLButtonElement>('[data-viewer-close]')!.click();
    await settle();
    assert.equal(dialog.open, false);
    assert.equal(f.win.document.activeElement, image);
    f.unmount();
    assert.equal(image.hasAttribute('tabindex'), false);
    assert.equal(image.hasAttribute('role'), false);
    assert.equal(image.classList.contains('zoomable'), false);
  } finally {
    await f.close();
  }
});

test('Dream SDK：目录在长段落和向上滚动时按位置更新，桌面手机与编码锚点一致', async () => {
  const f = await fixture(
    '<nav class="desktop-toc"><a href="#first">一</a><a href="#%E7%AC%AC%E4%BA%8C">二</a></nav><nav class="mobile-toc"><a href="#first">一</a><a href="#%E7%AC%AC%E4%BA%8C">二</a></nav><div class="prose"><h2 id="first">一</h2><p>长段落</p><h2 id="第二">二</h2></div>',
  );
  try {
    const headings = [...f.win.document.querySelectorAll('h2')];
    let positions = [-600, 300];
    headings.forEach((heading, i) => {
      heading.getBoundingClientRect = () => ({ top: positions[i] }) as DOMRect;
    });
    const scroll = () => {
      f.win.dispatchEvent(new f.win.Event('scroll'));
      f.frame();
    };
    scroll();
    assert.equal(
      f.win.document.querySelectorAll(
        '[aria-current="location"][href="#first"]',
      ).length,
      2,
    );
    positions = [-1100, -200];
    scroll();
    assert.equal(
      f.win.document.querySelectorAll('[aria-current="location"]').length,
      2,
    );
    assert.equal(
      f.win.document.querySelector('[aria-current="location"]')!.textContent,
      '二',
    );
    positions = [-500, 400];
    scroll();
    assert.equal(
      f.win.document.querySelector('[aria-current="location"]')!.textContent,
      '一',
    );
    f.unmount();
    assert.equal(
      f.win.document.querySelectorAll('[data-active], [aria-current]').length,
      0,
    );
  } finally {
    await f.close();
  }
});

test('Dream SDK：轮播从全部可读的静态横幅增强为单张，空轮播无无效计数并可清理', async () => {
  const f = await fixture(
    '<section data-carousel><a data-slide href="/a">甲</a><a data-slide href="/b">乙</a><div data-carousel-controls hidden><button data-slide-previous>上一张</button><span data-slide-count>1 / 2</span><button data-slide-next>下一张</button></div></section><section id="empty" data-carousel><button data-slide-next></button><span data-slide-count></span></section>',
  );
  try {
    const slides = [
      ...f.win.document.querySelectorAll<HTMLElement>('[data-slide]'),
    ];
    assert.deepEqual(
      slides.map((slide) => slide.hidden),
      [false, true],
    );
    assert.equal(
      f.win.document.querySelector<HTMLElement>('[data-carousel-controls]')!
        .hidden,
      false,
    );
    f.win.document
      .querySelector<HTMLButtonElement>('[data-slide-next]')!
      .click();
    assert.deepEqual(
      slides.map((slide) => slide.hidden),
      [true, false],
    );
    const empty = f.win.document.querySelector('#empty')!;
    empty.querySelector<HTMLButtonElement>('button')!.click();
    assert.equal(empty.querySelector('span')!.textContent, '');
    assert.equal(empty.hasAttribute('data-carousel-ready'), false);
    f.unmount();
    assert(
      slides.every(
        (slide) => !slide.hidden && !slide.hasAttribute('aria-hidden'),
      ),
    );
    assert.equal(
      f.win.document.querySelector<HTMLElement>('[data-carousel-controls]')!
        .hidden,
      true,
    );
  } finally {
    await f.close();
  }
});

test('Dream SDK：重复 mount 自动释放旧 signal，重复注册与卸载幂等', async () => {
  const win = new Window();
  const api: any = {};
  runInNewContext(await source('lifecycle'), {
    exports: api,
    document: win.document,
    CustomEvent: win.CustomEvent,
    AbortController: win.AbortController,
  });
  const signals: AbortSignal[] = [];
  let cleanups = 0;
  const mount = (signal: AbortSignal) => {
    signals.push(signal);
    return () => {
      cleanups++;
    };
  };
  api.registerPageMount(mount);
  api.registerPageMount(mount);
  assert.equal(signals.length, 1);
  api.mountPage();
  assert.equal(signals.length, 2);
  assert.equal(signals[0]!.aborted, true);
  assert.equal(cleanups, 1);
  api.unmountPage();
  api.unmountPage();
  assert.equal(cleanups, 2);
  let deferred = 0;
  api.registerPageMount(() => {
    deferred++;
  });
  assert.equal(deferred, 0);
  api.mountPage();
  assert.equal(deferred, 1);
  api.unmountPage();
  await win.happyDOM.close();
});

test('Dream SDK：取消局部导航后移除未加载样式，下一次同样式导航等待真实加载', async () => {
  const win = new Window({
    url: 'https://blog.example/start',
    settings: { disableCSSFileLoading: true },
  });
  win.document.documentElement.dataset.sedgeNavigation = 'true';
  win.document.documentElement.dataset.sedgePreview = 'false';
  win.document.documentElement.dataset.sedgeRelease = 'release-1';
  win.document.body.innerHTML =
    '<div data-sedge-page><main><a href="/one">one</a><a href="/two">two</a></main></div>';
  // Model a stylesheet whose network response is still pending. Happy DOM emits
  // an immediate error for disabled CSS fetches; explicit load is driven below.
  const append = win.document.head.append.bind(win.document.head);
  win.document.head.append = (...nodes) => {
    for (const node of nodes) {
      if (node instanceof win.HTMLLinkElement) {
        const dispatch = node.dispatchEvent.bind(node);
        node.dispatchEvent = (event) =>
          event.type === 'error' ? true : dispatch(event);
      }
    }
    append(...nodes);
  };
  const timers = new Set<ReturnType<typeof setTimeout>>();
  const mounted: string[] = [];
  const fetchPage = async (url: string) => ({
    ok: true,
    url,
    headers: { get: () => 'text/html' },
    text: async () =>
      `<html data-sedge-release="release-1" data-sedge-preview="false"><head><title>next</title><link rel="stylesheet" href="/next.css"></head><body><div data-sedge-page><main>${new URL(url).pathname}</main></div></body></html>`,
  });
  try {
    runInNewContext(await source('navigation'), {
      exports: {},
      require: () => ({
        unmountPage: () => {},
        mountPage: () => mounted.push(win.location.pathname),
      }),
      window: win,
      document: win.document,
      location: win.location,
      history: win.history,
      navigator: {},
      scrollX: 0,
      scrollY: 0,
      URL,
      crypto: { randomUUID: () => 'navigation-test' },
      CustomEvent: win.CustomEvent,
      DOMParser: win.DOMParser,
      AbortController: win.AbortController,
      fetch: fetchPage,
      setTimeout: (callback: () => void, delay: number) => {
        const timer = setTimeout(callback, delay);
        timers.add(timer);
        return timer;
      },
      clearTimeout: (timer: ReturnType<typeof setTimeout>) => {
        timers.delete(timer);
        clearTimeout(timer);
      },
    });
    win.document
      .querySelector<HTMLAnchorElement>('a[href="/one"]')!
      .dispatchEvent(
        new win.MouseEvent('click', {
          button: 0,
          bubbles: true,
          cancelable: true,
        }),
      );
    await settle();
    const firstStyle = win.document.querySelector<HTMLLinkElement>(
      'link[rel="stylesheet"]',
    )!;
    assert(firstStyle);
    assert.equal(mounted.length, 0);
    win.document
      .querySelector<HTMLAnchorElement>('a[href="/two"]')!
      .dispatchEvent(
        new win.MouseEvent('click', {
          button: 0,
          bubbles: true,
          cancelable: true,
        }),
      );
    await settle();
    assert.equal(firstStyle.isConnected, false);
    const secondStyle = win.document.querySelector<HTMLLinkElement>(
      'link[rel="stylesheet"]',
    )!;
    assert(secondStyle);
    assert.notEqual(secondStyle, firstStyle);
    assert.equal(mounted.length, 0);
    secondStyle.dispatchEvent(new win.Event('load'));
    await settle();
    assert.deepEqual(mounted, ['/two']);
    assert.equal(win.document.querySelector('main')!.textContent, '/two');
    assert.equal(timers.size, 0);
  } finally {
    timers.forEach((timer) => clearTimeout(timer));
    await win.happyDOM.close();
  }
});

import { mountPage, unmountPage } from './lifecycle';
let navigation: AbortController | undefined;
const forbidden = (path: string) =>
  /^\/(api|admin|preview|_preview)(\/|$)/.test(path);
const scrollToDestination = (url: URL, position?: number[]) => {
  if (position) {
    window.scrollTo(position[0], position[1]);
    return;
  }
  const fragment = (() => {
    try {
      return decodeURIComponent(url.hash.slice(1));
    } catch {
      return '';
    }
  })();
  const target =
    fragment &&
    (document.getElementById(fragment) ||
      [...document.querySelectorAll<HTMLElement>('[data-legacy-id]')].find(
        (n) => n.dataset.legacyId === fragment,
      ));
  if (target) target.scrollIntoView();
  else window.scrollTo(0, 0);
};
async function navigate(url: URL, pop = false, position?: number[]) {
  navigation?.abort();
  const abort = new AbortController();
  navigation = abort;
  try {
    const response = await fetch(url.href, {
      signal: abort.signal,
      headers: { Accept: 'text/html' },
      cache: 'no-store',
      credentials: 'same-origin',
    });
    if (
      !response.ok ||
      !response.headers.get('content-type')?.includes('text/html') ||
      new URL(response.url).origin !== location.origin
    )
      throw new Error('navigation');
    const destination = new URL(response.url);
    // Fetch omits the request fragment. Preserve it when a trailing-slash or
    // historical HTTP redirect resolves to the final public document.
    if (!destination.hash) destination.hash = url.hash;
    if (forbidden(destination.pathname)) throw new Error('destination');
    const next = new DOMParser().parseFromString(
      await response.text(),
      'text/html',
    );
    const currentShell = document.querySelector('[data-sedge-page]');
    const nextShell = next.querySelector('[data-sedge-page]');
    if (
      !currentShell ||
      !nextShell ||
      next.querySelector('meta[http-equiv="refresh" i]') ||
      next.documentElement.dataset.sedgeRelease !==
        document.documentElement.dataset.sedgeRelease ||
      next.documentElement.dataset.sedgePreview !== 'false'
    )
      throw new Error('document');
    const executable = (script: HTMLScriptElement) =>
      !script.type ||
      ['module', 'text/javascript', 'application/javascript'].includes(
        script.type,
      );
    const scriptKey = (script: HTMLScriptElement, base: string) =>
      script.getAttribute('src')
        ? new URL(script.getAttribute('src')!, base).href
        : script.textContent;
    const existingScripts = new Set(
      [...document.querySelectorAll<HTMLScriptElement>('script')]
        .filter(executable)
        .map((s) => scriptKey(s, location.href)),
    );
    if (
      [...next.querySelectorAll<HTMLScriptElement>('script')]
        .filter(executable)
        .some((s) => !existingScripts.has(scriptKey(s, destination.href)))
    )
      throw new Error('new-script');
    if (abort.signal.aborted) return;
    // Load styles before replacing the page; scripts from fetched HTML are never evaluated.
    for (const link of next.querySelectorAll<HTMLLinkElement>(
      'link[rel="stylesheet"]',
    )) {
      const href = new URL(link.getAttribute('href')!, destination.href).href;
      if (
        ![
          ...document.querySelectorAll<HTMLLinkElement>(
            'link[rel="stylesheet"]',
          ),
        ].some((existing) => existing.href === href)
      ) {
        await new Promise<void>((resolve, reject) => {
          const stylesheet = document.createElement('link');
          stylesheet.rel = 'stylesheet';
          stylesheet.href = href;
          const finish = (error?: Error) => {
            clearTimeout(timer);
            abort.signal.removeEventListener('abort', onAbort);
            stylesheet.onload = null;
            stylesheet.onerror = null;
            if (error) {
              // A cancelled or failed link must not be mistaken for loaded CSS
              // when the next navigation requests the same stylesheet.
              stylesheet.remove();
              reject(error);
            } else resolve();
          };
          const onAbort = () => finish(new Error('aborted'));
          const timer = setTimeout(
            () => finish(new Error('style-timeout')),
            5000,
          );
          stylesheet.onload = () => finish();
          stylesheet.onerror = () => finish(new Error('style'));
          abort.signal.addEventListener('abort', onAbort, { once: true });
          document.head.append(stylesheet);
        });
      }
    }
    if (abort.signal.aborted) return;
    if (!pop)
      history.replaceState(
        { ...history.state, scroll: [scrollX, scrollY] },
        '',
      );
    unmountPage();
    currentShell.replaceWith(nextShell);
    for (const selector of [
      'title',
      'meta[name="description"]',
      'meta[name="robots"]',
      'meta[property^="og:"]',
      'link[rel="canonical"]',
      'link[rel="alternate"][hreflang]',
      'script[type="application/ld+json"]',
    ]) {
      document.head.querySelectorAll(selector).forEach((n) => n.remove());
      next.head
        .querySelectorAll(selector)
        .forEach((n) => document.head.append(n.cloneNode(true)));
    }
    document.documentElement.lang = next.documentElement.lang;
    if (!pop) history.pushState({ scroll: [0, 0] }, '', destination.href);
    else if (destination.href !== location.href)
      history.replaceState(history.state, '', destination.href);
    mountPage();
    document.dispatchEvent(
      new CustomEvent('sedge:pageview', {
        detail: { navigationId: crypto.randomUUID() },
      }),
    );
    scrollToDestination(destination, position);
    const main = document.querySelector<HTMLElement>('main');
    main?.setAttribute('tabindex', '-1');
    main?.focus({ preventScroll: true });
  } catch {
    if (!abort.signal.aborted) location.assign(url.href);
  }
}
if (
  document.documentElement.dataset.sedgeNavigation === 'true' &&
  document.documentElement.dataset.sedgePreview === 'false'
) {
  history.scrollRestoration = 'manual';
  document.addEventListener('click', (event) => {
    if (
      event.defaultPrevented ||
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return;
    const anchor = (event.target as Element)?.closest<HTMLAnchorElement>(
      'a[href]',
    );
    if (
      !anchor ||
      anchor.target ||
      anchor.hasAttribute('download') ||
      anchor.hasAttribute('data-no-navigation')
    )
      return;
    const url = new URL(anchor.href);
    if (
      url.origin !== location.origin ||
      forbidden(url.pathname) ||
      /\.[a-z0-9]+$/i.test(url.pathname)
    )
      return;
    if (url.pathname === location.pathname && url.search === location.search)
      return;
    event.preventDefault();
    void navigate(url);
  });
  window.addEventListener('popstate', (event) => {
    void navigate(new URL(location.href), true, event.state?.scroll);
  });
}
const player = document.querySelector<HTMLAudioElement>(
  '[data-sedge-persist="music"] audio',
);
const select = document.querySelector<HTMLSelectElement>('[data-music-select]');
select?.addEventListener('change', () => {
  if (!player) return;
  const wasPlaying = !player.paused;
  player.src = select.value;
  if (wasPlaying) void player.play().catch(() => {});
});
player?.addEventListener('ended', () => {
  if (!select || select.options.length < 2) return;
  select.selectedIndex = (select.selectedIndex + 1) % select.options.length;
  player.src = select.value;
  void player.play().catch(() => {});
});
player?.addEventListener('error', () => {
  const status = document.querySelector(
    '[data-sedge-persist="music"] [role="status"]',
  );
  if (status) status.textContent = '这首音乐暂时无法播放，请换一首或稍后重试。';
});
if (
  document.documentElement.dataset.sedgePreview === 'false' &&
  'serviceWorker' in navigator
) {
  if (document.documentElement.dataset.sedgePwa === 'true')
    void navigator.serviceWorker
      .register('/sw.js', { scope: '/' })
      .catch(() => {});
  else
    void navigator.serviceWorker.getRegistrations().then((registrations) => {
      for (const registration of registrations)
        if (
          new URL(
            registration.active?.scriptURL ||
              registration.installing?.scriptURL ||
              location.href,
          ).pathname === '/sw.js'
        )
          void registration.unregister();
    });
}

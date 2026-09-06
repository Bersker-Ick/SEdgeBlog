import { registerPageMount } from './lifecycle';
registerPageMount((signal) => {
  const themeButton = document.querySelector<HTMLButtonElement>(
    '[data-color-mode-toggle]',
  );
  themeButton?.addEventListener('click', () => {
    const isDark = document.documentElement.dataset.theme
      ? document.documentElement.dataset.theme === 'dark'
      : matchMedia('(prefers-color-scheme: dark)').matches;
    const theme = isDark ? 'light' : 'dark';
    document.documentElement.dataset.theme = theme;
    themeButton.setAttribute(
      'aria-label',
      theme === 'dark' ? '切换为亮色模式' : '切换为暗色模式',
    );
    try {
      localStorage.setItem('sedge-color-mode', theme);
    } catch {}
  });
  document
    .querySelector('[data-back-top]')
    ?.addEventListener('click', (event) => {
      event.preventDefault();
      window.scrollTo({
        top: 0,
        behavior: matchMedia('(prefers-reduced-motion: reduce)').matches
          ? 'instant'
          : 'smooth',
      });
    });
  // Legacy fragment names remain data, never global DOM identifiers.
  const decodeHash = (value: string) => {
    try {
      return decodeURIComponent(value);
    } catch {
      return value;
    }
  };
  function restoreLegacyAnchor() {
    const fragment = decodeHash(location.hash.slice(1));
    if (!fragment || document.getElementById(fragment)) return;
    const target = Array.from(
      document.querySelectorAll<HTMLElement>('.prose [data-legacy-id]'),
    ).find((h) => decodeHash(h.dataset.legacyId ?? '') === fragment);
    target?.scrollIntoView({ block: 'start' });
  }
  restoreLegacyAnchor();
  window.addEventListener('hashchange', restoreLegacyAnchor, { signal });

  for (const block of document.querySelectorAll<HTMLElement>('.prose pre')) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'copy-button';
    button.textContent = '复制';
    button.setAttribute('aria-label', '复制代码');
    button.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(
          block.querySelector('code')?.textContent ?? '',
        );
        button.textContent = '已复制';
      } catch {
        button.textContent = '请选中复制';
      }
      setTimeout(() => (button.textContent = '复制'), 2200);
    });
    block.append(button);
  }
  const viewer = document.querySelector<HTMLDialogElement>('#image-viewer');
  if (viewer) {
    for (const image of document.querySelectorAll<HTMLImageElement>(
      '.prose img',
    )) {
      image.tabIndex = 0;
      image.classList.add('zoomable');
      image.setAttribute('role', 'button');
      image.setAttribute(
        'aria-label',
        `放大图片${image.alt ? `：${image.alt}` : ''}`,
      );
      const open = () => {
        viewer.querySelector('img')!.src = image.currentSrc || image.src;
        viewer.querySelector('img')!.alt = image.alt;
        viewer.querySelector('p')!.textContent = image.alt;
        viewer.showModal();
      };
      image.addEventListener('click', (event) => {
        event.preventDefault();
        open();
      });
      image.addEventListener('keydown', (event) => {
        if (event.key === 'Enter' || event.key === ' ') {
          event.preventDefault();
          open();
        }
      });
    }
    viewer
      .querySelector('button')!
      .addEventListener('click', () => viewer.close());
    viewer.addEventListener('click', (event) => {
      if (event.target === viewer) viewer.close();
    });
  }
  for (const share of document.querySelectorAll<HTMLButtonElement>(
    '[data-share]',
  ))
    share.addEventListener('click', async () => {
      const url =
        document.querySelector<HTMLLinkElement>('link[rel=canonical]')?.href ||
        location.href;
      try {
        if (navigator.share)
          await navigator.share({ title: document.title, url });
        else {
          await navigator.clipboard.writeText(url);
          share.textContent = '链接已复制';
        }
      } catch (error) {
        if (!(error instanceof DOMException && error.name === 'AbortError'))
          share.textContent = '请复制地址栏链接';
      }
    });

  const searchForm =
    document.querySelector<HTMLFormElement>('[data-search-form]');
  if (searchForm) {
    const input = searchForm.querySelector<HTMLInputElement>('input')!;
    const status = document.querySelector<HTMLElement>('[data-search-status]')!;
    const list = document.querySelector<HTMLOListElement>(
      '[data-search-results]',
    )!;
    let request = 0;
    const runSearch = async () => {
      const query = input.value.trim(),
        current = ++request;
      if (!query) return;
      status.textContent = '正在搜索…';
      const url = new URL(location.href);
      url.searchParams.set('q', query);
      history.replaceState(history.state, '', url);
      try {
        // Pagefind is generated after Astro and is served from the same static artifact.
        const pagefindPath = '/pagefind/pagefind.js';
        const pagefind = await import(/* @vite-ignore */ pagefindPath);
        const searchStarted=performance.now();
        const results = await pagefind.search(query);
        const duration=performance.now()-searchStarted;
        document.dispatchEvent(new CustomEvent('sedge:search',{detail:{resultCount:results.results.length,duration:duration<250?'fast':duration<1000?'medium':'slow',term:query}}));
        const entries = await Promise.all(
          results.results.slice(0, 30).map((r: any) => r.data()),
        );
        if (current !== request || signal.aborted) return;
        list.replaceChildren();
        for (const entry of entries) {
          const li = document.createElement('li'),
            heading = document.createElement('h2'),
            link = document.createElement('a'),
            excerpt = document.createElement('p');
          const destination = new URL(entry.url, location.origin);
          if (destination.origin !== location.origin) continue;
          link.href = destination.pathname + destination.hash;
          link.textContent = entry.meta.title || entry.url;
          heading.append(link);
          // Pagefind highlights are generated HTML; parse to text to avoid HTML injection in the result surface.
          const parsed = new DOMParser().parseFromString(
            entry.excerpt ?? '',
            'text/html',
          );
          excerpt.textContent = parsed.body.textContent;
          li.append(heading, excerpt);
          list.append(li);
        }
        status.textContent = entries.length
          ? `找到 ${results.results.length} 篇文章${results.results.length > 30 ? '，显示前 30 篇' : ''}。`
          : '没有找到相关内容，试试更短的关键词。';
      } catch {
        if (current === request)
          status.textContent = '搜索暂时不可用，请重试，或到归档按时间浏览。';
      }
    };
    searchForm.addEventListener('submit', (event) => {
      event.preventDefault();
      void runSearch();
    });
    const initial = new URL(location.href).searchParams.get('q');
    if (initial) {
      input.value = initial;
      void runSearch();
    }
  }

  if ('IntersectionObserver' in window) {
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries)
          if (entry.isIntersecting) {
            for (const link of document.querySelectorAll<HTMLAnchorElement>(
              '.desktop-toc a',
            )) {
              link.toggleAttribute(
                'data-active',
                link.hash === `#${entry.target.id}`,
              );
            }
          }
      },
      { rootMargin: '-10% 0px -65% 0px' },
    );
    signal.addEventListener('abort', () => observer.disconnect(), {
      once: true,
    });
    document
      .querySelectorAll('.prose h1,.prose h2,.prose h3,.prose h4')
      .forEach((h) => observer.observe(h));
  }

  const safePage = document.querySelector('[data-safe-link-page]');
  if (safePage) {
    try {
      const target = new URL(
        new URL(location.href).searchParams.get('url') || '',
      );
      if (
        !['http:', 'https:'].includes(target.protocol) ||
        target.username ||
        target.password
      )
        throw new Error('url');
      safePage.querySelector('[data-safe-destination]')!.textContent =
        target.href;
      const link = safePage.querySelector<HTMLAnchorElement>(
        '[data-safe-continue]',
      )!;
      link.href = target.href;
      link.hidden = false;
    } catch {
      safePage.querySelector('[data-safe-destination]')!.textContent =
        '这个链接无效，请返回上一页重新选择。';
    }
  }
  if (document.documentElement.dataset.sedgeSafeLinks === 'true') {
    const domains = JSON.parse(
      document.documentElement.dataset.sedgeSafeDomains || '[]',
    ) as string[];
    for (const link of document.querySelectorAll<HTMLAnchorElement>(
      '[data-sedge-page] a[href]',
    )) {
      try {
        const url = new URL(link.href);
        if (
          ['http:', 'https:'].includes(url.protocol) &&
          url.origin !== location.origin &&
          !domains.includes(url.hostname) &&
          !link.hasAttribute('data-safe-continue')
        ) {
          link.href = '/out?url=' + encodeURIComponent(url.href);
          link.removeAttribute('target');
        }
      } catch {}
    }
  }
  for (const [setting, selector, label] of [
    ['sedgeCodeFold', '.prose pre', '展开代码'],
    ['sedgeImageFold', '.prose figure', '展开图片'],
  ] as const) {
    if (document.documentElement.dataset[setting] !== 'true') continue;
    document.querySelectorAll<HTMLElement>(selector).forEach((node) => {
      const details = document.createElement('details'),
        summary = document.createElement('summary');
      details.className = 'sdk-fold';
      summary.textContent = label;
      node.replaceWith(details);
      details.append(summary, node);
    });
  }

  for (const carousel of document.querySelectorAll<HTMLElement>(
    '[data-carousel]',
  )) {
    const slides = [...carousel.querySelectorAll<HTMLElement>('[data-slide]')];
    let index = 0;
    const show = (next: number) => {
      index = (next + slides.length) % slides.length;
      slides.forEach((slide, i) => {
        slide.hidden = i !== index;
        slide.setAttribute('aria-hidden', String(i !== index));
      });
      const label = carousel.querySelector('[data-slide-count]');
      if (label) label.textContent = `${index + 1} / ${slides.length}`;
    };
    carousel
      .querySelector('[data-slide-previous]')
      ?.addEventListener('click', () => show(index - 1), { signal });
    carousel
      .querySelector('[data-slide-next]')
      ?.addEventListener('click', () => show(index + 1), { signal });
  }
});

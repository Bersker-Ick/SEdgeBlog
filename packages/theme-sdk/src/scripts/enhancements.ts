import { registerPageMount } from './lifecycle';
registerPageMount((signal) => {
  const cleanups: (() => void)[] = [];
  const timers = new Set<ReturnType<typeof setTimeout>>();
  const later = (callback: () => void, delay: number) => {
    const timer = setTimeout(() => {
      timers.delete(timer);
      if (!signal.aborted) callback();
    }, delay);
    timers.add(timer);
  };
  signal.addEventListener(
    'abort',
    () => {
      timers.forEach((timer) => clearTimeout(timer));
    },
    { once: true },
  );
  const themeButtons = [
    ...document.querySelectorAll<HTMLButtonElement>('[data-color-mode-toggle]'),
  ];
  const colorPreference = matchMedia('(prefers-color-scheme: dark)');
  const isDark = () =>
    document.documentElement.dataset.theme
      ? document.documentElement.dataset.theme === 'dark'
      : colorPreference.matches;
  const syncColorButtons = () => {
    const label = isDark() ? '切换为亮色模式' : '切换为暗色模式';
    for (const button of themeButtons) {
      button.setAttribute('aria-label', label);
      button.title = label;
    }
  };
  syncColorButtons();
  colorPreference.addEventListener('change', syncColorButtons, { signal });
  window.addEventListener(
    'storage',
    (event) => {
      if (event.key !== 'sedge-color-mode') return;
      if (event.newValue === 'light' || event.newValue === 'dark')
        document.documentElement.dataset.theme = event.newValue;
      else delete document.documentElement.dataset.theme;
      syncColorButtons();
    },
    { signal },
  );
  for (const button of themeButtons)
    button.addEventListener(
      'click',
      () => {
        const theme = isDark() ? 'light' : 'dark';
        document.documentElement.dataset.theme = theme;
        syncColorButtons();
        try {
          localStorage.setItem('sedge-color-mode', theme);
        } catch {}
      },
      { signal },
    );
  for (const button of document.querySelectorAll('[data-back-top]'))
    button.addEventListener(
      'click',
      (event) => {
        event.preventDefault();
        window.scrollTo({
          top: 0,
          behavior: matchMedia('(prefers-reduced-motion: reduce)').matches
            ? 'instant'
            : 'smooth',
        });
      },
      { signal },
    );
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
    button.addEventListener(
      'click',
      async () => {
        try {
          await navigator.clipboard.writeText(
            block.querySelector('code')?.textContent ?? '',
          );
          if (signal.aborted) return;
          button.textContent = '已复制';
        } catch {
          if (signal.aborted) return;
          button.textContent = '请选中复制';
        }
        later(() => (button.textContent = '复制'), 2200);
      },
      { signal },
    );
    block.append(button);
    cleanups.push(() => button.remove());
  }
  const viewer = document.querySelector<HTMLDialogElement>('#image-viewer');
  if (viewer && typeof viewer.showModal === 'function') {
    const images = [
      ...document.querySelectorAll<HTMLImageElement>(
        '.prose img, .sdk-photo-grid img',
      ),
    ];
    const viewedImage = viewer.querySelector('img');
    const caption = viewer.querySelector('p');
    const close = viewer.querySelector<HTMLButtonElement>(
      '[data-viewer-close], .viewer-close',
    );
    const previous = viewer.querySelector<HTMLButtonElement>(
      '[data-viewer-previous]',
    );
    const next = viewer.querySelector<HTMLButtonElement>('[data-viewer-next]');
    const count = viewer.querySelector<HTMLElement>('[data-viewer-count]');
    let index = 0;
    let opener: HTMLElement | null = null;
    const show = (position: number) => {
      if (!images.length || !viewedImage) return;
      index = (position + images.length) % images.length;
      const image = images[index]!;
      viewedImage.src = image.currentSrc || image.src;
      viewedImage.alt = image.alt;
      if (caption) caption.textContent = image.alt;
      if (count) count.textContent = `${index + 1} / ${images.length}`;
    };
    if (previous) previous.hidden = images.length < 2;
    if (next) next.hidden = images.length < 2;
    for (const [position, image] of images.entries()) {
      const attributes = ['tabindex', 'role', 'aria-label'].map(
        (name) => [name, image.getAttribute(name)] as const,
      );
      const wasZoomable = image.classList.contains('zoomable');
      image.tabIndex = 0;
      image.classList.add('zoomable');
      image.setAttribute('role', 'button');
      image.setAttribute(
        'aria-label',
        `放大图片${image.alt ? `：${image.alt}` : ''}`,
      );
      const open = () => {
        opener = image;
        show(position);
        if (!viewer.open) viewer.showModal();
        close?.focus();
      };
      image.addEventListener(
        'click',
        (event) => {
          if (
            event.button !== 0 ||
            event.metaKey ||
            event.ctrlKey ||
            event.shiftKey ||
            event.altKey
          )
            return;
          event.preventDefault();
          open();
        },
        { signal },
      );
      image.addEventListener(
        'keydown',
        (event) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            open();
          }
        },
        { signal },
      );
      cleanups.push(() => {
        for (const [name, value] of attributes) {
          if (value === null) image.removeAttribute(name);
          else image.setAttribute(name, value);
        }
        if (!wasZoomable) image.classList.remove('zoomable');
      });
    }
    close?.addEventListener('click', () => viewer.close(), { signal });
    previous?.addEventListener('click', () => show(index - 1), { signal });
    next?.addEventListener('click', () => show(index + 1), { signal });
    viewer.addEventListener(
      'keydown',
      (event) => {
        if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
          event.preventDefault();
          show(index + (event.key === 'ArrowLeft' ? -1 : 1));
        }
      },
      { signal },
    );
    viewer.addEventListener(
      'close',
      () => {
        if (opener?.isConnected) opener.focus({ preventScroll: true });
      },
      { signal },
    );
    viewer.addEventListener(
      'click',
      (event) => {
        if (event.target !== viewer) return;
        const bounds = viewer.getBoundingClientRect();
        if (
          event.clientX < bounds.left ||
          event.clientX > bounds.right ||
          event.clientY < bounds.top ||
          event.clientY > bounds.bottom
        )
          viewer.close();
      },
      { signal },
    );
    cleanups.push(() => {
      if (viewer.open) viewer.close();
    });
  }
  for (const share of document.querySelectorAll<HTMLButtonElement>(
    '[data-share]',
  ))
    share.addEventListener(
      'click',
      async () => {
        const url =
          document.querySelector<HTMLLinkElement>('link[rel=canonical]')
            ?.href || location.href;
        try {
          if (navigator.share)
            await navigator.share({ title: document.title, url });
          else {
            await navigator.clipboard.writeText(url);
            if (!signal.aborted) share.textContent = '链接已复制';
          }
        } catch (error) {
          if (
            !signal.aborted &&
            !(error instanceof DOMException && error.name === 'AbortError')
          )
            share.textContent = '请复制地址栏链接';
        }
      },
      { signal },
    );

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
      if (!query) {
        list.replaceChildren();
        status.textContent = '输入关键词搜索文章。';
        const url = new URL(location.href);
        url.searchParams.delete('q');
        history.replaceState(history.state, '', url);
        return;
      }
      status.textContent = '正在搜索…';
      const url = new URL(location.href);
      url.searchParams.set('q', query);
      history.replaceState(history.state, '', url);
      try {
        // Pagefind is generated after Astro and is served from the same static artifact.
        const pagefindPath = '/pagefind/pagefind.js';
        const pagefind = await import(/* @vite-ignore */ pagefindPath);
        const searchStarted = performance.now();
        const results = await pagefind.search(query);
        const duration = performance.now() - searchStarted;
        document.dispatchEvent(
          new CustomEvent('sedge:search', {
            detail: {
              resultCount: results.results.length,
              duration:
                duration < 250 ? 'fast' : duration < 1000 ? 'medium' : 'slow',
              term: query,
            },
          }),
        );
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
        if (current === request && !signal.aborted)
          status.textContent = '搜索暂时不可用，请重试，或到归档按时间浏览。';
      }
    };
    searchForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault();
        void runSearch();
      },
      { signal },
    );
    const initial = new URL(location.href).searchParams.get('q');
    if (initial) {
      input.value = initial;
      void runSearch();
    }
  }

  const tocLinks = [
    ...document.querySelectorAll<HTMLAnchorElement>(
      '.desktop-toc a[href], .mobile-toc a[href], [data-toc] a[href]',
    ),
  ];
  const headings = [
    ...document.querySelectorAll<HTMLElement>(
      '.prose h1[id],.prose h2[id],.prose h3[id],.prose h4[id],.prose h5[id],.prose h6[id]',
    ),
  ];
  const updateToc = () => {
    // Keep the last heading above the reading line active between sections.
    // Observer entry order does not necessarily match document order.
    const line = Math.min(180, window.innerHeight * 0.2);
    let current = headings[0];
    for (const heading of headings) {
      if (heading.getBoundingClientRect().top <= line) current = heading;
    }
    for (const link of tocLinks) {
      const active = Boolean(
        current && decodeHash(link.hash.slice(1)) === current.id,
      );
      link.toggleAttribute('data-active', active);
      if (active) link.setAttribute('aria-current', 'location');
      else link.removeAttribute('aria-current');
    }
  };
  if (tocLinks.length && headings.length) {
    let frame = 0;
    const scheduleToc = () => {
      if (!frame)
        frame = requestAnimationFrame(() => {
          frame = 0;
          updateToc();
        });
    };
    updateToc();
    window.addEventListener('scroll', scheduleToc, { signal, passive: true });
    window.addEventListener('resize', scheduleToc, { signal });
    window.addEventListener('hashchange', scheduleToc, { signal });
    signal.addEventListener('abort', () => cancelAnimationFrame(frame), {
      once: true,
    });
    if ('IntersectionObserver' in window) {
      const observer = new IntersectionObserver(scheduleToc, {
        rootMargin: '-10% 0px -65% 0px',
      });
      headings.forEach((heading) => observer.observe(heading));
      signal.addEventListener('abort', () => observer.disconnect(), {
        once: true,
      });
    }
    cleanups.push(() =>
      tocLinks.forEach((link) => {
        link.removeAttribute('data-active');
        link.removeAttribute('aria-current');
      }),
    );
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
    let domains: string[] = [];
    try {
      const configured: unknown = JSON.parse(
        document.documentElement.dataset.sedgeSafeDomains || '[]',
      );
      if (Array.isArray(configured))
        domains = configured.filter(
          (value): value is string => typeof value === 'string',
        );
    } catch {}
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
      cleanups.push(() => details.replaceWith(node));
    });
  }

  for (const carousel of document.querySelectorAll<HTMLElement>(
    '[data-carousel]',
  )) {
    const slides = [...carousel.querySelectorAll<HTMLElement>('[data-slide]')];
    const controls = [
      ...carousel.querySelectorAll<HTMLElement>(
        '[data-carousel-controls], [data-slide-previous], [data-slide-next], [data-slide-count]',
      ),
    ];
    const states = slides.map((slide) => ({
      hidden: slide.hidden,
      aria: slide.getAttribute('aria-hidden'),
    }));
    const controlStates = controls.map((control) => control.hidden);
    controls.forEach((control) => {
      control.hidden = slides.length < 2;
    });
    let index = 0;
    const show = (next: number) => {
      if (!slides.length) return;
      index = (next + slides.length) % slides.length;
      slides.forEach((slide, i) => {
        slide.hidden = i !== index;
        slide.setAttribute('aria-hidden', String(i !== index));
        if (i !== index)
          slide.querySelectorAll('video').forEach((video) => video.pause());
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
    show(0);
    carousel.toggleAttribute('data-carousel-ready', slides.length > 0);
    cleanups.push(() => {
      carousel.removeAttribute('data-carousel-ready');
      slides.forEach((slide, i) => {
        slide.hidden = states[i]!.hidden;
        const aria = states[i]!.aria;
        if (aria === null) slide.removeAttribute('aria-hidden');
        else slide.setAttribute('aria-hidden', aria);
      });
      controls.forEach((control, i) => {
        control.hidden = controlStates[i]!;
      });
    });
  }
  return () => {
    for (const cleanup of cleanups.reverse()) cleanup();
  };
});

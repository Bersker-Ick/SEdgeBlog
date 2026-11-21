import { registerPageMount } from '@sedge/theme-sdk';

registerPageMount((signal) => {
  const root = document.querySelector<HTMLElement>('.dream-theme');
  if (!root) return;
  const progress = root.querySelector<HTMLElement>(
    '[data-reading-progress] span',
  );
  const prose = root.querySelector<HTMLElement>('.article > .prose');
  let frame = 0;
  const update = () => {
    frame = 0;
    if (!progress || !prose) return;
    const start = prose.getBoundingClientRect().top + window.scrollY;
    const distance = Math.max(1, prose.offsetHeight - window.innerHeight * 0.6);
    progress.style.transform = `scaleX(${Math.min(1, Math.max(0, (window.scrollY - start + window.innerHeight * 0.2) / distance))})`;
  };
  const schedule = () => {
    if (!frame) frame = requestAnimationFrame(update);
  };
  if (progress && prose) {
    window.addEventListener('scroll', schedule, { passive: true, signal });
    window.addEventListener('resize', schedule, { passive: true, signal });
    const observer = new ResizeObserver(schedule);
    observer.observe(prose);
    signal.addEventListener('abort', () => observer.disconnect(), {
      once: true,
    });
    update();
  }
  const menu = root.querySelector<HTMLDetailsElement>(
    '[data-mobile-navigation]',
  );
  const menuSummary = menu?.querySelector('summary');
  const closeMenu = (focus = false) => {
    if (!menu?.open) return;
    menu.open = false;
    if (focus) menuSummary?.focus();
  };
  menu?.addEventListener(
    'toggle',
    () =>
      menuSummary?.setAttribute(
        'aria-label',
        menu.open ? '关闭导航菜单' : '打开导航菜单',
      ),
    { signal },
  );
  menu?.addEventListener(
    'click',
    (event) => {
      if ((event.target as Element).closest('a')) closeMenu();
    },
    { signal },
  );
  document.addEventListener(
    'click',
    (event) => {
      if (menu && !menu.contains(event.target as Node)) closeMenu();
    },
    { signal },
  );
  document.addEventListener(
    'keydown',
    (event) => {
      if (event.key === 'Escape') closeMenu(true);
    },
    { signal },
  );
  const video = root.querySelector<HTMLVideoElement>('[data-hero-video]');
  const videoButton = root.querySelector<HTMLButtonElement>(
    '[data-video-toggle]',
  );
  if (video && videoButton) {
    video.controls = false;
    videoButton.hidden = false;
    const sync = () => {
      videoButton.textContent = video.paused ? '播放背景视频' : '暂停背景视频';
      videoButton.setAttribute('aria-pressed', String(!video.paused));
      video.classList.toggle('is-playing', !video.paused);
    };
    const mobileViewport = window.matchMedia('(max-width: 760px)');
    const mobilePoster = () =>
      video.dataset.mobileImage === 'true' && mobileViewport.matches;
    const play = () => {
      if (mobilePoster()) return;
      void video.play().catch(() => {
        video.controls = true;
        sync();
      });
    };
    video.addEventListener('play', sync, { signal });
    video.addEventListener('pause', sync, { signal });
    video.addEventListener(
      'error',
      () => {
        videoButton.hidden = true;
        video.hidden = true;
      },
      { signal },
    );
    videoButton.addEventListener(
      'click',
      () => (video.paused ? play() : video.pause()),
      { signal },
    );
    mobileViewport.addEventListener(
      'change',
      () => {
        if (mobilePoster()) video.pause();
      },
      { signal },
    );
    const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
    reducedMotion.addEventListener(
      'change',
      (event) => {
        if (event.matches) video.pause();
      },
      { signal },
    );
    const visibility = new IntersectionObserver((entries) => {
      if (!entries[0]?.isIntersecting) video.pause();
    });
    visibility.observe(video);
    document.addEventListener(
      'visibilitychange',
      () => {
        if (document.hidden) video.pause();
      },
      { signal },
    );
    signal.addEventListener(
      'abort',
      () => {
        visibility.disconnect();
        video.pause();
      },
      { once: true },
    );
    if (
      video.dataset.autoplay === 'true' &&
      !reducedMotion.matches &&
      !document.hidden
    )
      play();
    sync();
  }
  const uptime = root.querySelector<HTMLElement>('[data-uptime]');
  if (uptime?.dataset.start) {
    const start = Date.parse(`${uptime.dataset.start}T00:00:00`);
    if (Number.isFinite(start)) {
      const render = () => {
        const diff = Date.now() - start;
        if (diff < 0) return;
        const days = Math.floor(diff / 86_400_000);
        const hours = Math.floor((diff % 86_400_000) / 3_600_000);
        const minutes = Math.floor((diff % 3_600_000) / 60_000);
        uptime.textContent = `已运行 ${days} 天 ${hours} 时 ${minutes} 分`;
      };
      render();
      const timer = window.setInterval(render, 60_000);
      signal.addEventListener('abort', () => clearInterval(timer), {
        once: true,
      });
    }
  }
  return () => {
    cancelAnimationFrame(frame);
  };
});

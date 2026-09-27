import { loadPlaywright } from '../harness/playwright-loader.ts';
import { installEvidence } from '../harness/evidence.ts';
import { createPwaFixture } from '../harness/pwa-fixture.ts';

const { test, expect } = loadPlaywright();
installEvidence(test);

// Fixed loopback port for the synthetic site output. The suite runs serially, so
// the port cannot collide with another journey.
const SITE_PORT = Number.parseInt(process.env.SEDGE_E2E_PWA_PORT || '5311', 10);

const OFFLINE_MESSAGE = '离线时还无法打开此页';

test('启用 PWA 后离线仍可打开预缓存外壳，缺少可选资源不影响安装', async ({
  page,
  context,
}) => {
  test.setTimeout(180_000);
  const fixture = await createPwaFixture(SITE_PORT);
  try {
    expect(
      fixture.shellUrls,
      '生成器必须产出包含应用外壳的预缓存清单',
    ).toContain('/');
    expect(fixture.criticalUrls.length).toBeGreaterThan(0);

    await page.goto(`${fixture.origin}/`, { waitUntil: 'load' });
    // The install step fetches the shell one entry at a time; the missing
    // optional script must not stop it.
    await page.waitForFunction(
      `(() => !!window.__e2eShellReady || !!window.__e2eShellError)()`,
      undefined,
      { timeout: 60_000 },
    );
    const installError = await page.evaluate(
      () =>
        (globalThis as unknown as { __e2eShellError?: string }).__e2eShellError,
    );
    expect(installError, '服务 Worker 安装必须完成').toBeFalsy();
    const cached = await page.evaluate<string[]>(
      () =>
        (globalThis as unknown as { __e2eCached?: string[] }).__e2eCached || [],
    );
    for (const url of fixture.criticalUrls)
      expect(cached, `关键外壳条目必须已预缓存：${url}`).toContain(url);
    expect(
      cached,
      '缺失的可选脚本不得进入预缓存，也不得中断安装',
    ).not.toContain('/_astro/optional-extra.js');
    expect(
      fixture.server.requests.some(
        (entry) =>
          entry.path === '/_astro/optional-extra.js' && entry.status === 404,
      ),
      '可选脚本必须真的收到 404',
    ).toBe(true);

    // --- the browser context really has no network ------------------------
    // The path below is not in the generated routing table, so the service
    // worker passes it straight to the network. A successful answer would mean
    // the offline emulation never took effect.
    await context.setOffline(true);
    const untracked = await page.evaluate(async () => {
      try {
        const response = await fetch('/probe-not-in-cache', {
          cache: 'no-store',
        });
        return { ok: response.ok, status: response.status };
      } catch (error) {
        return { ok: false, status: 0, error: String((error as Error)?.name) };
      }
    });
    expect(
      untracked.ok,
      `context.setOffline(true) 必须让未纳管请求失败：${JSON.stringify(untracked)}`,
    ).toBe(false);
    await context.setOffline(false);

    // --- the origin is really gone ----------------------------------------
    // Playwright's offline emulation does not reach service-worker requests in
    // every engine, so the offline proof is a stopped origin: no engine can
    // serve a navigation or a fetch from a closed listener.
    await fixture.server.close();
    expect(fixture.server.closed()).toBe(true);

    await page.goto(`${fixture.origin}/`, { waitUntil: 'load' });
    await expect(page.locator('#shell-title')).toHaveText('离线外壳可用');

    // A page that was never precached must fail rather than quietly appear.
    const onDemand = await page.goto(`${fixture.origin}/article/hello/`, {
      waitUntil: 'load',
    });
    expect(onDemand?.status(), '未预缓存的页面在离线时必须失败').toBe(503);
    expect(await page.locator('body').innerText()).toContain(OFFLINE_MESSAGE);

    // A second visit must still come from the cache, which is the point of a
    // precached shell rather than a single lucky read.
    await page.goto(`${fixture.origin}/`, { waitUntil: 'load' });
    await expect(page.locator('#shell-title')).toHaveText('离线外壳可用');
    expect(
      await page.evaluate(
        () =>
          (globalThis as unknown as { __e2eShellReady?: boolean })
            .__e2eShellReady === true,
      ),
      '离线时外壳页面必须真的来自缓存',
    ).toBe(true);
  } finally {
    await fixture.dispose();
  }
});

import { loadPlaywright } from '../harness/playwright-loader.ts';
import { installEvidence } from '../harness/evidence.ts';
import { TIMEOUT, useSharedSession } from '../harness/admin-ui.ts';
import { adminOrigin } from '../harness/paths.ts';
import type { Page, Route } from '../harness/playwright-api.ts';

const { test, expect } = loadPlaywright();
installEvidence(test);
useSharedSession(test);

const STUBBED_AT = '2026-02-03T04:05:06.000Z';

// A release whose targets reached a mix of terminal states. The pure helper
// already has unit coverage; what only a real browser can show is that the
// mounted component, with its own polling and grouping, does not present this
// as an ongoing publish.
const mixedTerminalRelease = {
  items: [
    {
      id: 'release-mixed',
      generation: 42,
      createdAt: STUBBED_AT,
      state: 'built',
      error: null,
      revoked: false,
      theme: null,
      cleanup: [],
      deployments: [
        {
          id: 'deployment-a',
          target: 'cloudflare-pages',
          state: 'succeeded',
          url: 'https://reader.example.com/',
          error: null,
        },
        {
          id: 'deployment-b',
          target: 'edgeone-pages',
          state: 'superseded',
          url: null,
          error: null,
        },
      ],
    },
  ],
  nextCursor: null,
  hasMore: false,
};

const stubReleases = async (page: Page) => {
  await page.route('**/api/admin/releases**', (route: Route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ data: mixedTerminalRelease }),
    }),
  );
};

test('发布目标全部进入终态后不再显示正在发布', async ({ page }) => {
  test.setTimeout(120_000);
  await stubReleases(page);
  await page.goto(`${adminOrigin}/admin/releases`, {
    waitUntil: 'domcontentloaded',
    timeout: TIMEOUT.navigation,
  });
  await page.locator('.release-list .release-header').first().waitFor({
    state: 'visible',
    timeout: TIMEOUT.navigation,
  });
  const row = page.locator('.release-list > li').first();
  await expect(row.locator('.status')).toHaveText(
    '已结束，部分目标已被后续发布替代',
  );
  await expect(row.locator('.status')).not.toContainText('正在发布');
  await expect(row.locator('.deployment-list')).toContainText('已上线');
  await expect(row.locator('.deployment-list')).toContainText(
    '已被后续发布替代',
  );
  // The mixed terminal state must not be treated as work in progress anywhere
  // on the page, including the attention filter label.
  await expect(page.locator('body')).not.toContainText('正在发布');
  // The component polls; a stubbed mixed state has to stay stable.
  await page.waitForTimeout(6000);
  await expect(row.locator('.status')).toHaveText(
    '已结束，部分目标已被后续发布替代',
  );
  await expect(page.locator('body')).not.toContainText('正在发布');
});

import { loadPlaywright } from '../harness/playwright-loader.ts';
import { installEvidence } from '../harness/evidence.ts';
import {
  SOURCE_EDITOR,
  TIMEOUT,
  createPost,
  appendToSource,
  useSharedSession,
  waitForSourceEditor,
} from '../harness/admin-ui.ts';
import { adminOrigin } from '../harness/paths.ts';
import type { Page, Route } from '../harness/playwright-api.ts';

const { test, expect } = loadPlaywright();
installEvidence(test);
useSharedSession(test);

const LOAD_FAILURE =
  '编辑器文件暂时无法加载，草稿仍保留。可先保存或下载草稿，再重新加载页面。';

test('可视化编辑器模块加载失败时回到源码视图并仍可保存', async ({ page }) => {
  test.setTimeout(180_000);
  let blocked = 0;
  await page.route('**/src/components/VisualEditor.vue*', (route: Route) => {
    blocked++;
    return route.abort('failed');
  });

  // A new article starts in the visual editor, so the failing chunk is the one
  // the page actually needs on first load.
  await page.goto(`${adminOrigin}/admin/posts/new`, {
    waitUntil: 'domcontentloaded',
    timeout: TIMEOUT.navigation,
  });
  const alert = page.locator('div.notice[role="alert"]');
  await alert.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await expect(alert).toContainText(LOAD_FAILURE);
  expect(blocked, '可视化编辑器模块必须真的加载失败').toBeGreaterThan(0);

  // The failure is reported in the editor, not as a blank page: the component
  // falls back to the already reachable source editor.
  await waitForSourceEditor(page);
  await expect(page.getByRole('button', { name: '源码' })).toHaveAttribute(
    'aria-pressed',
    'true',
  );
  await expect(
    page.locator('div.notice[role="alert"]', { hasText: '重新加载页面' }),
  ).toBeVisible();
  // The application-level "page could not be opened" banner must stay cleared,
  // because the page itself did load.
  await expect(
    page.locator('.notice[role="alert"]', { hasText: '页面暂时无法打开' }),
  ).toBeHidden();

  // Saving still works with the failed chunk in place.
  await page.locator('.title-field input').fill('模块失败后仍可写作');
  await appendToSource(page, '模块失败后的补充正文');
  const save = page.getByRole('button', { name: '保存草稿' });
  await expect(save).toBeEnabled();
  await save.click();
  await page.waitForURL(/\/admin\/posts\/[0-9a-fA-F-]{36}/, {
    timeout: TIMEOUT.navigation,
  });
  await page.waitForFunction(
    `(() => {
      const state = document.querySelector('.save-state');
      return !!state && /^已保存/.test((state.textContent || '').trim());
    })()`,
    undefined,
    { timeout: TIMEOUT.navigation },
  );
  const contentId = new URL(page.url()).pathname.split('/').pop()!;
  const stored = await page.evaluate(async (id) => {
    const response = await fetch(`/api/admin/contents/${id}`, {
      credentials: 'same-origin',
    });
    return (await response.json()).data as {
      revision: number;
      content: { body: string };
    };
  }, contentId);
  expect(stored.content.body).toContain('模块失败后的补充正文');
  expect(stored.revision).toBeGreaterThanOrEqual(1);
  // The visible body must not be a blank editor.
  expect(await page.locator(SOURCE_EDITOR).innerText()).toContain(
    '模块失败后的补充正文',
  );
});

test('源码编辑器模块加载失败时页面仍可保存并给出错误', async ({ page }) => {
  test.setTimeout(180_000);
  const contentId = await createPost(page, '源码模块失败基准', '原始正文内容');
  let blocked = 0;
  await page.route('**/src/components/CodeEditor.vue*', (route: Route) => {
    blocked++;
    return route.abort('failed');
  });
  await page.goto(`${adminOrigin}/admin/posts/${contentId}`, {
    waitUntil: 'domcontentloaded',
    timeout: TIMEOUT.navigation,
  });
  const alert = page.locator('div.notice[role="alert"]');
  await alert.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await expect(alert).toContainText(LOAD_FAILURE);
  expect(blocked, '源码编辑器模块必须真的加载失败').toBeGreaterThan(0);
  // The document the page already holds is still intact and saveable, so the
  // failure cannot cost the author their work.
  await expect(page.getByRole('button', { name: '保存草稿' })).toBeEnabled();
  const before = await page.evaluate(async (id) => {
    const response = await fetch(`/api/admin/contents/${id}`, {
      credentials: 'same-origin',
    });
    return (await response.json()).data.revision as number;
  }, contentId);
  await page.getByRole('button', { name: '保存草稿' }).click();
  await page.waitForFunction(
    `(() => {
      const state = document.querySelector('.save-state');
      return !!state && /^已保存/.test((state.textContent || '').trim());
    })()`,
    undefined,
    { timeout: TIMEOUT.navigation },
  );
  const after = await page.evaluate(async (id) => {
    const response = await fetch(`/api/admin/contents/${id}`, {
      credentials: 'same-origin',
    });
    return (await response.json()).data as {
      revision: number;
      content: { body: string };
    };
  }, contentId);
  expect(after.content.body).toContain('原始正文内容');
  expect(after.revision).toBeGreaterThanOrEqual(before);
});

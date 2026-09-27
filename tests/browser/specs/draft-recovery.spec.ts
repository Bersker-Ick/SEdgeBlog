import { loadPlaywright } from '../harness/playwright-loader.ts';
import { installEvidence } from '../harness/evidence.ts';
import {
  SOURCE_EDITOR,
  TIMEOUT,
  appendToSource,
  createPost,
  openEditor,
  readRecoveryCopies,
  useSharedSession,
  waitForSourceEditor,
} from '../harness/admin-ui.ts';
import type { Page } from '../harness/playwright-api.ts';

const { test, expect } = loadPlaywright();
installEvidence(test);
useSharedSession(test);

const WRITING_ROUTES = [
  '**/api/admin/writing/save',
  '**/api/admin/writing/operations/*',
];

// A rejected save is what leaves a page holding an unsaved copy: the editor
// pauses autosave and keeps writing its own recovery copy. Blocking the writing
// calls makes that state deterministic instead of racing the 1.2 s autosave.
const failWritingCalls = async (page: Page) => {
  for (const pattern of WRITING_ROUTES)
    await page.route(pattern, (route) =>
      route.fulfill({
        status: 503,
        contentType: 'application/json',
        body: JSON.stringify({
          error: {
            code: 'E2E_SAVE_BLOCKED',
            message: '本次保存被测试暂时阻断。',
          },
        }),
      }),
    );
};

const allowWritingCalls = async (page: Page) => {
  for (const pattern of WRITING_ROUTES) await page.unroute(pattern);
};

const waitForAutosavePaused = (page: Page) =>
  page.waitForFunction(
    `(() => {
      const state = document.querySelector('.save-state');
      return !!state && /自动保存已暂停/.test(state.textContent || '');
    })()`,
    undefined,
    { timeout: TIMEOUT.navigation },
  );

const waitForSaved = (page: Page) =>
  page.waitForFunction(
    `(() => {
      const state = document.querySelector('.save-state');
      return !!state && /^已保存/.test((state.textContent || '').trim());
    })()`,
    undefined,
    { timeout: TIMEOUT.navigation },
  );

test('两个页面同时编辑同一篇文章时各自保留未保存正文', async ({
  page,
  context,
}) => {
  test.setTimeout(180_000);
  const contentId = await createPost(page, '恢复隔离基准', '基准正文第一行');
  const editorPath = `/admin/posts/${contentId}`;

  // --- the F02 mechanism: a page opened with an opener inherits a full
  // sessionStorage snapshot, so any id read from storage could name two live
  // documents at once. The link click is a real user gesture, which is what
  // makes the browser grant the new page an opener.
  await page.evaluate((path) => {
    sessionStorage.setItem('sedge-writing-tab', 'e2e-shared-hint');
    const link = document.createElement('a');
    link.id = 'e2e-open-second';
    link.href = path;
    link.target = '_blank';
    link.rel = 'opener';
    link.textContent = '在第二个标签页打开同一篇文章';
    document.body.appendChild(link);
  }, editorPath);
  const opened = context.waitForEvent('page');
  await page.locator('#e2e-open-second').click();
  const second = (await opened) as Page;
  await second.waitForLoadState('domcontentloaded');
  expect(
    await second.evaluate(() => sessionStorage.getItem('sedge-writing-tab')),
  ).toBe('e2e-shared-hint');

  // Both pages start from the same saved revision and no pending copy, which is
  // the only state in which two live documents can hold the same article.
  await second.waitForSelector('.editor-header', {
    timeout: TIMEOUT.navigation,
  });
  await waitForSourceEditor(second);
  await failWritingCalls(page);
  await failWritingCalls(second);
  expect(await readRecoveryCopies(page, contentId)).toHaveLength(0);
  expect(await readRecoveryCopies(second, contentId)).toHaveLength(0);

  // --- each page keeps its own unsaved text -------------------------------
  await appendToSource(page, '\n页面 A 的未保存修改');
  await waitForAutosavePaused(page);
  const onlyA = await readRecoveryCopies(page, contentId);
  expect(onlyA).toHaveLength(1);
  expect(onlyA[0]!.body).toContain('页面 A 的未保存修改');

  await appendToSource(second, '\n页面 B 的未保存修改');
  await waitForAutosavePaused(second);
  const both = await readRecoveryCopies(second, contentId);
  expect(both).toHaveLength(2);
  const copyA = both.find((copy) => copy.body.includes('页面 A 的未保存修改'));
  const copyB = both.find((copy) => copy.body.includes('页面 B 的未保存修改'));
  expect(copyA, '页面 A 的恢复副本必须仍然存在').toBeTruthy();
  expect(copyB, '页面 B 必须写入自己的恢复副本').toBeTruthy();
  expect(copyA!.key).not.toBe(copyB!.key);
  expect(copyA!.producerId).not.toBe(copyB!.producerId);
  expect(copyA!.body).not.toContain('页面 B 的未保存修改');
  expect(copyB!.body).not.toContain('页面 A 的未保存修改');

  // --- saving in page A must not remove page B's copy --------------------
  await allowWritingCalls(page);
  await page.getByRole('button', { name: '保存草稿' }).click();
  await waitForSaved(page);
  const afterSave = await readRecoveryCopies(page, contentId);
  expect(
    afterSave.map((copy) => copy.key),
    '页面 A 保存后只应剩下页面 B 的副本',
  ).toEqual([copyB!.key]);
  expect(afterSave[0]!.body).toContain('页面 B 的未保存修改');

  // --- page A cannot delete a copy another page still owns ---------------
  // A fresh load of a page that finds a pending copy goes straight into the
  // recovery prompt, so the choice list is already open.
  await openEditor(page, editorPath);
  const prompt = page.locator('div.notice select');
  await prompt.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await expect(
    prompt.locator('option', { hasText: '其他页面副本' }),
  ).toHaveCount(1);
  await page.getByRole('button', { name: '丢弃所选副本' }).click();
  // The refusal is observable in storage: a page must not be able to remove a
  // copy another live document is still writing. (The explanatory warning the
  // component sets is immediately cleared again by its own recovery watcher, so
  // the stored copy is the reliable signal; see docs/browser-e2e.md.)
  await expect(page.locator('div.notice select')).toBeHidden();
  expect(
    (await readRecoveryCopies(page, contentId)).map((copy) => copy.key),
    '丢弃别的页面的副本必须被拒绝',
  ).toEqual([copyB!.key]);
  expect(copyB!.body).toContain('页面 B 的未保存修改');

  // --- a reload still finds the copy that page wrote ---------------------
  await second.reload({ waitUntil: 'domcontentloaded' });
  await second.waitForSelector('.editor-header', {
    timeout: TIMEOUT.navigation,
  });
  const beforeRestore = await readRecoveryCopies(second, contentId);
  expect(beforeRestore).toHaveLength(1);
  expect(beforeRestore[0]!.body).toContain('页面 B 的未保存修改');
  const secondPrompt = second.locator('div.notice select');
  await secondPrompt.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  expect(await secondPrompt.locator('option').allTextContents()).toHaveLength(
    1,
  );
  await second.getByRole('button', { name: '恢复编辑' }).click();
  await waitForSourceEditor(second);
  const restored = await second.locator(SOURCE_EDITOR).innerText();
  expect(restored.match(/页面 B 的未保存修改/g) || []).toHaveLength(1);
  expect(restored).toContain('基准正文第一行');
});

import { loadPlaywright } from '../harness/playwright-loader.ts';
import { installEvidence } from '../harness/evidence.ts';
import {
  SOURCE_EDITOR,
  TIMEOUT,
  openSourceEditor,
  readRecoveryCopies,
  useSharedSession,
  waitForSourceEditor,
} from '../harness/admin-ui.ts';
import { adminOrigin } from '../harness/paths.ts';

const { test, expect } = loadPlaywright();
installEvidence(test);
useSharedSession(test);

const COMPOSED = '中文输入';
const countOf = (haystack: string, needle: string) =>
  haystack.split(needle).length - 1;

/**
 * A half-typed composition must never reach storage. Engines differ in where
 * the composition sequence comes from, but none of them may persist a proper
 * prefix of the composed text unless the complete text follows it.
 */
function expectNoPartialComposition(body: string, label: string) {
  for (let start = 0; start <= body.length; start++)
    for (let size = 1; size < COMPOSED.length; size++)
      if (body.startsWith(COMPOSED.slice(0, size), start))
        expect(
          body.startsWith(COMPOSED, start),
          `${label} 不得留下半截组合文字：${JSON.stringify(
            COMPOSED.slice(0, size),
          )}`,
        ).toBe(true);
}

test('组合输入只提交一次已组合文字并保留自动保存结果', async ({ page }) => {
  test.setTimeout(180_000);
  await page.goto(`${adminOrigin}/admin/posts/new`, {
    waitUntil: 'domcontentloaded',
    timeout: TIMEOUT.navigation,
  });
  await page.locator('.title-field input').fill('输入法往返');
  await openSourceEditor(page);
  await waitForSourceEditor(page);
  // The document starts empty, so the insertion point of the composition cannot
  // depend on where a click happened to land.
  await page.locator(SOURCE_EDITOR).click();
  expect((await page.locator(SOURCE_EDITOR).innerText()).trim()).toBe('');

  // Record the composition sequence the browser really produces. The journey
  // then adds its own composition events, because Chromium and WebKit do not
  // run a composition for programmatic text input while Firefox does; either
  // way a composition must be observed around the inserted text.
  await page.evaluate(() => {
    const log: string[] = [];
    const target = document.querySelector('.cm-content');
    if (!target) return;
    for (const name of ['compositionstart', 'beforeinput', 'compositionend'])
      target.addEventListener(
        name,
        (event) => {
          log.push(`${name}:${(event as CompositionEvent).data ?? ''}`);
        },
        true,
      );
    (
      window as unknown as { __e2eCompositionLog: string[] }
    ).__e2eCompositionLog = log;
  });

  await page.evaluate(() => {
    document
      .querySelector('.cm-content')
      ?.dispatchEvent(
        new CompositionEvent('compositionstart', { data: '', bubbles: true }),
      );
  });
  await page.keyboard.insertText(COMPOSED);
  const inFlight = await readRecoveryCopies(page, 'new-post');
  expect(inFlight.length, '编辑中必须存在恢复副本').toBeGreaterThan(0);
  expectNoPartialComposition(inFlight[0]!.body, '组合进行中的恢复副本');

  await page.evaluate((composed) => {
    const target = document.querySelector('.cm-content');
    target?.dispatchEvent(
      new CompositionEvent('compositionupdate', {
        data: composed,
        bubbles: true,
      }),
    );
    target?.dispatchEvent(
      new CompositionEvent('compositionend', { data: composed, bubbles: true }),
    );
  }, COMPOSED);
  const save = page.getByRole('button', { name: '保存草稿' });
  await expect(save).toBeEnabled();

  const compositionLog = await page.evaluate<string[]>(
    () =>
      (window as unknown as { __e2eCompositionLog?: string[] })
        .__e2eCompositionLog || [],
  );
  const start = compositionLog.findIndex((entry) =>
    entry.startsWith('compositionstart'),
  );
  const inserted = compositionLog.findIndex((entry) =>
    entry.startsWith('beforeinput'),
  );
  const end = compositionLog.lastIndexOf(
    compositionLog.find((entry) => entry.startsWith('compositionend')) || '',
  );
  expect(
    start,
    `必须真的发生一次组合输入：${compositionLog.join(' → ')}`,
  ).toBeGreaterThanOrEqual(0);
  expect(inserted).toBeGreaterThan(start);
  expect(end).toBeGreaterThan(inserted);

  const editor = await page.locator(SOURCE_EDITOR).innerText();
  expect(countOf(editor, COMPOSED), '编辑器正文只能出现一次已组合文字').toBe(1);

  // The recovery copy and the autosave must both carry the composed text once.
  const afterComposition = await readRecoveryCopies(page, 'new-post');
  expectNoPartialComposition(afterComposition[0]!.body, '组合结束后的恢复副本');
  expect(countOf(afterComposition[0]!.body, COMPOSED)).toBe(1);

  // Autosave must deliver the composed text, exactly once, to the server.
  await page.waitForURL(/\/admin\/posts\/[0-9a-fA-F-]{36}/, {
    timeout: TIMEOUT.navigation,
  });
  const contentId = new URL(page.url()).pathname.split('/').pop()!;
  await page.waitForFunction(
    `(() => {
      const state = document.querySelector('.save-state');
      return !!state && /^已保存/.test((state.textContent || '').trim());
    })()`,
    undefined,
    { timeout: TIMEOUT.navigation },
  );
  const stored = await page.evaluate(async (id) => {
    const response = await fetch(`/api/admin/contents/${id}`, {
      credentials: 'same-origin',
    });
    return (await response.json()).data.content.body as string;
  }, contentId);
  expect(countOf(stored, COMPOSED), '服务器正文只能保存一次已组合文字').toBe(1);
  expect(stored.trim()).toBe(COMPOSED);
});

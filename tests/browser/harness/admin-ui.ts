import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import {
  adminOrigin,
  artifactsRoot,
  ownerPassword,
  ownerUsername,
} from './paths.ts';
import type { BrowserContext, Page, TestType } from './playwright-api.ts';

export const TIMEOUT = {
  action: 15_000,
  navigation: 45_000,
} as const;

export const SOURCE_EDITOR = '.cm-content';

const sessionPath = join(artifactsRoot, 'session.json');

interface SharedSession {
  name: string;
  value: string;
}

/**
 * Give every context the session the run opened through the real login route.
 *
 * The cookie is HttpOnly, so a page cannot mint it; it is injected the way a
 * returning browser would carry it, and the identity it resolves to is asserted
 * before the journey continues.
 */
export async function attachSharedSession(
  context: BrowserContext,
): Promise<void> {
  let session: SharedSession;
  try {
    session = JSON.parse(await readFile(sessionPath, 'utf8')) as SharedSession;
  } catch (error) {
    throw new Error(
      'the shared browser session is missing; the Playwright global setup must ' +
        'run before any journey. Underlying error: ' +
        String((error as Error)?.message ?? error),
    );
  }
  await context.addCookies([
    {
      name: session.name,
      value: session.value,
      url: adminOrigin,
      httpOnly: true,
      sameSite: 'Strict',
    },
  ]);
}

/** Register the shared session on a spec module. */
export function useSharedSession(test: TestType): TestType {
  test.beforeEach(async ({ context, page }) => {
    await attachSharedSession(context);
    await page.goto(`${adminOrigin}/admin/`, {
      waitUntil: 'domcontentloaded',
      timeout: TIMEOUT.navigation,
    });
    await page.waitForSelector('.sidebar', { timeout: TIMEOUT.navigation });
  });
  return test;
}

export async function signIn(page: Page): Promise<void> {
  await page.goto(`${adminOrigin}/admin/`, { waitUntil: 'domcontentloaded' });
  const username = page.locator('input[autocomplete="username webauthn"]');
  await username.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await username.fill(ownerUsername);
  await page.locator('input[type="password"]').fill(ownerPassword);
  await page.getByRole('button', { name: '登录' }).click();
  await page.waitForSelector('.app-shell', { timeout: TIMEOUT.navigation });
  await page.waitForSelector('.sidebar', { timeout: TIMEOUT.navigation });
}

export async function waitForSourceEditor(page: Page): Promise<void> {
  await page.waitForSelector(SOURCE_EDITOR, { timeout: TIMEOUT.navigation });
}

/**
 * A new article opens in the visual editor, so the source editor has to be
 * selected through the real mode switch before the markdown surface exists.
 */
export async function openSourceEditor(page: Page): Promise<void> {
  if (await page.locator(SOURCE_EDITOR).count()) {
    await waitForSourceEditor(page);
    return;
  }
  const source = page.getByRole('button', { name: '源码' });
  await source.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await source.click({ timeout: TIMEOUT.action });
  await waitForSourceEditor(page);
}

/**
 * Append text at the end of the markdown source.
 *
 * Two engine behaviours are handled explicitly rather than by trial and error:
 * clicking the middle of the surface would land the caret inside the existing
 * text, and WebKit drops everything after a newline inside a single
 * programmatic text insertion, so line breaks are pressed as real keys.
 */
export async function appendToSource(page: Page, text: string): Promise<void> {
  await openSourceEditor(page);
  await page.locator(SOURCE_EDITOR).click();
  await page.keyboard.press('ControlOrMeta+End');
  let rest = text;
  while (rest.startsWith('\n')) {
    await page.keyboard.press('Enter');
    rest = rest.slice(1);
  }
  if (rest) await page.keyboard.insertText(rest);
}

const isWritingCall = (url: string) =>
  url.includes('/api/admin/writing/save') ||
  url.includes('/api/admin/writing/operations/');

/**
 * Click 保存草稿 and wait for the real writing call to settle plus the header
 * to report a clean save. Waiting on the response removes the race that
 * otherwise reads the previous save's state.
 */
export async function saveDraft(page: Page): Promise<void> {
  const settled = page.waitForResponse(
    (response) => isWritingCall(response.url()),
    { timeout: TIMEOUT.navigation },
  );
  await page
    .getByRole('button', { name: '保存草稿' })
    .click({ timeout: TIMEOUT.action });
  await settled;
  await page.waitForFunction(
    `(() => {
      const state = document.querySelector('.save-state');
      return !!state && /^已保存/.test((state.textContent || '').trim());
    })()`,
    undefined,
    { timeout: TIMEOUT.navigation },
  );
}

export async function openEditor(page: Page, path: string): Promise<void> {
  await page.goto(`${adminOrigin}${path}`, {
    waitUntil: 'domcontentloaded',
    timeout: TIMEOUT.navigation,
  });
  await page.waitForSelector('.editor-header', { timeout: TIMEOUT.navigation });
}

/** Create a saved post and return its id; the editor replaces its own route. */
export async function createPost(
  page: Page,
  title: string,
  body: string,
): Promise<string> {
  await openEditor(page, '/admin/posts/new');
  const titleField = page.locator('.title-field input');
  await titleField.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await titleField.fill(title);
  await appendToSource(page, body);
  await saveDraft(page);
  await page.waitForURL(/\/admin\/posts\/[0-9a-fA-F-]{36}/, {
    timeout: TIMEOUT.navigation,
  });
  return new URL(page.url()).pathname.split('/').pop()!;
}

export interface FilePickerNeutralized {
  present: boolean;
  reason: string;
}

/**
 * The workbench streams a large download straight to disk when the browser
 * exposes the File System Access API. Headless Chromium exposes the API but has
 * no file dialog, so `showSaveFilePicker()` always rejects with AbortError and
 * the request is never issued. Removing the capability makes the journey drive
 * the same `download()` helper through its in-memory fallback, which still
 * performs the real authenticated request, reads the structured error body and
 * renders the challenge. Nothing is skipped: the capability's presence is
 * recorded so the adaptation is visible in the run output.
 */
export async function withoutFilePicker(
  page: Page,
): Promise<FilePickerNeutralized> {
  return page.evaluate(() => {
    const target = globalThis as unknown as Record<string, unknown>;
    const present = typeof target.showSaveFilePicker === 'function';
    if (present) delete target.showSaveFilePicker;
    return {
      present,
      reason: present
        ? '浏览器暴露了 showSaveFilePicker，但无头环境没有文件对话框，会直接以 AbortError 结束下载。'
        : '该引擎不提供 showSaveFilePicker，下载本来就走内存回退路径。',
    };
  });
}

export interface RecoveryCopy {
  key: string;
  producerId: string;
  body: string;
  title: string;
  updatedAt: string;
  pending: unknown;
}

/**
 * Read every local recovery copy of one content id exactly as the browser holds
 * it. The key layout is `sedge-writing-v1:<owner>:<contentId>:<instanceId>`,
 * which is the per-document isolation the journeys assert on.
 */
export async function readRecoveryCopies(
  page: Page,
  contentId: string,
): Promise<RecoveryCopy[]> {
  return page.evaluate((id) => {
    const out: RecoveryCopy[] = [];
    for (let index = 0; index < localStorage.length; index++) {
      const key = localStorage.key(index);
      if (key === null) continue;
      // Key layout: sedge-writing-v1:<owner>:<contentId>:<instanceId>, where the
      // third part is percent-encoded, so its colon is not a separator.
      const parts = key.split(':');
      if (parts[0] !== 'sedge-writing-v1') continue;
      let decoded: string;
      try {
        decoded = decodeURIComponent(parts.slice(2).join(':'));
      } catch {
        continue;
      }
      if (!decoded.startsWith(id + ':')) continue;
      let value: Record<string, unknown>;
      try {
        value = JSON.parse(localStorage.getItem(key) || '');
      } catch {
        continue;
      }
      const content = (value.content || {}) as Record<string, unknown>;
      out.push({
        key,
        producerId: String(value.producerId || ''),
        body: String(content.body || ''),
        title: String(content.title || ''),
        updatedAt: String(value.updatedAt || ''),
        pending: value.pending || null,
      });
    }
    return out;
  }, contentId);
}

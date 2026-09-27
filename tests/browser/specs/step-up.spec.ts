import { loadPlaywright } from '../harness/playwright-loader.ts';
import { installEvidence } from '../harness/evidence.ts';
import {
  TIMEOUT,
  useSharedSession,
  withoutFilePicker,
} from '../harness/admin-ui.ts';
import { ageStepUp } from '../harness/step-up.ts';
import { adminOrigin, ownerPassword } from '../harness/paths.ts';
import type { Page } from '../harness/playwright-api.ts';

const { test, expect } = loadPlaywright();
installEvidence(test);
useSharedSession(test);

const readStructuredError = (page: Page, path: string) =>
  page.evaluate(async (target) => {
    const response = await fetch(target, {
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
    });
    return {
      status: response.status,
      body: await response.json(),
    };
  }, path);

test('备份下载的二次验证往返：错误码、验证入口与返回原页面', async ({
  page,
  context,
}) => {
  test.setTimeout(180_000);
  await page.goto(`${adminOrigin}/admin/backups`, {
    waitUntil: 'domcontentloaded',
    timeout: TIMEOUT.navigation,
  });
  await page.waitForSelector('h1', { timeout: TIMEOUT.navigation });
  await expect(page.locator('h1')).toHaveText('备份与导出');

  // A backup must exist before its download can be challenged.
  const created = page.waitForResponse(
    (response) =>
      response.url().endsWith('/api/admin/backups') &&
      response.request().method() === 'POST',
    { timeout: TIMEOUT.navigation },
  );
  await page.getByRole('button', { name: '创建备份' }).click();
  expect((await created).status()).toBe(201);
  await expect(
    page.locator('td button', { hasText: '下载备份' }).first(),
  ).toBeVisible({ timeout: TIMEOUT.navigation });

  // A real download request from the page, carrying the session cookie, must be
  // refused with the structured STEP_UP_REQUIRED body once the step-up window
  // has aged out.
  await ageStepUp(context);
  const backupId = await page.evaluate(async () => {
    const response = await fetch('/api/admin/backups', {
      credentials: 'same-origin',
    });
    return ((await response.json()).data as { id: string }[])[0]!.id;
  });
  const download = await readStructuredError(
    page,
    `/api/admin/backups/${backupId}`,
  );
  expect(download.status).toBe(403);
  expect((download.body as { error?: { code?: string } }).error?.code).toBe(
    'STEP_UP_REQUIRED',
  );

  // The workbench download button goes through the same path and must surface
  // the challenge with its verification entry.
  const picker = await withoutFilePicker(page);
  console.log(
    `[e2e] 文件直写能力：${picker.present ? '已中和' : '本引擎不存在'} · ${picker.reason}`,
  );
  await page.locator('td button', { hasText: '下载备份' }).first().click();
  const alert = page.locator('div.notice.error[role="alert"]');
  await alert.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await expect(alert).toContainText('请先验证当前登录方式，再进行此操作');
  const verifyLink = alert.getByRole('link', { name: '验证身份后继续' });
  await expect(verifyLink).toBeVisible();
  // returnTo carries the router path, which excludes the /admin base; the link
  // therefore resolves back to the workbench page it came from.
  expect(await verifyLink.getAttribute('href')).toBe(
    '/admin/security?returnTo=/backups',
  );

  await verifyLink.click();
  await page.waitForURL(/\/admin\/security/, { timeout: TIMEOUT.navigation });
  expect(new URL(page.url()).searchParams.get('returnTo')).toBe('/backups');

  // Complete the round trip: a real password verification refreshes the window.
  const stepUp = page.locator('section', { hasText: '验证身份' }).first();
  const password = stepUp.locator('input[type="password"]');
  await password.waitFor({ state: 'visible', timeout: TIMEOUT.navigation });
  await password.fill(ownerPassword);
  await stepUp.getByRole('button', { name: '验证', exact: true }).click();
  await expect(
    stepUp.locator('[role="status"]', { hasText: '已验证' }),
  ).toBeVisible({
    timeout: TIMEOUT.navigation,
  });
  const back = stepUp.getByRole('link', { name: '返回继续操作' });
  await expect(back).toBeVisible();
  await back.click();
  await page.waitForURL(/\/admin\/backups/, { timeout: TIMEOUT.navigation });

  // The same download now succeeds, which is what makes this a round trip
  // rather than a dead-end error page.
  const finished = page.waitForEvent('download', {
    timeout: TIMEOUT.navigation,
  });
  await page.locator('td button', { hasText: '下载备份' }).first().click();
  const file = (await finished) as { suggestedFilename(): string };
  expect(file.suggestedFilename()).toMatch(/^sedgeblog-.*\.tar\.gz$/);
  await expect(
    page.locator('[role="status"]', { hasText: '已保存' }),
  ).toBeVisible({
    timeout: TIMEOUT.navigation,
  });
});

import { loadPlaywright } from '../harness/playwright-loader.ts';
import { installEvidence } from '../harness/evidence.ts';
import { signIn } from '../harness/admin-ui.ts';

const { test, expect } = loadPlaywright();
installEvidence(test);

test('真实浏览器能够登录工作台并读取会话', async ({ page }) => {
  test.setTimeout(90_000);
  await signIn(page);
  await expect(page.locator('.account span')).toHaveText('e2e-owner');
  const session = await page.evaluate<{ role: string; username: string }>(
    `fetch('/api/admin/session', { credentials: 'same-origin' })
       .then((response) => response.json())
       .then((payload) => payload.data)`,
  );
  expect(session.username).toBe('e2e-owner');
  expect(session.role).toBe('owner');
});

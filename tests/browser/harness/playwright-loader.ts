import { createRequire } from 'node:module';
import type { PlaywrightTest } from './playwright-api.ts';

const require = createRequire(import.meta.url);

/**
 * Resolve @playwright/test synchronously and only from inside a spec file.
 *
 * Nothing else in the repository imports this module, so `npm test`,
 * `npm run verify` and `npx tsc --noEmit` are unaffected when Playwright is
 * absent. When a spec does run without the package, the failure names the
 * missing dependency instead of quietly skipping the journey.
 */
export function loadPlaywright(): PlaywrightTest {
  let module: PlaywrightTest;
  try {
    module = require('@playwright/test') as PlaywrightTest;
  } catch (error) {
    throw new Error(
      'This browser suite needs the Playwright test runner. Add ' +
        '"@playwright/test" to devDependencies, run `npm install`, then ' +
        '`npx playwright install --with-deps chromium webkit firefox`. ' +
        'Underlying error: ' +
        String((error as Error)?.message ?? error),
    );
  }
  if (!module?.test || !module?.expect)
    throw new Error(
      '@playwright/test did not export test/expect; the installed version is not usable by this suite.',
    );
  return module;
}

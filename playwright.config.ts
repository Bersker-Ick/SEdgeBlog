import { defineConfig } from '@playwright/test';
import {
  adminOrigin,
  adminPort,
  artifactsRoot,
  corePort,
} from './tests/browser/harness/paths.ts';
import { cleanEnvironment } from './tests/browser/harness/instance.ts';

const engines = (process.env.SEDGE_E2E_ENGINES || 'chromium')
  .split(',')
  .map((value) => value.trim())
  .filter(Boolean);

export default defineConfig({
  testDir: './tests/browser/specs',
  // Traces, screenshots and the summary live under .local/, so no artifact can
  // become a commit candidate or be classified as repository output.
  outputDir: `${artifactsRoot}/test-results`,
  globalSetup: './tests/browser/harness/global-setup.ts',
  // One shared SQLite instance, one service-worker fixture directory and fixed
  // loopback ports: the journeys must run one at a time to stay deterministic.
  fullyParallel: false,
  workers: 1,
  forbidOnly: !!process.env.CI,
  // A trace is recorded on the first retry, so a flaky journey stays
  // investigable without paying for a trace on every green run.
  retries: 1,
  timeout: 120_000,
  expect: { timeout: 15_000 },
  reporter: [
    ['list'],
    ['./tests/browser/harness/engine-reporter.ts', { engines: [...engines] }],
  ],
  use: {
    baseURL: adminOrigin,
    trace: 'on-first-retry',
    screenshot: 'off',
    video: 'off',
    actionTimeout: 15_000,
    navigationTimeout: 45_000,
    // The PWA journey needs a real service worker; nothing else registers one.
    serviceWorkers: 'allow',
  },
  projects: engines.map((name) => ({ name, use: { browserName: name } })),
  webServer: [
    {
      // apps/server/src/index.ts, the entry `npm run dev` runs, without the
      // file watcher. Only the database location and the disabled background
      // worker differ from a developer's own `npm run dev`.
      command: 'npx tsx apps/server/src/index.ts',
      cwd: process.cwd(),
      url: `http://127.0.0.1:${corePort}/health`,
      reuseExistingServer: false,
      timeout: 120_000,
      env: {
        ...cleanEnvironment(),
        HOST: '127.0.0.1',
        PORT: String(corePort),
      },
    },
    {
      // `npm run dev:admin`, with the port pinned so a busy 5173 fails loudly
      // instead of silently moving the workbench out of reach.
      command: `npm run dev -w @sedge/admin -- --port ${adminPort} --strictPort`,
      cwd: process.cwd(),
      url: adminOrigin,
      reuseExistingServer: false,
      timeout: 180_000,
      env: { ...process.env, FORCE_COLOR: '0' } as Record<string, string>,
    },
  ],
});

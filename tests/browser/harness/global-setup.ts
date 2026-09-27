import { mkdir, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { join } from 'node:path';
import {
  artifactsRoot,
  coreOrigin,
  ownerPassword,
  ownerUsername,
} from './paths.ts';
import { seedInstance } from './instance.ts';

const require = createRequire(import.meta.url);

export const sessionPath = join(artifactsRoot, 'session.json');

/**
 * Open exactly one session through the real login route.
 *
 * The security layer rate-limits authentication attempts per account and per
 * network, so a suite that logs in once per journey would eventually be refused
 * for reasons that have nothing to do with the browser. One real login, shared
 * by every context, keeps the matrix run inside the server's own limits; the
 * login form itself is still driven end to end by the session journey.
 */
async function openSharedSession() {
  // The core is started by the configuration's web server. Retrying briefly
  // keeps the suite independent of whether the runner starts that server before
  // or after this setup, while a genuinely unreachable core still fails loudly.
  const deadline = Date.now() + 30_000;
  let lastError: string;
  for (;;) {
    try {
      return await loginOnce();
    } catch (error) {
      lastError = String((error as Error)?.message ?? error);
      if (Date.now() >= deadline)
        throw new Error(
          `could not open the shared browser session at ${coreOrigin}: ${lastError}`,
        );
      await new Promise((done) => setTimeout(done, 250));
    }
  }

  async function loginOnce() {
    const response = await fetch(`${coreOrigin}/api/auth/login`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Origin: coreOrigin,
        Accept: 'application/json',
      },
      body: JSON.stringify({
        username: ownerUsername,
        password: ownerPassword,
      }),
    });
    if (!response.ok) throw new Error(`login answered HTTP ${response.status}`);
    const cookie = response.headers
      .getSetCookie?.()
      .find((entry) => entry.startsWith('sedge_session='));
    if (!cookie)
      throw new Error('the login response carried no sedge_session cookie');
    const [, value] = /^sedge_session=([^;]*)/.exec(cookie) ?? [];
    if (!value) throw new Error('the sedge_session cookie had no value');
    await writeFile(
      sessionPath,
      JSON.stringify({ name: 'sedge_session', value }, null, 2) + '\n',
      { mode: 0o600 },
    );
    return value;
  }
}

/**
 * Prepare the disposable instance and prove, before any journey runs, that
 * every engine the configuration selected can really launch a browser.
 *
 * A browser that cannot start is a hard failure here, not a skipped test: an
 * engine that silently does not run must never be reported as a pass.
 */
async function globalSetup(config: {
  projects?: { name: string }[];
}): Promise<void> {
  await mkdir(artifactsRoot, { recursive: true });
  await seedInstance();
  let playwright: {
    [name: string]: {
      launch(): Promise<{ version(): string; close(): Promise<void> }>;
    };
  };
  try {
    playwright = require('@playwright/test') as typeof playwright;
  } catch (error) {
    throw new Error(
      'Browser E2E needs the Playwright test runner. Add "@playwright/test" ' +
        'to devDependencies, run `npm install`, then `npx playwright install ' +
        '--with-deps chromium webkit firefox`. Underlying error: ' +
        String((error as Error)?.message ?? error),
    );
  }
  const requested =
    process.env.SEDGE_E2E_ENGINES?.split(',')
      .map((value) => value.trim())
      .filter(Boolean) ??
    (config.projects ?? []).map((project) => project.name);
  const versions: Record<string, string> = {};
  for (const engine of requested) {
    const type = playwright[engine];
    if (!type)
      throw new Error(
        `unknown Playwright engine "${engine}"; expected one of chromium, webkit, firefox`,
      );
    let browser: { version(): string; close(): Promise<void> };
    try {
      browser = await type.launch();
    } catch (error) {
      throw new Error(
        `engine "${engine}" could not launch a real browser. Run ` +
          '`npx playwright install --with-deps ' +
          requested.join(' ') +
          '`. The suite fails here on purpose instead of skipping. ' +
          'Underlying error: ' +
          String((error as Error)?.message ?? error),
      );
    }
    versions[engine] = browser.version();
    await browser.close();
  }
  await writeFile(
    join(artifactsRoot, 'engines.json'),
    JSON.stringify(versions, null, 2) + '\n',
  );
  console.log(
    `[e2e] 真实引擎已验证：${Object.entries(versions)
      .map(([engine, version]) => `${engine} ${version}`)
      .join('、')}`,
  );
  await openSharedSession();
  console.log(
    '[e2e] 已通过真实登录接口建立一个共享会话（登录限流内的最小次数）。',
  );
}

export default globalSetup;

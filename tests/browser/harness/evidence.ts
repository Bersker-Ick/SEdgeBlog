import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { artifactsRoot } from './paths.ts';
import { redactCookie, redactText, redactUrl, redactValue } from './redact.ts';
import type { Page, Request, TestInfo, TestType } from './playwright-api.ts';

export interface NetworkEntry {
  at: number;
  method: string;
  url: string;
  status?: number;
}

export type NetworkLog = NetworkEntry[] & { startedAt?: number };

// Playwright hands the same Page object to beforeEach and afterEach, so the log
// for a test is reachable without threading a fixture through every spec.
const logs = new WeakMap<Page, NetworkLog>();

/**
 * Record request/response lines for a page. Only method, redacted URL and
 * status are kept: request and response bodies carry article text, tokens and
 * session material that must not reach an artifact file.
 */
export function instrument(page: Page, limit = 400): NetworkLog {
  const log: NetworkLog = [] as NetworkEntry[] as NetworkLog;
  log.startedAt = Date.now();
  const push = (entry: NetworkEntry) => {
    log.push(entry);
    if (log.length > limit) log.splice(0, log.length - limit);
  };
  page.on('request', (raw: unknown) => {
    const request = raw as Request;
    push({
      at: Date.now() - (log.startedAt ?? Date.now()),
      method: request.method(),
      url: redactUrl(request.url()),
    });
  });
  page.on('response', (raw: unknown) => {
    const response = raw as {
      url(): string;
      status(): number;
    };
    const url = redactUrl(response.url());
    for (let index = log.length - 1; index >= 0; index--)
      if (log[index]!.url === url && log[index]!.status === undefined) {
        log[index]!.status = response.status();
        return;
      }
  });
  logs.set(page, log);
  return log;
}

const slug = (value: string) =>
  value
    .replace(/[^\p{L}\p{N}]+/gu, '-')
    .replace(/^-|-$/g, '')
    .slice(0, 60);

/** Where a failing test leaves its screenshot and redacted snapshot. */
export function evidenceDirectory(
  engine: string,
  title: string,
  retry: number,
): string {
  return join(
    artifactsRoot,
    slug(engine),
    `${slug(title)}${retry ? `-retry${retry}` : ''}`,
  );
}

// Playwright exposes the test path as a method on a reporter TestCase and as a
// property on a fixture TestInfo; accept either so evidence is always written.
const titlePathOf = (info: { titlePath?: unknown; title?: string }): string[] =>
  (typeof info.titlePath === 'function'
    ? (info.titlePath as () => string[])()
    : (info.titlePath as string[] | undefined)) ?? [info.title ?? 'unknown'];

async function captureFailureEvidence(
  page: Page,
  info: TestInfo,
  log: NetworkLog,
): Promise<string | null> {
  if (info.status === 'passed') return null;
  const directory = evidenceDirectory(
    info.project.name,
    titlePathOf(info).join(' > '),
    info.retry,
  );
  await mkdir(directory, { recursive: true });
  try {
    await writeFile(
      join(directory, 'screenshot.png'),
      await page.screenshot({
        fullPage: true,
      }),
    );
  } catch (error) {
    await writeFile(
      join(directory, 'screenshot-error.txt'),
      `screenshot unavailable: ${String((error as Error)?.message ?? error)}\n`,
    );
  }
  let storageError: string | null = null;
  const read = async (
    name: 'localStorage' | 'sessionStorage',
  ): Promise<Record<string, string | null>> => {
    try {
      return await page.evaluate<Record<string, string | null>>((area) => {
        const store: Storage =
          area === 'localStorage' ? window.localStorage : window.sessionStorage;
        const out: Record<string, string | null> = {};
        for (let index = 0; index < store.length; index++) {
          const key = store.key(index);
          if (key !== null) out[key] = store.getItem(key);
        }
        return out;
      }, name);
    } catch (error) {
      storageError = String((error as Error)?.message ?? error);
      return {};
    }
  };
  const localStorage = await read('localStorage');
  const sessionStorage = await read('sessionStorage');
  let cookies: unknown[] = [];
  try {
    cookies = (await page.context().cookies()).map(redactCookie);
  } catch {
    cookies = [];
  }
  const report = {
    engine: info.project.name,
    test: titlePathOf(info).join(' > '),
    retry: info.retry,
    url: redactUrl(page.url()),
    failure: redactText(info.error?.message ?? '', 600),
    network: log,
    storage: {
      localStorage: Object.fromEntries(
        Object.entries(localStorage).map(([key, value]) => [
          key,
          redactValue(value),
        ]),
      ),
      sessionStorage: Object.fromEntries(
        Object.entries(sessionStorage).map(([key, value]) => [
          key,
          redactValue(value),
        ]),
      ),
      ...(storageError ? { error: storageError } : {}),
    },
    cookies,
  };
  const body = JSON.stringify(report, null, 2) + '\n';
  await writeFile(join(directory, 'network-and-storage.json'), body);
  try {
    await info.attach('network-and-storage', {
      body,
      contentType: 'application/json',
    });
  } catch {
    // Attaching is a convenience for the HTML report; the file on disk is the
    // auditable artifact and must be written even when attaching fails.
  }
  return directory;
}

/**
 * Register the shared evidence behaviour on a spec module: every failing test
 * leaves a screenshot plus a redacted network and storage snapshot under
 * .local/e2e-artifacts/. A passing test writes nothing.
 */
export function installEvidence(test: TestType): TestType {
  test.beforeEach(async ({ page, context }) => {
    instrument(page);
    // A journey that opens a second page needs that page recorded too, or the
    // network record would be missing half of what the test did.
    context.on('page', (opened: Page) => {
      if (opened !== page) instrument(opened);
    });
  });
  test.afterEach(async ({ page }, info) => {
    const log = logs.get(page);
    if (log) await captureFailureEvidence(page, info, log);
  });
  return test;
}

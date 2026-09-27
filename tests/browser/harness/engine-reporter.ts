import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { artifactsRoot } from './paths.ts';
import { evidenceDirectory } from './evidence.ts';
import type { EngineSummary, SuiteSummary } from './summary.ts';
import { renderSummary, statusFor, writeSummary } from './summary.ts';

interface TestCase {
  title: string;
  titlePath?: unknown;
  project?: { name?: string };
  parent?: { project?: () => { name?: string } | undefined };
  outcome(): string | undefined;
}

interface TestResult {
  status?: string;
  retry?: number;
  duration?: number;
  error?: { message?: string } | null;
}

interface ReporterOptions {
  /** Engines the configuration asked for; a missing one is reported as failed. */
  engines?: string[];
}

/**
 * Collect per-engine pass/fail counts and print a PASS/FAIL block.
 *
 * This reporter is what makes the real-browser layer distinguishable from the
 * DOM component tests and the API smokes: only results from a launched browser
 * are counted, a test that only passed after a retry is reported as flaky rather
 * than passed, and a configured engine that produced no result at all is
 * reported as a failure instead of disappearing.
 */
class BrowserEngineReporter {
  private readonly rows = new Map<
    string,
    Map<string, EngineSummary['tests'][number]>
  >();
  private readonly expected = new Set<string>();

  constructor(options: ReporterOptions = {}) {
    for (const engine of options.engines ?? []) this.expected.add(engine);
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    // The reporter API exposes the project through the owning suite, not on
    // the test case itself.
    const engine =
      test.project?.name ?? test.parent?.project?.()?.name ?? 'unknown';
    const title = (
      typeof test.titlePath === 'function'
        ? (test.titlePath as () => string[])()
        : ((test.titlePath as string[] | undefined) ?? [test.title])
    )
      .filter(Boolean)
      .join(' > ');
    const status = statusFor(test.outcome(), result.retry ?? 0);
    const tests = this.rows.get(engine) ?? new Map();
    this.rows.set(engine, tests);
    const previous = tests.get(title);
    if (
      previous &&
      (previous.status === 'flaky' || previous.status === 'passed')
    )
      return;
    tests.set(title, {
      title,
      status,
      durationMs: Math.round(result.duration ?? 0),
      retries: result.retry ?? 0,
      // A test that only passed on a retry keeps the message from the attempt
      // that actually failed.
      failure: result.error?.message ?? previous?.failure ?? null,
      artifactDirectory:
        status === 'passed'
          ? null
          : (previous?.artifactDirectory ??
            evidenceDirectory(engine, title, result.retry ?? 0)),
    });
  }

  private async browserVersions(): Promise<Record<string, string>> {
    try {
      return JSON.parse(
        await readFile(join(artifactsRoot, 'engines.json'), 'utf8'),
      ) as Record<string, string>;
    } catch {
      return {};
    }
  }

  async onEnd(): Promise<void> {
    const versions = await this.browserVersions();
    const engines: EngineSummary[] = [
      ...new Set([...this.expected, ...this.rows.keys()]),
    ]
      .sort((a, b) => a.localeCompare(b))
      .map((engine) => {
        const tests = [...(this.rows.get(engine)?.values() ?? [])].sort(
          (a, b) => a.title.localeCompare(b.title),
        );
        if (!tests.length)
          tests.push({
            title: '(no test results)',
            status: 'failed',
            durationMs: 0,
            retries: 0,
            failure:
              '配置的引擎没有产生任何结果；不得把未运行的浏览器记为通过。',
            artifactDirectory: null,
          });
        return {
          engine,
          browserVersion: versions[engine] ?? 'unknown',
          passed: tests.filter((test) => test.status === 'passed').length,
          failed: tests.filter((test) => test.status === 'failed').length,
          flaky: tests.filter((test) => test.status === 'flaky').length,
          skipped: tests.filter((test) => test.status === 'skipped').length,
          total: tests.length,
          tests,
        };
      });
    const summary: SuiteSummary = {
      suite: 'playwright-browser',
      kind: 'real-browser-e2e',
      generatedAt: new Date().toISOString(),
      repository: process.cwd(),
      node: process.version,
      platform: `${process.platform}-${process.arch}`,
      engines,
      totals: engines.reduce(
        (acc, engine) => ({
          passed: acc.passed + engine.passed,
          failed: acc.failed + engine.failed,
          flaky: acc.flaky + engine.flaky,
          skipped: acc.skipped + engine.skipped,
          total: acc.total + engine.total,
        }),
        { passed: 0, failed: 0, flaky: 0, skipped: 0, total: 0 },
      ),
      note:
        '此处只统计真实浏览器旅程；tests/*.test.ts 的 DOM 组件测试与 API smoke 不计入。' +
        '重试后通过记为 flaky，不记为通过；未产出结果的引擎记为失败。',
    };
    await writeSummary(summary);
    console.log(renderSummary(summary));
  }
}

type ReporterConstructor = new (options: ReporterOptions) => {
  onTestEnd(test: TestCase, result: TestResult): void;
  onEnd(): Promise<void>;
};

export default BrowserEngineReporter as unknown as ReporterConstructor;

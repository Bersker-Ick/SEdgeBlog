import { mkdir, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { artifactsRoot, summaryPath } from './paths.ts';

/**
 * Machine-readable per-engine result, written next to the traces so CI output
 * can separate real-browser results from the DOM component tests and the API
 * smokes that run under `npm test`.
 */
export interface EngineSummary {
  engine: string;
  browserVersion: string;
  passed: number;
  failed: number;
  flaky: number;
  skipped: number;
  total: number;
  tests: {
    title: string;
    status: 'passed' | 'failed' | 'flaky' | 'skipped';
    durationMs: number;
    retries: number;
    failure: string | null;
    artifactDirectory: string | null;
  }[];
}

export interface SuiteSummary {
  suite: 'playwright-browser';
  kind: 'real-browser-e2e';
  generatedAt: string;
  repository: string;
  node: string;
  platform: string;
  engines: EngineSummary[];
  totals: {
    passed: number;
    failed: number;
    flaky: number;
    skipped: number;
    total: number;
  };
  note: string;
}

/** A test that passed only after a retry is reported as flaky, never as passed. */
export function statusFor(
  outcome: string | undefined,
  retries: number,
): EngineSummary['tests'][number]['status'] {
  const expected = outcome ?? 'unknown';
  if (expected === 'expected' || expected === 'passed') return 'passed';
  if (expected === 'flaky') return 'flaky';
  if (expected === 'skipped') return 'skipped';
  return 'failed';
}

// Full-width characters occupy two terminal columns, so the plain string length
// would misalign every header in the block printed below.
const width = (value: string) =>
  [...value].reduce(
    (total, char) =>
      total +
      (/[\u1100-\u115F\u2E80-\uA4CF\uAC00-\uD7A3\uF900-\uFAFF\uFE30-\uFE4F\uFF00-\uFF60\uFFE0-\uFFE6]/u.test(
        char,
      )
        ? 2
        : 1),
    0,
  );

const pad = (value: string, columns: number) =>
  value + ' '.repeat(Math.max(0, columns - width(value)));

export function renderSummary(summary: SuiteSummary): string {
  const lines = [
    '',
    '=== 真实浏览器 E2E（Playwright）结果 ===',
    `生成时间：${summary.generatedAt}`,
    `运行环境：node ${summary.node} / ${summary.platform}`,
    '',
    `${pad('引擎', 12)}${pad('通过', 10)}${pad('失败', 10)}${pad('重试后通过', 16)}${pad('跳过', 10)}总计`,
  ];
  for (const engine of summary.engines)
    lines.push(
      pad(engine.engine, 12) +
        pad(String(engine.passed), 10) +
        pad(String(engine.failed), 10) +
        pad(String(engine.flaky), 16) +
        pad(String(engine.skipped), 10) +
        String(engine.total),
    );
  lines.push(
    pad('合计', 12) +
      pad(String(summary.totals.passed), 10) +
      pad(String(summary.totals.failed), 10) +
      pad(String(summary.totals.flaky), 16) +
      pad(String(summary.totals.skipped), 10) +
      String(summary.totals.total),
  );
  const failed = summary.engines.flatMap((engine) =>
    engine.tests
      .filter((test) => test.status === 'failed' || test.status === 'flaky')
      .map((test) => `${engine.engine}: ${test.title} [${test.status}]`),
  );
  if (failed.length) {
    lines.push('', '未一次通过的结果：');
    for (const line of failed) lines.push('  - ' + line);
  }
  lines.push('', `机器可读摘要：${summaryPath}`, '');
  return lines.join('\n');
}

export async function writeSummary(summary: SuiteSummary): Promise<string> {
  await mkdir(dirname(summaryPath), { recursive: true });
  await writeFile(summaryPath, JSON.stringify(summary, null, 2) + '\n');
  await mkdir(join(artifactsRoot, 'engine-matrix'), { recursive: true });
  await writeFile(
    join(artifactsRoot, 'engine-matrix', 'summary.json'),
    JSON.stringify(summary, null, 2) + '\n',
  );
  return summaryPath;
}

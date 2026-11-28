import { execFileSync } from 'node:child_process';
import { existsSync } from 'node:fs';
import { join } from 'node:path';
import { runtimeDigest, runtimeRoot } from '../../../packages/theme-tools/src/runtime.ts';
import type { BuilderIdentity } from './client.ts';
import { doctorReport, type DoctorReport } from './protocol.ts';

function git(args: string[]): string | undefined {
  try {
    return execFileSync('git', args, {
      cwd: runtimeRoot,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
  } catch {
    return undefined;
  }
}

/** The source manifest digest currently reuses the runtime digest's input set. */
export function computeIdentity(): BuilderIdentity {
  const digest = runtimeDigest();
  return {
    commit: git(['rev-parse', 'HEAD']) ?? 'unknown',
    nodeVersion: process.versions.node,
    platform: process.platform,
    arch: process.arch,
    runtimeDigest: digest,
    sourceManifestSha256: digest,
  };
}

export interface DoctorOptions {
  expectedDigest?: string;
  expectedCommit?: string;
  serverState?: string;
}

export function runDoctor(
  identity: BuilderIdentity,
  options: DoctorOptions = {},
): DoctorReport {
  return doctorReport({
    nodeVersion: identity.nodeVersion,
    arch: identity.arch,
    platform: identity.platform,
    buildMode: process.env.SEDGE_THEME_BUILD_MODE,
    commit: identity.commit,
    runtimeDigest: identity.runtimeDigest,
    expectedDigest: options.expectedDigest,
    expectedCommit: options.expectedCommit,
    autocrlf: git(['config', '--get', 'core.autocrlf']),
    nodeModules: existsSync(join(runtimeRoot, 'node_modules')),
    serverState: options.serverState,
  });
}

export function formatDoctor(report: DoctorReport): string {
  const lines = report.checks.map(
    (check) => `${check.ok ? 'OK  ' : 'FAIL'}  ${check.name.padEnd(14)} ${check.detail}`,
  );
  lines.push(report.ok ? '结论：可以领取构建任务' : '结论：先修复上面的 FAIL 项');
  return lines.join('\n');
}

import { createHash } from 'node:crypto';

export interface ParsedArgs {
  command: string;
  flags: Record<string, string | boolean>;
  positional: string[];
}

const valueFlags = new Set(['server', 'code', 'name', 'expect-digest']);

/** Parses the small CLI surface without pulling in an argument library. */
export function parseArgs(argv: string[]): ParsedArgs {
  const flags: Record<string, string | boolean> = {};
  const positional: string[] = [];
  for (let index = 0; index < argv.length; index++) {
    const arg = argv[index];
    if (!arg.startsWith('--')) {
      positional.push(arg);
      continue;
    }
    const body = arg.slice(2);
    const equals = body.indexOf('=');
    if (equals >= 0) {
      flags[body.slice(0, equals)] = body.slice(equals + 1);
      continue;
    }
    if (valueFlags.has(body)) {
      const value = argv[index + 1];
      if (value === undefined || value.startsWith('--'))
        throw new Error(`MISSING_VALUE:${body}`);
      flags[body] = value;
      index++;
      continue;
    }
    flags[body] = true;
  }
  const [command = '', ...rest] = positional;
  return { command, flags, positional: rest };
}

/** Exponential backoff with a hard ceiling, used for every network loop. */
export function backoffDelay(attempt: number): number {
  const capped = Math.min(Math.max(attempt, 0), 5);
  return Math.min(30_000, 1_000 * 2 ** capped);
}

export function sha256Hex(bytes: Uint8Array): string {
  return createHash('sha256').update(bytes).digest('hex');
}

export interface DoctorInput {
  nodeVersion: string;
  arch: string;
  platform: string;
  buildMode: string | undefined;
  commit: string;
  runtimeDigest: string;
  expectedDigest?: string;
  expectedCommit?: string;
  autocrlf?: string;
  nodeModules: boolean;
  serverState?: string;
}

export interface DoctorCheck {
  name: string;
  ok: boolean;
  detail: string;
}

export interface DoctorReport {
  ok: boolean;
  checks: DoctorCheck[];
}

/** Pure self-check so the same rules run in tests and on a real machine. */
export function doctorReport(input: DoctorInput): DoctorReport {
  const checks: DoctorCheck[] = [];
  const add = (name: string, ok: boolean, detail: string) =>
    checks.push({ name, ok, detail });
  add(
    'node',
    input.nodeVersion === '24.20.0',
    input.nodeVersion === '24.20.0'
      ? input.nodeVersion
      : `需要 24.20.0，当前 ${input.nodeVersion}`,
  );
  add(
    'arch',
    input.arch === 'x64',
    input.arch === 'x64' ? input.arch : `需要 x64，当前 ${input.arch}`,
  );
  add(
    'platform',
    input.platform === 'win32' || input.platform === 'linux',
    input.platform,
  );
  const trusted = input.buildMode === 'trusted-local';
  add(
    'build-mode',
    !trusted,
    trusted
      ? 'SEDGE_THEME_BUILD_MODE=trusted-local 会让 digest 与服务器不同，请取消该变量'
      : 'digest 兼容模式',
  );
  add(
    'line-endings',
    input.autocrlf !== 'true',
    input.autocrlf === 'true'
      ? 'git core.autocrlf=true 会改写换行，请执行 git config core.autocrlf false 后重新检出'
      : `core.autocrlf=${input.autocrlf ?? 'false'}`,
  );
  add(
    'node-modules',
    input.nodeModules,
    input.nodeModules ? '已安装' : '缺少 node_modules，请在本机执行 npm ci',
  );
  add(
    'commit',
    input.commit.length >= 7 && input.commit !== 'unknown',
    input.commit,
  );
  add(
    'digest',
    input.runtimeDigest.length === 64,
    `${input.runtimeDigest.slice(0, 12)}…`,
  );
  if (input.expectedDigest)
    add(
      'digest-match',
      input.expectedDigest === input.runtimeDigest,
      input.expectedDigest === input.runtimeDigest
        ? '与服务器一致'
        : `服务器要求 ${input.expectedDigest.slice(0, 12)}…，本机算出 ${input.runtimeDigest.slice(0, 12)}…`,
    );
  if (input.expectedCommit)
    add(
      'commit-match',
      input.expectedCommit === input.commit,
      input.expectedCommit === input.commit
        ? '与服务器一致'
        : `服务器 ${input.expectedCommit.slice(0, 12)}，本机 ${input.commit.slice(0, 12)}`,
    );
  if (input.serverState)
    add(
      'server-state',
      input.serverState === 'online',
      input.serverState === 'online' ? '在线' : `设备状态 ${input.serverState}`,
    );
  return { ok: checks.every((check) => check.ok), checks };
}

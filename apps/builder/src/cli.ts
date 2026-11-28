#!/usr/bin/env node
import { hostname } from 'node:os';
import { BuilderApi, BuilderError, setIdentity } from './client.ts';
import { computeIdentity, formatDoctor, runDoctor } from './doctor.ts';
import { parseArgs } from './protocol.ts';
import { runBuilder } from './service.ts';
import { readState, writeState } from './workspace.ts';

function requireFlag(flags: Record<string, string | boolean>, name: string): string {
  const value = flags[name];
  if (typeof value !== 'string' || !value) throw new Error(`缺少 --${name}`);
  return value;
}

function fail(message: string, code = 1): never {
  process.stderr.write(`${message}\n`);
  process.exit(code);
}

async function main(): Promise<void> {
  const args = parseArgs(process.argv.slice(2));
  const server = typeof args.flags.server === 'string' ? args.flags.server : undefined;
  switch (args.command) {
    case 'pair': {
      if (!server) fail('用法：sedge-builder pair --server https://… --code <配对码> [--name 名称]', 2);
      const identity = computeIdentity();
      setIdentity(identity);
      const api = new BuilderApi(server);
      const result = await api.pair(
        requireFlag(args.flags, 'code'),
        typeof args.flags.name === 'string' ? args.flags.name : hostname(),
      );
      writeState({
        server,
        deviceId: result.deviceId,
        token: result.token,
        name: typeof args.flags.name === 'string' ? args.flags.name : hostname(),
      });
      process.stdout.write(
        `已配对：${result.deviceId}\n设备令牌已保存到本机配置（不写入仓库）。\n服务器提交：${result.serverCommit}\n`,
      );
      return;
    }
    case 'doctor': {
      const identity = computeIdentity();
      setIdentity(identity);
      let serverState: string | undefined;
      let serverCommit: string | undefined;
      const state = readState();
      if (server && state && state.server === server) {
        try {
          const beat = await new BuilderApi(server, state.token).heartbeat({
            commit: identity.commit,
            runtimeDigest: identity.runtimeDigest,
            busy: false,
          });
          serverState = beat.state;
          serverCommit = beat.serverCommit;
        } catch (error) {
          process.stderr.write(`无法连接服务器：${(error as Error).message}\n`);
        }
      }
      const report = runDoctor(identity, {
        expectedDigest: typeof args.flags['expect-digest'] === 'string' ? args.flags['expect-digest'] : undefined,
        expectedCommit: serverCommit,
        serverState,
      });
      if (args.flags.json) process.stdout.write(`${JSON.stringify(report, null, 2)}\n`);
      else process.stdout.write(`${formatDoctor(report)}\n`);
      process.exitCode = report.ok ? 0 : 1;
      return;
    }
    case 'status': {
      const state = readState();
      if (!state) fail('尚未配对，请先执行 sedge-builder pair', 2);
      const identity = computeIdentity();
      setIdentity(identity);
      const status = await new BuilderApi(server ?? state.server, state.token).status();
      process.stdout.write(
        `设备 ${state.deviceId}（${state.name}）：${status.state}，队列 ${status.pendingTasks}\n`,
      );
      return;
    }
    case 'run': {
      const state = readState();
      if (!state) fail('尚未配对，请先执行 sedge-builder pair', 2);
      const identity = computeIdentity();
      setIdentity(identity);
      const once = args.flags.once === true;
      await runBuilder({
        api: new BuilderApi(server ?? state.server, state.token),
        identity,
        once,
        log: (line) => process.stderr.write(`[${new Date().toISOString()}] ${line}\n`),
      });
      return;
    }
    default:
      fail('用法：sedge-builder <pair|run|status|doctor> [选项]', 2);
  }
}

main().catch((error) => {
  const detail =
    error instanceof BuilderError
      ? `${error.message}（${error.code}）`
      : (error as Error).message;
  process.stderr.write(`${detail}\n`);
  process.exit(1);
});

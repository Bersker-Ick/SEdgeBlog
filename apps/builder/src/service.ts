import { mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { BuilderTask } from '../../../packages/contracts/src/builder.ts';
import { validateBuildInput, executeSiteBuild, collectArtifact, validateArtifactFiles } from '../../../packages/theme-tools/src/build.ts';
import { installThemeArchive, writeZip } from '../../../packages/theme-tools/src/index.ts';
import { BuilderError, type BuilderApi, type BuilderIdentity } from './client.ts';
import { backoffDelay, sha256Hex } from './protocol.ts';
import { taskDirectory, writeLog } from './workspace.ts';

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

export interface RunOptions {
  api: BuilderApi;
  identity: BuilderIdentity;
  once: boolean;
  log: (line: string) => void;
  workRoot?: string;
}

/** Runs the device loop: heartbeat, long-poll claim, build, upload. */
export async function runBuilder(options: RunOptions): Promise<void> {
  const { api, identity, once, log } = options;
  let attempt = 0;
  for (;;) {
    try {
      const beat = await api.heartbeat({
        commit: identity.commit,
        runtimeDigest: identity.runtimeDigest,
        busy: false,
      });
      if (beat.state !== 'online')
        throw new BuilderError(
          409,
          'BUILDER_DEVICE_DRIFTED',
          `设备状态为 ${beat.state}，请重新配对或恢复源码`,
        );
      log(`在线，队列里还有 ${beat.pendingTasks} 个任务`);
      const task = await api.claim(once ? 0 : 25);
      attempt = 0;
      if (task) {
        await processTask(api, identity, task, log, options.workRoot);
        if (once) return;
      } else if (once) {
        log('没有待处理任务');
        return;
      }
    } catch (error) {
      if (
        error instanceof BuilderError &&
        (error.status === 401 ||
          error.code === 'BUILDER_DEVICE_DRIFTED' ||
          error.code === 'BUILDER_RUNTIME_MISMATCH')
      ) {
        throw error;
      }
      attempt++;
      const delay = backoffDelay(attempt);
      log(`网络或服务异常，${delay}ms 后重试：${(error as Error).message}`);
      await sleep(delay);
    }
  }
}

async function processTask(
  api: BuilderApi,
  identity: BuilderIdentity,
  task: BuilderTask,
  log: (line: string) => void,
  workRoot?: string,
): Promise<void> {
  if (task.runtimeDigest !== identity.runtimeDigest) {
    const message = `任务要求 ${task.runtimeDigest.slice(0, 12)}…，本机 ${identity.runtimeDigest.slice(0, 12)}…`;
    await api.fail(task.id, 'BUILDER_RUNTIME_MISMATCH', message, '');
    throw new BuilderError(422, 'BUILDER_RUNTIME_MISMATCH', message);
  }
  const directory = taskDirectory(task.id, workRoot);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const renew = setInterval(() => {
    api.extend(task.id).catch((error) => log(`续租失败：${(error as Error).message}`));
  }, 10 * 60 * 1000);
  let logs = '';
  try {
    log(`领取任务 ${task.id}（发布 ${task.releaseId}，第 ${task.attempt} 次）`);
    const bundleFile = join(directory, 'bundle.json');
    const themeFile = join(directory, 'theme.zip');
    for (const [name, target] of [
      ['bundle.json', bundleFile],
      ['theme.zip', themeFile],
    ] as const) {
      const downloaded = await api.input(task.id, name);
      const digest = sha256Hex(downloaded.bytes);
      if (digest !== downloaded.declared)
        throw Object.assign(new Error('输入摘要不一致'), { code: 'BUILDER_INPUT_INVALID' });
      await writeFile(target, downloaded.bytes);
    }
    const theme = await installThemeArchive(
      new Uint8Array(await readFile(themeFile)),
      join(directory, 'themes'),
    );
    const bundle = JSON.parse(await readFile(bundleFile, 'utf8'));
    validateBuildInput(bundle);
    const built = await executeSiteBuild(bundle, theme.directory, join(directory, 'build'));
    logs = built.log;
    const files = await collectArtifact(built.directory);
    validateArtifactFiles(files, bundle);
    const zip = new Uint8Array(writeZip(files, true));
    const digest = sha256Hex(zip);
    await api.upload(task.id, zip, digest);
    log(`任务 ${task.id} 已上传（${files.size} 个文件，${zip.byteLength} 字节）`);
  } catch (error) {
    const code = failureCode(error);
    const message = (error as Error).message || '构建失败';
    const logPath = writeLog(task.id, `${message}\n\n${logs}`, workRoot);
    log(`任务失败（${code}）：${message}；日志 ${logPath}`);
    try {
      await api.fail(task.id, code, message, logs);
    } catch (reportError) {
      log(`上报失败结果时出错：${(reportError as Error).message}`);
    }
    if (code === 'BUILDER_RUNTIME_MISMATCH') throw error;
  } finally {
    clearInterval(renew);
    // The work directory is always disposable; the bounded log lives in logs/.
    await rm(directory, { recursive: true, force: true });
  }
}

/** Server only accepts its own failure codes; theme errors collapse to a build failure. */
function failureCode(error: unknown): string {
  const code = (error as { code?: string }).code ?? '';
  if (code === 'BUILDER_INPUT_INVALID' || code === 'BUILDER_RUNTIME_MISMATCH') return code;
  return 'BUILDER_BUILD_FAILED';
}

import {
  createServer,
  type IncomingMessage,
  type ServerResponse,
} from 'node:http';
import { createHash, randomUUID, timingSafeEqual } from 'node:crypto';
import { spawn } from 'node:child_process';
import { createReadStream } from 'node:fs';
import {
  mkdir,
  readFile,
  writeFile,
  rename,
  lstat,
  chmod,
  rm,
} from 'node:fs/promises';
import { resolve, join, dirname } from 'node:path';
import { pathToFileURL } from 'node:url';
import { ThemeError } from '../packages/theme-tools/src/errors.ts';
import { validateBuildInput } from '../packages/theme-tools/src/build.ts';
import { ARTIFACT_LIMITS, readZip } from '../packages/theme-tools/src/zip.ts';
import type { RuntimeDescriptor } from '../packages/theme-tools/src/runner-client.ts';

const INPUT_LIMIT = 48 * 1024 * 1024;
export const CONTAINER_LIMITS = Object.freeze({
  memory: '1536m',
  cpus: '2',
  pids: '128',
  workBytes: 268435456,
  tempBytes: 67108864,
  seconds: 270,
});
type DockerResult = { stdout: Buffer; stderr: string };
export function dockerCommand(
  args: string[],
  input?: Buffer,
  limit = 2 * 1024 * 1024,
  timeout = 30000,
): Promise<DockerResult> {
  return new Promise((accept, reject) => {
    const child = spawn('docker', args, {
      shell: false,
      env: {
        PATH: process.env.PATH,
        HOME: process.env.HOME,
        DOCKER_HOST: process.env.DOCKER_HOST,
        DOCKER_CONTEXT: process.env.DOCKER_CONTEXT,
      },
      stdio: ['pipe', 'pipe', 'pipe'],
    });
    const chunks: Buffer[] = [];
    let bytes = 0,
      stderr = '',
      stopped = false;
    const timer = setTimeout(() => {
      stopped = true;
      child.kill('SIGKILL');
    }, timeout);
    child.stdout.on('data', (chunk: Buffer) => {
      bytes += chunk.length;
      if (bytes > limit) {
        stopped = true;
        child.kill('SIGKILL');
      } else chunks.push(chunk);
    });
    child.stderr.on('data', (chunk: Buffer) => {
      if (stderr.length < 1000000)
        stderr += chunk.toString().slice(0, 1000000 - stderr.length);
    });
    child.on('error', () => {
      clearTimeout(timer);
      reject(new ThemeError('THEME_DOCKER_UNAVAILABLE', 'Docker 不可用'));
    });
    child.on('close', (code) => {
      clearTimeout(timer);
      if (stopped || code !== 0) {
        const error = new ThemeError(
          stopped ? 'THEME_BUILD_LIMIT' : 'THEME_BUILD_FAILED',
          stopped ? '主题构建超时或超过输出限制' : '主题容器构建失败',
        );
        Object.assign(error, { buildLog: stderr });
        reject(error);
      } else accept({ stdout: Buffer.concat(chunks), stderr });
    });
    child.stdin.on('error', () => {});
    child.stdin.end(input);
  });
}
export function containerArguments(imageId: string, name: string) {
  if (
    !/^sha256:[a-f0-9]{64}$/.test(imageId) ||
    !/^sedge-theme-[a-f0-9-]+$/.test(name)
  )
    throw new ThemeError(
      'THEME_RUNNER_CONFIG',
      'builder 必须固定到本地镜像 ID',
    );
  return [
    'run',
    '--rm',
    '--name',
    name,
    '--label',
    `org.sedge.theme-job=${name}`,
    '--network',
    'none',
    '--user',
    '1000:1000',
    '--read-only',
    '--cap-drop',
    'ALL',
    '--security-opt',
    'no-new-privileges',
    '--pids-limit',
    CONTAINER_LIMITS.pids,
    '--memory',
    CONTAINER_LIMITS.memory,
    '--memory-swap',
    CONTAINER_LIMITS.memory,
    '--cpus',
    CONTAINER_LIMITS.cpus,
    '--ulimit',
    'nofile=256:256',
    '--tmpfs',
    `/work:rw,nosuid,nodev,noexec,size=${CONTAINER_LIMITS.workBytes},mode=1777`,
    '--tmpfs',
    `/tmp:rw,nosuid,nodev,noexec,size=${CONTAINER_LIMITS.tempBytes},mode=1777`,
    '-i',
    imageId,
  ];
}
async function cleanup(name: string) {
  try {
    const { stdout } = await dockerCommand([
      'inspect',
      '--format',
      '{{ index .Config.Labels "org.sedge.theme-job" }}',
      name,
    ]);
    if (stdout.toString().trim() === name)
      await dockerCommand(['rm', '-f', name]);
  } catch {
    /* --rm already removed the owned container, or Docker is unavailable. */
  }
}
export async function inspectRuntimeImage(
  imageId: string,
): Promise<RuntimeDescriptor> {
  const name = `sedge-theme-${randomUUID()}`;
  try {
    const { stdout } = await dockerCommand([
      ...containerArguments(imageId, name),
      '--describe',
    ]);
    const value = JSON.parse(stdout.toString('utf8'));
    if (
      value.schemaVersion !== 1 ||
      !/^[a-f0-9]{64}$/.test(value.runtimeDigest) ||
      value.profile !== 'astro-static-v1'
    )
      throw new ThemeError(
        'THEME_RUNTIME_INVALID',
        'builder 未返回有效环境描述',
      );
    return { ...value, imageId };
  } finally {
    await cleanup(name);
  }
}
export async function runIsolatedBuild(
  input: Buffer,
  descriptor: RuntimeDescriptor,
): Promise<Buffer> {
  if (input.length > INPUT_LIMIT)
    throw new ThemeError('THEME_BUILD_INPUT', '主题构建请求过大');
  let value;
  try {
    value = JSON.parse(input.toString('utf8'));
  } catch {
    throw new ThemeError('THEME_RUNNER_PROTOCOL', '主题构建请求不是有效 JSON');
  }
  if (
    value.schemaVersion !== 1 ||
    Object.keys(value).some(
      (k) => !['schemaVersion', 'bundle', 'archiveBase64'].includes(k),
    ) ||
    typeof value.archiveBase64 !== 'string' ||
    !/^[A-Za-z0-9+/]*={0,2}$/.test(value.archiveBase64)
  )
    throw new ThemeError('THEME_RUNNER_PROTOCOL', '主题构建协议无效');
  validateBuildInput(value.bundle);
  if (value.bundle.theme.runtimeDigest !== descriptor.runtimeDigest)
    throw new ThemeError(
      'THEME_RUNTIME_MISMATCH',
      '此 builder 与冻结发布的构建环境摘要不同',
    );
  // Reject unsafe ZIP metadata before asking Docker to create a job.
  readZip(Buffer.from(value.archiveBase64, 'base64'));
  const name = `sedge-theme-${randomUUID()}`;
  try {
    const result = await dockerCommand(
      containerArguments(descriptor.imageId!, name),
      input,
      ARTIFACT_LIMITS.archive,
      CONTAINER_LIMITS.seconds * 1000,
    );
    readZip(result.stdout, ARTIFACT_LIMITS);
    return result.stdout;
  } finally {
    await cleanup(name);
  }
}
function json(response: ServerResponse, status: number, value: unknown) {
  if (response.destroyed) return;
  response.writeHead(status, {
    'content-type': 'application/json',
    'cache-control': 'no-store',
  });
  response.end(JSON.stringify(value));
}
async function body(request: IncomingMessage) {
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const chunk of request) {
    size += chunk.length;
    if (size > INPUT_LIMIT)
      throw new ThemeError('THEME_BUILD_INPUT', '主题构建请求过大');
    chunks.push(Buffer.from(chunk));
  }
  return Buffer.concat(chunks);
}
export async function startRunner() {
  const token = process.env.SEDGE_THEME_RUNNER_TOKEN ?? '',
    imageId = process.env.SEDGE_THEME_RUNNER_IMAGE ?? '';
  if (token.length < 32)
    throw new ThemeError(
      'THEME_RUNNER_CONFIG',
      'SEDGE_THEME_RUNNER_TOKEN 至少需要 32 个字符',
    );
  const descriptor = await inspectRuntimeImage(imageId),
    tokenBytes = Buffer.from(`Bearer ${token}`);
  let busy = false;
  const server = createServer(async (request, response) => {
    const auth = Buffer.from(request.headers.authorization ?? '');
    if (
      auth.length !== tokenBytes.length ||
      !timingSafeEqual(auth, tokenBytes)
    ) {
      json(response, 401, {
        error: { code: 'THEME_RUNNER_AUTH', message: '构建服务认证失败' },
      });
      return;
    }
    if (request.method === 'GET' && request.url === '/v1/runtime') {
      json(response, 200, descriptor);
      return;
    }
    if (request.method !== 'POST' || request.url !== '/v1/build') {
      json(response, 404, {
        error: { code: 'THEME_RUNNER_PROTOCOL', message: '不存在此构建操作' },
      });
      return;
    }
    if (busy) {
      json(response, 503, {
        error: { code: 'THEME_RUNNER_BUSY', message: '构建服务忙，请稍后重试' },
      });
      return;
    }
    if (
      request.headers['content-type'] !== 'application/json' ||
      Number(request.headers['content-length'] ?? 0) > INPUT_LIMIT
    ) {
      json(response, 413, {
        error: {
          code: 'THEME_BUILD_INPUT',
          message: '构建请求类型或大小不符合要求',
        },
      });
      return;
    }
    busy = true;
    try {
      const output = await runIsolatedBuild(await body(request), descriptor);
      response.writeHead(200, {
        'content-type': 'application/zip',
        'content-length': output.length,
        'cache-control': 'no-store',
      });
      response.end(output);
    } catch (error) {
      const diagnostic = join(
        resolve(
          process.env.SEDGE_THEME_RUNNER_LOG_DIR ?? '.local/theme-runner/logs',
        ),
        `${randomUUID()}.log`,
      );
      if (error && typeof error === 'object' && 'buildLog' in error) {
        await mkdir(dirname(diagnostic), { recursive: true, mode: 0o700 });
        await writeFile(diagnostic, String(error.buildLog), { mode: 0o600 });
      }
      json(
        response,
        error instanceof ThemeError &&
          ['THEME_RUNNER_PROTOCOL', 'THEME_BUILD_INPUT'].includes(error.code)
          ? 400
          : 422,
        {
          error: {
            code:
              error instanceof ThemeError ? error.code : 'THEME_BUILD_FAILED',
            message:
              error instanceof ThemeError ? error.message : '主题构建失败',
          },
        },
      );
    } finally {
      busy = false;
    }
  });
  server.headersTimeout = 10000;
  server.requestTimeout = 290000;
  server.maxHeadersCount = 30;
  const socket = process.env.SEDGE_THEME_RUNNER_SOCKET;
  await new Promise<void>((accept, reject) => {
    server.once('error', reject);
    if (socket) server.listen(socket, accept);
    else
      server.listen(
        Number(process.env.SEDGE_THEME_RUNNER_PORT ?? 4371),
        '127.0.0.1',
        accept,
      );
  });
  if (socket) await chmod(socket, 0o660);
  const stop = () => server.close();
  process.once('SIGTERM', stop);
  process.once('SIGINT', stop);
  server.once('close', () => {
    process.off('SIGTERM', stop);
    process.off('SIGINT', stop);
  });
  process.stdout.write(
    JSON.stringify({
      ready: true,
      endpoint:
        socket ??
        `http://127.0.0.1:${process.env.SEDGE_THEME_RUNNER_PORT ?? 4371}`,
      ...descriptor,
    }) + '\n',
  );
  return server;
}
async function fileHash(path: string) {
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(path)) hash.update(chunk);
  return hash.digest('hex');
}
export async function preserveRuntime(
  directory = process.env.SEDGE_THEME_RUNTIME_STORE ?? '.local/theme-runtimes',
) {
  const descriptor = await inspectRuntimeImage(
      process.env.SEDGE_THEME_RUNNER_IMAGE ?? '',
    ),
    destination = join(resolve(directory), descriptor.runtimeDigest),
    archive = join(destination, 'image.tar');
  await mkdir(destination, { recursive: true, mode: 0o700 });
  try {
    const existing = JSON.parse(
      await readFile(join(destination, 'descriptor.json'), 'utf8'),
    );
    if (
      existing.imageId !== descriptor.imageId ||
      existing.runtimeDigest !== descriptor.runtimeDigest ||
      existing.imageSha256 !== (await fileHash(archive))
    )
      throw new ThemeError(
        'THEME_RUNTIME_ARCHIVE',
        '已有镜像归档与环境身份不一致',
      );
    return existing;
  } catch (error) {
    if (!(
      error &&
      typeof error === 'object' &&
      'code' in error &&
      error.code === 'ENOENT'
    ))
      throw error;
  }
  const temporary = join(destination, `.image-${randomUUID()}.tar`);
  try {
    await dockerCommand(
      ['image', 'save', '--output', temporary, descriptor.imageId!],
      undefined,
      1024,
      300000,
    );
    const value = {
      ...descriptor,
      imageSha256: await fileHash(temporary),
      archiveFile: 'image.tar',
    };
    await rename(temporary, archive);
    await chmod(archive, 0o600);
    await writeFile(
      join(destination, 'descriptor.json'),
      JSON.stringify(value, null, 2),
      { flag: 'wx', mode: 0o600 },
    );
    return value;
  } finally {
    await rm(temporary, { force: true });
  }
}
export async function restoreRuntime(directory: string) {
  const root = resolve(directory),
    descriptor = JSON.parse(
      await readFile(join(root, 'descriptor.json'), 'utf8'),
    ),
    archive = join(root, 'image.tar');
  if (
    !/^sha256:[a-f0-9]{64}$/.test(descriptor.imageId) ||
    !/^[a-f0-9]{64}$/.test(descriptor.runtimeDigest) ||
    descriptor.imageSha256 !== (await fileHash(archive))
  )
    throw new ThemeError('THEME_RUNTIME_ARCHIVE', '镜像归档摘要校验失败');
  await dockerCommand(
    ['image', 'load', '--input', archive],
    undefined,
    100000,
    300000,
  );
  const loaded = await inspectRuntimeImage(descriptor.imageId);
  if (loaded.runtimeDigest !== descriptor.runtimeDigest)
    throw new ThemeError(
      'THEME_RUNTIME_MISMATCH',
      '加载的镜像不是记录的构建环境',
    );
  return loaded;
}
if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(resolve(process.argv[1])).href
) {
  const action = process.argv[2] ?? 'serve';
  (action === 'serve'
    ? startRunner()
    : action === 'preserve'
      ? preserveRuntime(process.argv[3]).then((r) =>
          console.log(JSON.stringify(r)),
        )
      : action === 'restore' && process.argv[3]
        ? restoreRuntime(process.argv[3]).then((r) =>
            console.log(JSON.stringify(r)),
          )
        : Promise.reject(
            new ThemeError(
              'THEME_RUNNER_CONFIG',
              '用法：theme-runner.ts serve | preserve [目录] | restore <环境目录>',
            ),
          )
  ).catch((error) => {
    console.error(
      JSON.stringify({
        error: {
          code:
            error instanceof ThemeError ? error.code : 'THEME_RUNNER_FAILED',
          message:
            error instanceof ThemeError ? error.message : '构建服务操作失败',
        },
      }),
    );
    process.exitCode = 1;
  });
}

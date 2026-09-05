import { createHash } from 'node:crypto';
import {
  cp,
  mkdir,
  mkdtemp,
  readFile,
  readdir,
  rename,
  rm,
  symlink,
  writeFile,
  lstat,
} from 'node:fs/promises';
import { resolve, join, dirname, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { spawn } from 'node:child_process';
import type { ContentBundle } from '../../contracts/src/index.ts';
export const repositoryRoot = resolve(
  dirname(fileURLToPath(import.meta.url)),
  '../../..',
);
export interface ArtifactManifest {
  schemaVersion: 1;
  releaseId: string;
  generation: number;
  bundleSha256: string;
  files: { path: string; bytes: number; sha256: string }[];
  sha256: string;
}
export interface BuiltArtifact {
  directory: string;
  manifest: ArtifactManifest;
}
export class DeploymentError extends Error {
  constructor(
    public code: string,
    message: string,
    public uncertain = false,
    public logPath?: string,
  ) {
    super(message);
    this.name = 'DeploymentError';
  }
}
export function sha256(value: string | Buffer) {
  return createHash('sha256').update(value).digest('hex');
}
export function safeEnvironment(
  extra: NodeJS.ProcessEnv = {},
): NodeJS.ProcessEnv {
  return {
    PATH: process.env.PATH,
    HOME: process.env.HOME,
    TMPDIR: process.env.TMPDIR,
    SystemRoot: process.env.SystemRoot,
    NODE_ENV: 'production',
    CI: 'true',
    ASTRO_TELEMETRY_DISABLED: '1',
    ...extra,
  };
}
export async function runProcess(
  argv: string[],
  cwd: string,
  env: NodeJS.ProcessEnv,
  timeoutMs = 300_000,
  logPath?: string,
): Promise<{ code: number; stdout: string; stderr: string }> {
  return new Promise((done, reject) => {
    const child = spawn(process.execPath, argv, {
      cwd,
      env,
      shell: false,
      stdio: ['ignore', 'pipe', 'pipe'],
      detached: process.platform !== 'win32',
    });
    let stdout = '',
      stderr = '',
      expired = false;
    const stop = () => {
      try {
        if (process.platform !== 'win32' && child.pid)
          process.kill(-child.pid, 'SIGKILL');
        else child.kill('SIGKILL');
      } catch {}
    };
    const timer = setTimeout(() => {
      expired = true;
      stop();
    }, timeoutMs);
    child.stdout.on('data', (chunk: Buffer) => {
      if (stdout.length < 1_000_000) {
        stdout += chunk.toString();
      }
    });
    child.stderr.on('data', (chunk: Buffer) => {
      if (stderr.length < 1_000_000) {
        stderr += chunk.toString();
      }
    });
    child.on('error', () => {
      clearTimeout(timer);
      reject(new DeploymentError('PROCESS_START', '子进程无法启动'));
    });
    child.on('close', async (code) => {
      clearTimeout(timer);
      if (logPath) {
        try {
          await writeFile(logPath, `${stdout}\n${stderr}`, { mode: 0o600 });
        } catch {
          reject(
            new DeploymentError('BUILD_LOG_FAILED', '无法保存构建诊断日志'),
          );
          return;
        }
      }
      expired
        ? reject(
            new DeploymentError('PROCESS_TIMEOUT', '子进程超时', true, logPath),
          )
        : done({ code: code ?? 1, stdout, stderr });
    });
  });
}
export async function inventory(directory: string) {
  const files: ArtifactManifest['files'] = [];
  async function walk(path: string) {
    for (const entry of await readdir(path, { withFileTypes: true })) {
      const full = join(path, entry.name);
      if (entry.isSymbolicLink())
        throw new DeploymentError('UNSAFE_ARTIFACT', '产物不能包含符号链接');
      if (entry.isDirectory()) await walk(full);
      else if (entry.isFile()) {
        const name = relative(directory, full).split('\\').join('/');
        if (
          /(^|\/)(\.env(?:\..*)?|\.git|node_modules|.*\.(?:sqlite|db|pem|key))$/i.test(
            name,
          )
        )
          throw new DeploymentError(
            'PRIVATE_ARTIFACT',
            '产物包含不允许发布的文件',
          );
        const body = await readFile(full);
        files.push({ path: name, bytes: body.length, sha256: sha256(body) });
      } else throw new DeploymentError('UNSAFE_ARTIFACT', '产物包含特殊文件');
    }
  }
  await walk(resolve(directory));
  return files.sort((a, b) => a.path.localeCompare(b.path, 'en'));
}
export async function verifyArtifact(directory: string, releaseId: string) {
  const manifest = JSON.parse(
    await readFile(`${directory}.manifest.json`, 'utf8'),
  ) as ArtifactManifest;
  if (manifest.releaseId !== releaseId)
    throw new DeploymentError('RELEASE_MISMATCH', '产物发布身份不匹配');
  const files = await inventory(directory);
  if (
    JSON.stringify(files) !== JSON.stringify(manifest.files) ||
    sha256(JSON.stringify(files)) !== manifest.sha256
  )
    throw new DeploymentError('ARTIFACT_CHANGED', '冻结产物摘要不匹配');
  return manifest;
}
export async function buildRelease(
  bundle: ContentBundle,
  outputDir: string,
): Promise<BuiltArtifact> {
  if (!/^[A-Za-z0-9_-]{1,100}$/.test(bundle.releaseId))
    throw new DeploymentError('INVALID_RELEASE', '发布身份格式错误');
  const directory = resolve(outputDir);
  const source = JSON.stringify(bundle);
  const sourceHash = sha256(source);
  const pending = `${directory}.manifest.pending.json`;
  let exists = false;
  try {
    await lstat(directory);
    exists = true;
  } catch (error) {
    if (!(error instanceof Error && 'code' in error && error.code === 'ENOENT'))
      throw error;
  }
  if (exists) {
    let stored: ArtifactManifest;
    try {
      stored = JSON.parse(await readFile(`${directory}.manifest.json`, 'utf8'));
    } catch (error) {
      if (!(
        error instanceof Error &&
        'code' in error &&
        error.code === 'ENOENT'
      ))
        throw error;
      stored = JSON.parse(await readFile(pending, 'utf8'));
      if (
        stored.bundleSha256 !== sourceHash ||
        stored.releaseId !== bundle.releaseId
      )
        throw new DeploymentError(
          'ARTIFACT_EXISTS',
          '既有产物不属于当前冻结包',
        );
      const files = await inventory(directory);
      if (
        JSON.stringify(files) !== JSON.stringify(stored.files) ||
        sha256(JSON.stringify(files)) !== stored.sha256
      )
        throw new DeploymentError('ARTIFACT_CHANGED', '未完成产物摘要不匹配');
      await rename(pending, `${directory}.manifest.json`);
    }
    if (stored.bundleSha256 !== sourceHash)
      throw new DeploymentError('ARTIFACT_EXISTS', '既有产物不属于当前冻结包');
    return {
      directory,
      manifest: await verifyArtifact(directory, bundle.releaseId),
    };
  }
  // Recover only an owned manifest orphaned before the output directory rename.
  for (const sidecar of [`${directory}.manifest.json`, pending]) {
    try {
      const stored = JSON.parse(await readFile(sidecar, 'utf8'));
      if (
        stored.bundleSha256 !== sourceHash ||
        stored.releaseId !== bundle.releaseId
      )
        throw new DeploymentError(
          'ARTIFACT_EXISTS',
          '输出位置已有其他冻结包的记录',
        );
      await rm(sidecar);
    } catch (error) {
      if (!(
        error instanceof Error &&
        'code' in error &&
        error.code === 'ENOENT'
      ))
        throw error;
    }
  }
  await mkdir(dirname(directory), { recursive: true });
  const work = await mkdtemp(join(dirname(directory), '.build-'));
  try {
    await mkdir(join(work, 'apps'), { recursive: true });
    await cp(join(repositoryRoot, 'apps/site'), join(work, 'apps/site'), {
      recursive: true,
      filter: (source) =>
        !['node_modules', 'dist', '.astro', '.local'].includes(
          source.split('/').at(-1)!,
        ),
    });
    await mkdir(join(work, 'packages'), { recursive: true });
    for (const name of ['contracts', 'render'])
      await cp(
        join(repositoryRoot, 'packages', name),
        join(work, 'packages', name),
        { recursive: true },
      );
    await symlink(
      join(repositoryRoot, 'node_modules'),
      join(work, 'node_modules'),
      'dir',
    );
    const bundleFile = join(work, 'bundle.json');
    await writeFile(bundleFile, source, { mode: 0o600 });
    const dist = join(work, 'output');
    const result = await runProcess(
      [join(work, 'apps/site/scripts/build.mjs')],
      join(work, 'apps/site'),
      safeEnvironment({
        HOME: work,
        SEDGE_BUNDLE_PATH: bundleFile,
        SEDGE_OUTPUT_DIR: dist,
      }),
      300_000,
      `${directory}.build.log`,
    );
    const logPath = `${directory}.build.log`;
    if (result.code !== 0)
      throw new DeploymentError(
        'BUILD_FAILED',
        '静态构建失败，请检查构建诊断日志',
        false,
        logPath,
      );
    await writeFile(
      join(dist, 'release.json'),
      JSON.stringify({
        schemaVersion: 1,
        releaseId: bundle.releaseId,
        generation: bundle.generation,
      }),
    );
    const files = await inventory(dist);
    if (
      !files.some((f) => f.path === 'index.html') ||
      !files.some((f) => f.path.startsWith('pagefind/'))
    )
      throw new DeploymentError('INCOMPLETE_BUILD', '静态首页或搜索索引缺失');
    const manifest: ArtifactManifest = {
      schemaVersion: 1,
      releaseId: bundle.releaseId,
      generation: bundle.generation,
      bundleSha256: sha256(source),
      files,
      sha256: sha256(JSON.stringify(files)),
    };
    await writeFile(pending, JSON.stringify(manifest, null, 2), {
      flag: 'wx',
      mode: 0o600,
    });
    await rename(dist, directory);
    await rename(pending, `${directory}.manifest.json`);
    return { directory, manifest };
  } finally {
    await rm(work, { recursive: true, force: true });
  }
}

import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import {
  cp,
  mkdir,
  mkdtemp,
  opendir,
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
import { readThemePackage, ThemeError } from '../../theme-tools/src/index.ts';
import { requestIsolatedBuild } from '../../theme-tools/src/runner-client.ts';
import {
  executeSiteBuild,
  collectArtifact,
  validateArtifactFiles,
  writeArtifactFiles,
} from '../../theme-tools/src/build.ts';
import {
  mergeBundledAssets,
  publicBuildBundle,
  writeDeliveryHeaders,
} from './bundled-assets.ts';
import { ARTIFACT_LIMITS, safePath } from '../../theme-tools/src/zip.ts';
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
  theme?: { packageDigest: string; runtimeDigest: string };
}
export interface BuiltArtifact {
  directory: string;
  manifest: ArtifactManifest;
}
export class DeploymentError extends Error {
  capacityFiles?: ArtifactManifest['files'];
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

export async function readBoundedText(path: string, maxBytes: number) {
  const chunks: Buffer[] = [];
  let total = 0;
  const stream = createReadStream(path);
  try {
    for await (const chunk of stream) {
      total += chunk.length;
      if (total > maxBytes) {
        stream.destroy();
        throw new DeploymentError('ARTIFACT_LIMIT', '文件超过读取上限');
      }
      chunks.push(Buffer.from(chunk));
    }
  } finally {
    stream.destroy();
  }
  return Buffer.concat(chunks).toString('utf8');
}

async function readManifest(path: string) {
  return JSON.parse(await readBoundedText(path, 8 * 1024 * 1024)) as ArtifactManifest;
}

function artifactSizeError(files: ArtifactManifest['files']) {
  const error = new DeploymentError(
    'ARTIFACT_SIZE',
    '最终站点超过当前部署包处理预算，请减少随站素材或转存到对象存储',
  );
  error.capacityFiles = files;
  return error;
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
export async function inventory(
  directory: string,
  options: { enforceLimits?: boolean } = {},
) {
  const files: ArtifactManifest['files'] = [];
  const root = resolve(directory);
  const enforceLimits = options.enforceLimits ?? true;
  const limits = enforceLimits
    ? ARTIFACT_LIMITS
    : {
        archive: ARTIFACT_LIMITS.archive * 2,
        expanded: ARTIFACT_LIMITS.expanded * 2,
        file: ARTIFACT_LIMITS.file * 2,
        count: ARTIFACT_LIMITS.count * 2,
        ratio: ARTIFACT_LIMITS.ratio,
      };
  const maxEntries = limits.count * 2;
  let entriesSeen = 0;
  let totalBytes = 0;
  const rootStat = await lstat(root);
  if (rootStat.isSymbolicLink() || !rootStat.isDirectory())
    throw new DeploymentError('UNSAFE_ARTIFACT', '产物目录无效');
  async function walk(path: string) {
    const directoryHandle = await opendir(path);
    for await (const entry of directoryHandle) {
      entriesSeen++;
      if (entriesSeen > maxEntries) throw artifactSizeError(files);
      const full = join(path, entry.name);
      if (entry.isSymbolicLink())
        throw new DeploymentError('UNSAFE_ARTIFACT', '产物不能包含符号链接');
      if (entry.isDirectory()) await walk(full);
      else if (entry.isFile()) {
        const name = relative(root, full).split('\\').join('/');
        if (
          /(^|\/)(?:\.git|node_modules)(?:\/|$)|(^|\/)(?:\.env(?:\..*)?|.*\.(?:sqlite|db|pem|key))$/i.test(
            name,
          )
        )
          throw new DeploymentError(
            'PRIVATE_ARTIFACT',
            '产物包含不允许发布的文件',
          );
        safePath(name, true);
        if (files.length >= limits.count) throw artifactSizeError(files);
        const hash = createHash('sha256');
        let bytes = 0;
        for await (const chunk of createReadStream(full)) {
          bytes += chunk.length;
          totalBytes += chunk.length;
          if (bytes > limits.file || totalBytes > limits.expanded)
            throw artifactSizeError(files);
          hash.update(chunk);
        }
        files.push({ path: name, bytes, sha256: hash.digest('hex') });
      } else throw new DeploymentError('UNSAFE_ARTIFACT', '产物包含特殊文件');
    }
  }
  await walk(root);
  if (enforceLimits) {
    if (
      files.length > ARTIFACT_LIMITS.count ||
      files.some((file) => file.bytes > ARTIFACT_LIMITS.file) ||
      files.reduce((total, file) => total + file.bytes, 0) >
        ARTIFACT_LIMITS.expanded
    )
      throw artifactSizeError(files);
  }
  return files.sort((a, b) => a.path.localeCompare(b.path, 'en'));
}
export async function verifyArtifact(directory: string, releaseId: string) {
  const manifest = await readManifest(`${directory}.manifest.json`);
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
  options: { assetRoot?: string } = {},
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
      stored = await readManifest(`${directory}.manifest.json`);
    } catch (error) {
      if (!(
        error instanceof Error &&
        'code' in error &&
        error.code === 'ENOENT'
      ))
        throw error;
      stored = await readManifest(pending);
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
      const stored = await readManifest(sidecar);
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
  if (bundle.schemaVersion !== 2)
    throw new DeploymentError(
      'LEGACY_RUNTIME_REQUIRED',
      '旧版发布只能复用已保存且校验通过的产物；精确重建需要恢复原版本构建环境',
    );
  await mkdir(dirname(directory), { recursive: true });
  const work = await mkdtemp(join(dirname(directory), '.build-'));
  try {
    let dist: string;
    const publicBundle = publicBuildBundle(bundle);
    if (process.env.SEDGE_THEME_BUILD_MODE === 'trusted-local') {
      const theme = readThemePackage(bundle.theme.packageDigest);
      const result = await executeSiteBuild(
        publicBundle,
        theme.directory,
        work,
      );
      await writeFile(`${directory}.build.log`, result.log, { mode: 0o600 });
      dist = result.directory;
      validateArtifactFiles(await collectArtifact(dist), bundle);
    } else {
      const files = await requestIsolatedBuild(publicBundle);
      dist = join(work, 'output');
      await writeArtifactFiles(files, dist);
    }
    await mergeBundledAssets(dist, bundle.localAssets, options.assetRoot);
    await writeDeliveryHeaders(dist);
    await writeFile(
      join(dist, 'release.json'),
      JSON.stringify({
        schemaVersion: 1,
        releaseId: bundle.releaseId,
        generation: bundle.generation,
      }),
    );
    const files = await inventory(dist, { enforceLimits: false });
    if (
      files.length > ARTIFACT_LIMITS.count ||
      files.some((f) => f.bytes > ARTIFACT_LIMITS.file) ||
      files.reduce((n, f) => n + f.bytes, 0) > ARTIFACT_LIMITS.expanded
    )
      throw artifactSizeError(files);
    const manifest: ArtifactManifest = {
      schemaVersion: 1,
      releaseId: bundle.releaseId,
      generation: bundle.generation,
      bundleSha256: sourceHash,
      theme: {
        packageDigest: bundle.theme.packageDigest,
        runtimeDigest: bundle.theme.runtimeDigest,
      },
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
  } catch (error) {
    if (error instanceof ThemeError) {
      if ('buildLog' in error)
        await writeFile(`${directory}.build.log`, String(error.buildLog), {
          mode: 0o600,
        });
      throw new DeploymentError(
        error.code,
        error.message,
        false,
        'buildLog' in error ? `${directory}.build.log` : undefined,
      );
    }
    throw error;
  } finally {
    await rm(work, { recursive: true, force: true });
  }
}

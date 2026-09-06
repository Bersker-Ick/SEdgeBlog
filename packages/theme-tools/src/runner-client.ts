import { request } from 'node:http';
import { readFile } from 'node:fs/promises';
import type { ContentBundle } from '../../contracts/src/index.ts';
import { themeArchivePath, readThemePackage } from './index.ts';
import { ThemeError, fail } from './errors.ts';
import { ARTIFACT_LIMITS, readZip, type ArchiveFiles } from './zip.ts';
import { validateArtifactFiles, validateBuildInput } from './build.ts';

export interface RuntimeDescriptor {
  schemaVersion: 1;
  runtimeDigest: string;
  nodeVersion: string;
  profile: 'astro-static-v1';
  imageId?: string;
  imageSha256?: string;
}
export function runnerAvailable() {
  return (
    !!(
      process.env.SEDGE_THEME_RUNNER_URL ||
      process.env.SEDGE_THEME_RUNNER_SOCKET
    ) && !!process.env.SEDGE_THEME_RUNNER_TOKEN
  );
}
export function runnerRequest(
  path: '/v1/runtime' | '/v1/build',
  body?: Buffer,
): Promise<Buffer> {
  const token = process.env.SEDGE_THEME_RUNNER_TOKEN,
    socketPath = process.env.SEDGE_THEME_RUNNER_SOCKET;
  if (
    !token ||
    token.length < 32 ||
    (!socketPath && !process.env.SEDGE_THEME_RUNNER_URL)
  )
    fail('THEME_RUNNER_UNAVAILABLE', '主题隔离构建服务尚未配置');
  const url = new URL(
    process.env.SEDGE_THEME_RUNNER_URL || 'http://127.0.0.1:4371',
  );
  if (
    url.protocol !== 'http:' ||
    !['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname) ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    url.pathname !== '/'
  )
    fail(
      'THEME_RUNNER_CONFIG',
      '主题构建服务必须使用本机 HTTP 或独立 Unix socket',
    );
  return new Promise((accept, reject) => {
    const req = request(
      {
        hostname: url.hostname.replace(/^\[|\]$/g, ''),
        port: url.port || 4371,
        socketPath,
        path,
        method: body ? 'POST' : 'GET',
        headers: {
          authorization: `Bearer ${token}`,
          ...(body
            ? {
                'content-type': 'application/json',
                'content-length': body.length,
              }
            : {}),
        },
      },
      (response) => {
        const chunks: Buffer[] = [];
        let size = 0;
        response.on('data', (chunk: Buffer) => {
          size += chunk.length;
          if (size > ARTIFACT_LIMITS.archive) {
            req.destroy();
            reject(
              new ThemeError('THEME_OUTPUT_SIZE', '构建服务返回内容超过限制'),
            );
          } else chunks.push(chunk);
        });
        response.on('error', () =>
          reject(
            new ThemeError('THEME_RUNNER_UNAVAILABLE', '构建服务响应中断'),
          ),
        );
        response.on('end', () => {
          const output = Buffer.concat(chunks);
          if (response.statusCode !== 200) {
            let error;
            try {
              error = JSON.parse(output.toString('utf8')).error;
            } catch {}
            // Only the stable, short public error is accepted; never forward arbitrary container output.
            reject(
              new ThemeError(
                /^THEME_[A-Z_]+$/.test(error?.code)
                  ? error.code
                  : 'THEME_RUNNER_FAILED',
                typeof error?.message === 'string' &&
                  error.message.length <= 300
                  ? error.message
                  : '主题隔离构建未完成',
              ),
            );
          } else accept(output);
        });
      },
    );
    req.setTimeout(290000, () => req.destroy(new Error('timeout')));
    req.on('error', () =>
      reject(
        new ThemeError('THEME_RUNNER_UNAVAILABLE', '无法连接主题隔离构建服务'),
      ),
    );
    req.end(body);
  });
}
export async function readRunnerRuntime(): Promise<RuntimeDescriptor> {
  const value = JSON.parse(
    (await runnerRequest('/v1/runtime')).toString('utf8'),
  );
  if (
    value.schemaVersion !== 1 ||
    !/^[a-f0-9]{64}$/.test(value.runtimeDigest) ||
    !/^sha256:[a-f0-9]{64}$/.test(value.imageId)
  )
    fail('THEME_RUNNER_PROTOCOL', '构建服务环境信息无效');
  return value;
}
export async function requestIsolatedBuild(
  bundle: ContentBundle,
): Promise<ArchiveFiles> {
  validateBuildInput(bundle);
  readThemePackage(bundle.theme.packageDigest);
  const archive = await readFile(themeArchivePath(bundle.theme.packageDigest));
  const body = Buffer.from(
    JSON.stringify({
      schemaVersion: 1,
      bundle,
      archiveBase64: archive.toString('base64'),
    }),
  );
  if (body.length > 48 * 1024 * 1024)
    fail('THEME_BUILD_INPUT', '冻结内容与主题归档总大小超过构建协议限制');
  const output = await runnerRequest('/v1/build', body),
    files = readZip(output, ARTIFACT_LIMITS);
  validateArtifactFiles(files, bundle);
  return files;
}

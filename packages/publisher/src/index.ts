import { readFile, writeFile, mkdtemp, rm, cp } from 'node:fs/promises';
import { join, dirname, resolve } from 'node:path';
import { createReadStream } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { randomUUID } from 'node:crypto';
import {
  DeploymentError,
  verifyArtifact,
  runProcess,
  safeEnvironment,
  readBoundedText,
} from './build.ts';
import { preflightArtifact } from './storage-preflight.ts';
export * from './build.ts';
export * from './storage-preflight.ts';
export interface DeploymentTarget {
  id: string;
  provider: 'cloudflare-pages' | 'edgeone';
  projectName: string;
  environment: 'production' | 'preview';
  branch?: string;
  accountId?: string;
  projectId?: string;
  projectUrl?: string;
  tokenEnv?: string;
  region?: 'china' | 'global';
}
export interface DeploymentResult {
  state: 'verifying' | 'unknown';
  deploymentId: string | null;
  url: string | null;
}
export interface ReconciliationResult {
  state: 'succeeded' | 'failed' | 'unknown' | 'verifying';
  deploymentId?: string;
  url?: string;
  error?: string;
}
const require = createRequire(import.meta.url);
const branchPattern = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$/;
function validBranch(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    branchPattern.test(value) &&
    !value.includes('..') &&
    !value.includes('//') &&
    !value.endsWith('/')
  );
}
function edgeOneEnvironment(target: DeploymentTarget) {
  return target.environment === 'production' ? 'Production' : 'Preview';
}
function edgeOneUsedInProd(value: unknown): boolean | null {
  if (value === true || value === 1) return true;
  if (value === false || value === 0) return false;
  return null;
}
function cloudflareProjectMatches(target: DeploymentTarget, project: any) {
  return (
    project?.name === target.projectName &&
    !project?.source &&
    (!target.projectId || project?.id === target.projectId)
  );
}
function cloudflareDeploymentMatches(
  target: DeploymentTarget,
  branch: string,
  deployment: any,
) {
  const metadata = deployment?.deployment_trigger?.metadata;
  const projectId = deployment?.project_id ?? deployment?.projectId;
  return (
    deployment?.environment === target.environment &&
    metadata?.branch === branch &&
    deployment?.is_skipped !== true &&
    (!target.projectId || projectId === target.projectId)
  );
}
function edgeOneDeploymentMatches(target: DeploymentTarget, deployment: any) {
  const usedInProd = edgeOneUsedInProd(deployment?.UsedInProd);
  return (
    (deployment?.Env ?? deployment?.Environment) ===
      edgeOneEnvironment(target) &&
    usedInProd !== null &&
    (target.environment === 'production' ? usedInProd : !usedInProd)
  );
}
function validate(target: DeploymentTarget) {
  if (
    !/^[a-z0-9][a-z0-9-]{0,62}$/.test(target.projectName) ||
    !['production', 'preview'].includes(target.environment) ||
    !['cloudflare-pages', 'edgeone'].includes(target.provider)
  )
    throw new DeploymentError('TARGET_INVALID', '发布项目配置错误');
  if (target.provider === 'cloudflare-pages') {
    if (!validBranch(target.branch))
      throw new DeploymentError(
        'TARGET_INVALID',
        'Cloudflare 发布分支配置错误',
      );
    if (!/^[a-f0-9]{32}$/.test(target.accountId ?? ''))
      throw new DeploymentError('ACCOUNT_INVALID', 'Cloudflare 账户配置错误');
  } else if (
    typeof target.projectId !== 'string' ||
    !target.projectId ||
    target.projectId.length > 256 ||
    /[\r\n]/.test(target.projectId)
  )
    throw new DeploymentError('PROJECT_MISMATCH', 'EdgeOne 项目身份配置错误');
  if (target.branch !== undefined && !validBranch(target.branch))
    throw new DeploymentError('TARGET_INVALID', '发布分支配置错误');
  if (target.region && !['china', 'global'].includes(target.region))
    throw new DeploymentError('TARGET_INVALID', '发布区域配置错误');
}
function token(target: DeploymentTarget) {
  const value =
    process.env[
      target.tokenEnv ??
        (target.provider === 'cloudflare-pages'
          ? 'CLOUDFLARE_API_TOKEN'
          : 'EDGEONE_PAGES_API_TOKEN')
    ];
  if (!value)
    throw new DeploymentError('TOKEN_MISSING', '缺少发布目标的服务端密钥');
  return value;
}

const providerResponseLimit = 16 * 1024 * 1024;
const resourceResponseLimit = 201 * 1024 * 1024;
async function boundedResponse(response: Response, limit: number) {
  const declared = Number(response.headers.get('content-length'));
  if (Number.isFinite(declared) && declared > limit)
    throw new Error('response exceeds limit');
  if (!response.body) {
    const bytes = new Uint8Array(await response.arrayBuffer());
    if (bytes.byteLength > limit) throw new Error('response exceeds limit');
    return bytes;
  }
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    while (true) {
      const part = await reader.read();
      if (part.done) break;
      total += part.value.byteLength;
      if (total > limit) {
        await reader.cancel();
        throw new Error('response exceeds limit');
      }
      chunks.push(part.value);
    }
  } finally {
    reader.releaseLock();
  }
  const bytes = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return bytes;
}
async function request(
  url: string,
  init: RequestInit = {},
  uncertain = false,
): Promise<any> {
  let response: Response;
  try {
    response = await fetch(url, {
      ...init,
      signal: AbortSignal.timeout(30_000),
      redirect: 'error',
    });
  } catch {
    throw new DeploymentError(
      'PROVIDER_UNREACHABLE',
      '无法确认平台响应',
      uncertain,
    );
  }
  if (!response.ok)
    throw new DeploymentError(
      `PROVIDER_HTTP_${response.status}`,
      '平台拒绝请求或暂不可用',
      uncertain && response.status >= 500,
    );
  try {
    const bytes = await boundedResponse(response, providerResponseLimit);
    return JSON.parse(new TextDecoder().decode(bytes));
  } catch {
    throw new DeploymentError(
      'PROVIDER_RESPONSE',
      '平台响应无法解析',
      uncertain,
    );
  }
}
function cfBase(t: DeploymentTarget) {
  return `https://api.cloudflare.com/client/v4/accounts/${t.accountId}/pages/projects/${encodeURIComponent(t.projectName)}`;
}
async function cf(t: DeploymentTarget, path = '', method = 'GET') {
  const result = await request(
    cfBase(t) + path,
    { method, headers: { Authorization: `Bearer ${token(t)}` } },
    method !== 'GET',
  );
  if (result.success !== true)
    throw new DeploymentError(
      'PROVIDER_REJECTED',
      'Cloudflare 请求未被接受',
      method !== 'GET',
    );
  return result.result;
}
async function eo(
  t: DeploymentTarget,
  action: string,
  data: Record<string, unknown> = {},
  mutation = false,
) {
  const endpoint =
    t.region === 'global'
      ? 'https://pages-api.edgeone.ai/v1'
      : 'https://pages-api.cloud.tencent.com/v1';
  const result = await request(
    endpoint,
    {
      method: 'POST',
      headers: {
        Authorization: `Bearer ${token(t)}`,
        'Content-Type': 'application/json',
      },
      body: JSON.stringify({ Action: action, ...data }),
    },
    mutation,
  );
  if (result.Code !== 0 || result.Data?.Response?.Error)
    throw new DeploymentError(
      'PROVIDER_REJECTED',
      'EdgeOne 请求未被接受',
      mutation,
    );
  return result.Data?.Response ?? {};
}
async function eoProject(t: DeploymentTarget) {
  const data = await eo(t, 'DescribePagesProjects', {
    Filters: [{ Name: 'Name', Values: [t.projectName] }],
    Offset: 0,
    Limit: 10,
    OrderBy: 'CreatedOn',
  });
  const p = data.Projects?.find(
    (p: any) =>
      p.Name === t.projectName &&
      p.Provider === 'Upload' &&
      p.ProjectId === t.projectId,
  );
  if (!p)
    throw new DeploymentError(
      'PROJECT_MISMATCH',
      'EdgeOne 项目不存在或身份、类型不匹配',
    );
  return p;
}

const maxDeploymentPages = 10;
async function cloudflareDeploymentRows(
  target: DeploymentTarget,
  deploymentId: string | null,
) {
  if (deploymentId)
    return [
      await cf(target, `/deployments/${encodeURIComponent(deploymentId)}`),
    ];
  const rows: any[] = [];
  for (let page = 1; page <= maxDeploymentPages; page++) {
    const result = await cf(target, `/deployments?per_page=100&page=${page}`);
    if (!Array.isArray(result) || result.length > 100)
      throw new DeploymentError('PROVIDER_RESPONSE', '平台部署列表响应无效');
    rows.push(...result);
    if (result.length < 100) break;
  }
  return rows;
}
async function edgeOneDeploymentRows(
  target: DeploymentTarget,
  projectId: string,
) {
  const rows: any[] = [];
  for (let page = 0; page < maxDeploymentPages; page++) {
    const data = await eo(target, 'DescribePagesDeployments', {
      ProjectId: projectId,
      Offset: page * 50,
      Limit: 50,
      OrderBy: 'CreatedOn',
      Order: 'Desc',
    });
    const result = data.Deployments;
    if (result === undefined) break;
    if (!Array.isArray(result) || result.length > 50)
      throw new DeploymentError('PROVIDER_RESPONSE', '平台部署列表响应无效');
    rows.push(...result);
    if (result.length < 50) break;
  }
  return rows;
}
export async function inspectTarget(target: DeploymentTarget) {
  validate(target);
  if (target.provider === 'cloudflare-pages') {
    const p = await cf(target);
    if (!cloudflareProjectMatches(target, p))
      throw new DeploymentError(
        'PROJECT_MISMATCH',
        'Cloudflare 项目身份或类型不匹配',
      );
    return {
      projectId: p.id,
      projectName: p.name,
      url: `https://${p.subdomain}`,
      productionBranch: p.production_branch,
    };
  }
  const p = await eoProject(target);
  return {
    projectId: p.ProjectId,
    projectName: p.Name,
    url: `https://${p.PresetDomain}`,
    requiresAccessToken: p.IsTld !== 1,
  };
}
function publicUrl(value: unknown): string | undefined {
  if (typeof value !== 'string') return;
  try {
    const u = new URL(
      value.startsWith('https://') ? value : `https://${value}`,
    );
    if (
      u.protocol !== 'https:' ||
      u.username ||
      u.password ||
      u.search ||
      u.hash
    )
      return;
    return u.origin;
  } catch {
    return;
  }
}
const accessCookies = new Map<
  string,
  { until: number; value: Promise<string> }
>();
// A process serves a fixed set of targets and origins, so the credential cache
// stays bounded and expired entries are swept on refresh.
const accessCookieCapacity = 64;
const accessCookieTtl = 60_000;
function storeAccessCookie(key: string, value: Promise<string>) {
  const now = Date.now();
  for (const [existing, entry] of accessCookies)
    if (entry.until < now) accessCookies.delete(existing);
  const entry = { until: now + accessCookieTtl, value };
  accessCookies.set(key, entry);
  while (accessCookies.size > accessCookieCapacity) {
    const oldest = accessCookies.keys().next().value;
    if (oldest === undefined) break;
    accessCookies.delete(oldest);
  }
  value.catch(() => accessCookies.delete(key));
  return entry;
}
export interface DeploymentResourceOptions {
  method?: 'GET' | 'HEAD';
  range?: string;
  maxBytes?: number;
}
export interface DeploymentResource {
  status: number;
  headers: Record<string, string>;
  body: Uint8Array;
}
async function remoteResource(
  target: DeploymentTarget,
  origin: string,
  path: string,
  requiresToken = false,
  options: DeploymentResourceOptions = {},
): Promise<DeploymentResource> {
  if (!path.startsWith('/') || path.startsWith('//') || /[\\\r\n]/.test(path))
    throw new DeploymentError('RESOURCE_PATH', '无效的部署资源路径');
  if (
    options.maxBytes !== undefined &&
    (!Number.isSafeInteger(options.maxBytes) || options.maxBytes <= 0)
  )
    throw new DeploymentError('RESOURCE_LIMIT', '部署资源读取上限无效');
  const maxBytes = Math.min(
    options.maxBytes ?? resourceResponseLimit,
    resourceResponseLimit,
  );
  const url = new URL(path, origin);
  if (url.origin !== origin)
    throw new DeploymentError('RESOURCE_PATH', '资源必须位于指定部署');
  url.searchParams.delete('eo_token');
  url.searchParams.delete('eo_time');
  const headers: Record<string, string> = { 'Cache-Control': 'no-cache' };
  if (options.range) {
    if (!/^bytes=(?:\d+-\d*|-\d+)$/.test(options.range))
      throw new DeploymentError('RESOURCE_RANGE', '资源读取范围无效');
    headers.Range = options.range;
  }
  if (requiresToken) {
    const key = `${target.id}:${origin}`;
    let cached = accessCookies.get(key);
    if (!cached || cached.until < Date.now()) {
      const value = eo(target, 'DescribePagesEncipherToken', {
        Text: url.hostname,
      }).then((data) => {
        if (
          typeof data.Token !== 'string' ||
          !Number.isFinite(Number(data.Timestamp))
        )
          throw new DeploymentError('ACCESS_TOKEN', '无法获取测试域访问凭据');
        return `eo_token=${encodeURIComponent(data.Token)}; eo_time=${Number(data.Timestamp)}`;
      });
      cached = storeAccessCookie(key, value);
    }
    headers.Cookie = await cached.value;
  }
  let response: Response;
  try {
    response = await fetch(url, {
      method: options.method || 'GET',
      headers,
      redirect: 'manual',
      signal: AbortSignal.timeout(30_000),
    });
  } catch {
    throw new DeploymentError('RESOURCE_UNREACHABLE', '部署资源暂不可读取');
  }
  const clean: Record<string, string> = {};
  for (const key of [
    'content-type',
    'cache-control',
    'content-encoding',
    'etag',
    'last-modified',
    'content-length',
    'content-range',
    'accept-ranges',
    'content-disposition',
    'x-content-type-options',
    'content-security-policy',
    'referrer-policy',
  ]) {
    const value = response.headers.get(key);
    if (value && key !== 'content-encoding') clean[key] = value;
  }
  const location = response.headers.get('location');
  if (location) {
    const destination = new URL(location, url);
    if (destination.origin === origin) {
      destination.searchParams.delete('eo_token');
      destination.searchParams.delete('eo_time');
      clean.location = destination.pathname + destination.search;
    } else
      throw new DeploymentError(
        'RESOURCE_REDIRECT',
        '部署资源重定向到不同来源',
      );
  }
  let body: Uint8Array;
  try {
    body = await boundedResponse(response, maxBytes);
  } catch {
    throw new DeploymentError('RESOURCE_LIMIT', '部署资源超过读取上限');
  }
  return {
    status: response.status,
    headers: clean,
    body,
  };
}
/** Read only. Authentication cookies remain in this process; responses omit Set-Cookie and signed URLs. */
export async function readDeploymentResource(
  target: DeploymentTarget,
  path: string,
  deploymentId?: string,
  options: DeploymentResourceOptions = {},
): Promise<DeploymentResource> {
  validate(target);
  if (target.provider === 'cloudflare-pages') {
    const data = deploymentId
      ? await cf(target, `/deployments/${encodeURIComponent(deploymentId)}`)
      : await cf(target);
    if (deploymentId) {
      if (!cloudflareDeploymentMatches(target, target.branch!, data))
        throw new DeploymentError('RESOURCE_IDENTITY', '部署身份与目标不匹配');
    } else if (!cloudflareProjectMatches(target, data)) {
      throw new DeploymentError(
        'PROJECT_MISMATCH',
        'Cloudflare 项目身份或类型不匹配',
      );
    }
    const origin = publicUrl(
      deploymentId ? data.url : (target.projectUrl ?? data.subdomain),
    );
    if (!origin)
      throw new DeploymentError('RESOURCE_ORIGIN', '部署访问地址无效');
    return remoteResource(target, origin, path, false, options);
  }
  const project = await eoProject(target);
  let origin = publicUrl(target.projectUrl ?? project.PresetDomain);
  if (deploymentId) {
    const rows = await edgeOneDeploymentRows(target, project.ProjectId);
    const d = rows.find((item: any) => item.DeploymentId === deploymentId);
    if (!d)
      throw new DeploymentError('DEPLOYMENT_MISSING', '未找到指定项目中的部署');
    if (!edgeOneDeploymentMatches(target, d))
      throw new DeploymentError('RESOURCE_IDENTITY', '部署身份与目标不匹配');
    origin = publicUrl(d.PreviewUrl);
  }
  if (!origin) throw new DeploymentError('RESOURCE_ORIGIN', '部署访问地址无效');
  return remoteResource(target, origin, path, project.IsTld !== 1, options);
}
export function redactProviderDiagnostic(text: string, secrets: string[] = []) {
  let clean = text;
  for (const secret of secrets
    .filter(Boolean)
    .sort((a, b) => b.length - a.length))
    clean = clean.split(secret).join('[REDACTED]');
  return clean
    .replace(/Bearer\s+[^\s"']+/gi, 'Bearer [REDACTED]')
    .replace(/(?:eo_token|eo_time)=([^&\s"']+)/g, 'credential=[REDACTED]')
    .replace(
      /eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+/g,
      '[REDACTED_JWT]',
    );
}
async function matchesRelease(
  target: DeploymentTarget,
  url: string,
  releaseId: string,
) {
  try {
    const resource = await remoteResource(target, url, '/release.json', false, {
      maxBytes: 64 * 1024,
    });
    if (resource.status !== 200) return false;
    const data = JSON.parse(Buffer.from(resource.body).toString('utf8'));
    return data.releaseId === releaseId;
  } catch {
    return false;
  }
}
async function cfDeploy(
  t: DeploymentTarget,
  directory: string,
  releaseId: string,
): Promise<DeploymentResult> {
  const project = await cf(t);
  if (!cloudflareProjectMatches(t, project))
    throw new DeploymentError(
      'PROJECT_MISMATCH',
      'Cloudflare 项目必须是已配置的 Direct Upload 项目',
    );
  const branch = t.branch!;
  if (
    typeof project.production_branch !== 'string' ||
    !project.production_branch ||
    (t.environment === 'preview' && branch === project.production_branch) ||
    (t.environment === 'production' && branch !== project.production_branch)
  )
    throw new DeploymentError(
      'ENVIRONMENT_MISMATCH',
      '发布分支与所选生产或预览环境不一致',
    );
  const uploadToken = await cf(t, '/upload-token');
  if (typeof uploadToken.jwt !== 'string')
    throw new DeploymentError('UPLOAD_CREDENTIALS', '平台未提供有效上传凭据');
  const work = await mkdtemp(join(tmpdir(), 'sedge-cf-'));
  try {
    await cp(directory, join(work, 'artifact'), { recursive: true });
    const bin = join(
      dirname(require.resolve('wrangler/package.json')),
      'bin/wrangler.js',
    );
    const outputManifest = join(work, 'upload-manifest.json');
    let result;
    try {
      result = await runProcess(
        [
          bin,
          'pages',
          'project',
          'upload',
          join(work, 'artifact'),
          '--output-manifest-path',
          outputManifest,
        ],
        work,
        safeEnvironment({
          HOME: work,
          CLOUDFLARE_API_TOKEN: uploadToken.jwt,
          CF_PAGES_UPLOAD_JWT: uploadToken.jwt,
          WRANGLER_SEND_METRICS: 'false',
        }),
        300_000,
      );
    } catch {
      throw new DeploymentError(
        'UPLOAD_FAILED',
        '静态资源上传未完成，未提交部署',
      );
    }
    if (result.code !== 0) {
      const logPath = `${directory}.cloudflare-upload.log`;
      await writeFile(
        logPath,
        redactProviderDiagnostic(`${result.stdout}\n${result.stderr}`, [
          uploadToken.jwt,
          token(t),
        ]),
        { mode: 0o600 },
      );
      throw new DeploymentError(
        'UPLOAD_FAILED',
        '静态资源上传失败，未提交部署',
        false,
        logPath,
      );
    }
    const manifest = JSON.parse(
      await readBoundedText(outputManifest, 8 * 1024 * 1024),
    );
    const form = new FormData();
    form.set('manifest', JSON.stringify(manifest));
    form.set('branch', branch);
    form.set('commit_message', `sedge:${releaseId}`);
    form.set('commit_dirty', 'true');
    for (const name of ['_headers', '_redirects']) {
      try {
        form.set(name, new Blob([await readFile(join(directory, name))]), name);
      } catch (error) {
        if (!(
          error instanceof Error &&
          'code' in error &&
          error.code === 'ENOENT'
        ))
          throw error;
      }
    }
    let response;
    try {
      response = await request(
        cfBase(t) + '/deployments',
        {
          method: 'POST',
          headers: { Authorization: `Bearer ${token(t)}` },
          body: form,
        },
        true,
      );
    } catch (error) {
      if (error instanceof DeploymentError && error.uncertain)
        return { state: 'unknown', deploymentId: null, url: null };
      throw error;
    }
    if (
      response.success !== true ||
      typeof response.result?.id !== 'string' ||
      !cloudflareDeploymentMatches(t, branch, response.result)
    )
      return { state: 'unknown', deploymentId: null, url: null };
    return {
      state: 'verifying',
      deploymentId: response.result.id,
      url: publicUrl(response.result.url) ?? null,
    };
  } finally {
    await rm(work, { recursive: true, force: true });
  }
}

const tempDeleteBatch = 1000;
function cosCall<T>(
  invoke: (done: (error: unknown, data: T) => void) => void,
  timeoutMs = 30_000,
): Promise<T> {
  return new Promise((done, fail) => {
    const timer = setTimeout(
      () => fail(new Error('TEMP_CLEANUP_TIMEOUT')),
      timeoutMs,
    );
    invoke((error, data) => {
      clearTimeout(timer);
      error
        ? fail(error instanceof Error ? error : new Error('TEMP_CLEANUP'))
        : done(data);
    });
  });
}
/** Best effort removal of this request's own temporary objects. Never throws and never leaves the caller's error. */
async function discardTempObjects(
  cos: any,
  bucket: string,
  region: string,
  keys: string[],
) {
  try {
    for (let offset = 0; offset < keys.length; offset += tempDeleteBatch) {
      await cosCall((done) =>
        cos.deleteMultipleObject(
          {
            Bucket: bucket,
            Region: region,
            Objects: keys
              .slice(offset, offset + tempDeleteBatch)
              .map((Key) => ({ Key })),
            Quiet: true,
          },
          done,
        ),
      );
    }
  } catch (error) {
    // No keys, signed URLs or SDK payloads reach the log.
    console.error(
      JSON.stringify({
        event: 'edgeone_temp_cleanup_failed',
        kind: error instanceof Error ? error.name : 'unknown',
      }),
    );
  }
}

async function eoDeploy(
  t: DeploymentTarget,
  directory: string,
  releaseId: string,
): Promise<DeploymentResult> {
  const project = await eoProject(t);
  const temp = await eo(t, 'DescribePagesCosTempToken', {
    ProjectId: project.ProjectId,
  });
  if (
    !temp.Credentials?.TmpSecretId ||
    !temp.Bucket ||
    !temp.Region ||
    !temp.TargetPath
  )
    throw new DeploymentError('UPLOAD_CREDENTIALS', '平台未提供有效上传位置');
  const COS = require('cos-nodejs-sdk-v5');
  const cos = new COS({
    SecretId: temp.Credentials.TmpSecretId,
    SecretKey: temp.Credentials.TmpSecretKey,
    SecurityToken: temp.Credentials.Token,
    Domain: '{Bucket}.cos.accelerate.myqcloud.com',
    Timeout: 30_000,
    FileParallelLimit: 1,
  });
  const prefix = `${temp.TargetPath}/sedge-${releaseId}-${randomUUID()}`;
  const manifest = await verifyArtifact(directory, releaseId);
  const keys = manifest.files.map((file) => `${prefix}/${file.path}`);
  try {
    // Only temporary objects scoped by this request; failed uploads cannot change the live deployment.
    for (let offset = 0; offset < manifest.files.length; offset += 4) {
      await Promise.all(
        manifest.files.slice(offset, offset + 4).map(async (file) => {
          const body = createReadStream(join(directory, file.path));
          await new Promise<void>((accept, reject) => {
            const timer = setTimeout(() => {
              body.destroy();
              reject(
                new DeploymentError(
                  'UPLOAD_TIMEOUT',
                  '临时文件上传超时，未提交部署',
                ),
              );
            }, 45_000);
            body.on('error', () => {
              clearTimeout(timer);
              reject(
                new DeploymentError(
                  'UPLOAD_FAILED',
                  '临时文件读取失败，未提交部署',
                ),
              );
            });
            cos.putObject(
              {
                Bucket: temp.Bucket,
                Region: temp.Region,
                Key: `${prefix}/${file.path}`,
                Body: body,
                ContentLength: file.bytes,
              },
              (error: unknown) => {
                clearTimeout(timer);
                body.destroy();
                error
                  ? reject(
                      new DeploymentError(
                        'UPLOAD_FAILED',
                        '临时文件上传失败，未提交部署',
                      ),
                    )
                  : accept();
              },
            );
          });
        }),
      );
    }
    let response;
    try {
      response = await eo(
        t,
        'CreatePagesDeployment',
        {
          ProjectId: project.ProjectId,
          ViaMeta: 'Upload',
          Provider: 'Upload',
          Env: t.environment === 'production' ? 'Production' : 'Preview',
          DistType: 'Folder',
          TempBucketPath: prefix,
          BuildFrom: 'CLI',
        },
        true,
      );
    } catch (error) {
      if (error instanceof DeploymentError && error.uncertain)
        return { state: 'unknown', deploymentId: null, url: null };
      throw error;
    }
    if (typeof response.DeploymentId !== 'string')
      return { state: 'unknown', deploymentId: null, url: null };
    return {
      state: 'verifying',
      deploymentId: response.DeploymentId,
      url: null,
    };
  } catch (error) {
    // An uncertain outcome may already be live, so its objects stay for manual reconciliation.
    if (!(error instanceof DeploymentError && error.uncertain))
      await discardTempObjects(cos, temp.Bucket, temp.Region, keys);
    throw error;
  }
}

export async function deployArtifact(
  target: DeploymentTarget,
  artifactDir: string,
  releaseId: string,
): Promise<DeploymentResult> {
  validate(target);
  await verifyArtifact(artifactDir, releaseId);
  const [capacity] = await preflightArtifact(artifactDir, [target]);
  if (capacity.blocked)
    throw new DeploymentError(
      'DEPLOYMENT_CAPACITY_BLOCKED',
      capacity.issues.find((issue) => issue.severity === 'error')!.message,
    );
  return target.provider === 'cloudflare-pages'
    ? cfDeploy(target, resolve(artifactDir), releaseId)
    : eoDeploy(target, resolve(artifactDir), releaseId);
}
export async function reconcileDeployment(
  target: DeploymentTarget,
  deploymentId: string | null,
  releaseId: string,
): Promise<ReconciliationResult> {
  validate(target);
  try {
    if (target.provider === 'cloudflare-pages') {
      const rows = await cloudflareDeploymentRows(target, deploymentId);
      const candidates = rows.filter(
        (d: any) =>
          d.deployment_trigger?.metadata?.commit_message ===
            `sedge:${releaseId}` &&
          (!deploymentId || d.id === deploymentId),
      );
      const d = candidates.find((candidate: any) =>
        cloudflareDeploymentMatches(target, target.branch!, candidate),
      );
      if (!d)
        return {
          state: 'unknown',
          error: candidates.length
            ? '部署身份与目标不匹配'
            : '平台中尚未找到本次发布，保持阻塞并继续核对',
        };
      const status = d.latest_stage?.status;
      const url = publicUrl(d.url);
      if (status === 'failure' || status === 'canceled')
        return { state: 'failed', deploymentId: d.id, error: '平台部署未成功' };
      if (status !== 'success')
        return { state: 'verifying', deploymentId: d.id };
      if (target.environment === 'production') {
        const p = await cf(target);
        if (p.canonical_deployment?.id !== d.id)
          return {
            state: 'unknown',
            deploymentId: d.id,
            error: '此部署尚未成为当前生产版本',
          };
      }
      if (!url || !(await matchesRelease(target, url, releaseId)))
        return {
          state: 'unknown',
          deploymentId: d.id,
          error: '部署状态与公开产物尚未核对一致',
        };
      return { state: 'succeeded', deploymentId: d.id, url };
    }
    const project = await eoProject(target);
    const rows = (
      await edgeOneDeploymentRows(target, project.ProjectId)
    ).filter((d: any) => !deploymentId || d.DeploymentId === deploymentId);
    for (const d of rows) {
      if (!edgeOneDeploymentMatches(target, d)) {
        if (deploymentId)
          return {
            state: 'unknown',
            deploymentId,
            error: '部署身份与目标不匹配',
          };
        continue;
      }
      if (
        deploymentId &&
        ['Fail', 'Failed', 'Failure', 'Canceled'].includes(d.Status)
      )
        return { state: 'failed', deploymentId, error: '平台部署未成功' };
      if (d.Status !== 'Success') {
        if (deploymentId) return { state: 'verifying', deploymentId };
        continue;
      }
      const url =
        publicUrl(d.PreviewUrl) ||
        (target.environment === 'production'
          ? publicUrl(target.projectUrl ?? project.PresetDomain)
          : undefined);
      if (url) {
        const resource = await remoteResource(
          target,
          url,
          '/release.json',
          project.IsTld !== 1,
          { maxBytes: 64 * 1024 },
        );
        let published;
        try {
          published = JSON.parse(Buffer.from(resource.body).toString('utf8'));
        } catch {}
        if (resource.status === 200 && published?.releaseId === releaseId)
          return { state: 'succeeded', deploymentId: d.DeploymentId, url };
      }
    }
    return {
      state: 'unknown',
      ...(deploymentId ? { deploymentId } : {}),
      error: '平台部署或公开产物尚未核对一致；保持目标阻塞',
    };
  } catch {
    return {
      state: 'unknown',
      ...(deploymentId ? { deploymentId } : {}),
      error: '平台核对暂不可用；保持目标阻塞',
    };
  }
}
export async function removeDeployment(
  target: DeploymentTarget,
  deploymentId: string,
  releaseId: string,
  verification?: { url?: string | null; paths: string[] },
): Promise<{ state: 'deleted' | 'blocked' | 'unknown'; error?: string }> {
  validate(target);
  if (target.provider === 'edgeone')
    return {
      state: 'blocked',
      error:
        'EdgeOne 当前适配器没有已验证的历史部署删除接口，需要在对应项目控制台删除并核对',
    };
  try {
    let d;
    try {
      d = await cf(target, `/deployments/${encodeURIComponent(deploymentId)}`);
    } catch (error) {
      if (!(
        error instanceof DeploymentError && error.code === 'PROVIDER_HTTP_404'
      ))
        throw error;
      // The API record may already be gone while the historical CDN URL still serves content.
      // In that case, only repeat public verification; never send another DELETE.
    }
    if (d) {
      if (
        d.deployment_trigger?.metadata?.commit_message !== `sedge:${releaseId}`
      )
        return { state: 'blocked', error: '历史部署不属于指定发布' };
      if (!cloudflareDeploymentMatches(target, target.branch!, d))
        return { state: 'blocked', error: '历史部署身份与目标不匹配' };
      const project = await cf(target);
      if (project.canonical_deployment?.id === deploymentId)
        return { state: 'blocked', error: '先完成清理发布，再删除历史部署' };
      await cf(
        target,
        `/deployments/${encodeURIComponent(deploymentId)}`,
        'DELETE',
      );
    }
    const origin = publicUrl(verification?.url ?? d?.url);
    if (!origin || !verification)
      return {
        state: 'unknown',
        error: '缺少历史访问地址或正文路径，无法确认旧副本已不可读',
      };
    for (const initialPath of new Set([
      '/release.json',
      ...verification.paths,
    ])) {
      let path = initialPath;
      let gone = false;
      for (let redirect = 0; redirect < 4; redirect++) {
        const resource = await remoteResource(target, origin, path, false, {
          maxBytes: 1024 * 1024,
        });
        if ([404, 410].includes(resource.status)) {
          gone = true;
          break;
        }
        if (
          ![301, 302, 303, 307, 308].includes(resource.status) ||
          !resource.headers.location
        )
          break;
        path = resource.headers.location;
      }
      if (!gone)
        return {
          state: 'unknown',
          error: '历史地址仍可访问或状态未明，等待平台缓存失效后再核对',
        };
    }
    return { state: 'deleted' };
  } catch (error) {
    return { state: 'unknown', error: '历史部署清理结果待核对' };
  }
}

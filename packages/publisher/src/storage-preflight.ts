import { statfs } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import type {
  DeploymentCapacityIssue,
  DeploymentCapacityReport,
} from '../../contracts/src/storage.ts';
import { ARTIFACT_LIMITS } from '../../theme-tools/src/zip.ts';
import {
  readBoundedText,
  verifyArtifact,
  sha256,
  type ArtifactManifest,
} from './build.ts';
import type { DeploymentTarget } from './index.ts';
import type { ContentBundle } from '../../contracts/src/index.ts';
import { bundledAssetPath } from './bundled-assets.ts';

export const CAPACITY_POLICY_VERSION = '2026-09-06.2';
export const CAPACITY_POLICIES = {
  'cloudflare-pages': {
    product: 'Cloudflare Pages',
    plan: 'Free baseline (no paid increase)',
    method: 'Wrangler Direct Upload',
    scope: 'deployment',
    fileBytes: 25 * 1024 * 1024,
    fileCount: 20_000,
    totalBytes: null,
    remainingBytes: null,
    mediaRange: 'not-observed-in-direct-upload-acceptance',
    mediaRangeCheckedAt: '2026-09-06',
    sourceUrl: 'https://developers.cloudflare.com/pages/platform/limits/',
    checkedAt: '2026-09-06',
  },
  edgeone: {
    product: 'EdgeOne Makers',
    plan: 'Free',
    method: 'CLI folder upload',
    scope: 'site shared across projects and retained deployments',
    fileBytes: 25_000_000,
    fileCount: 20_000,
    totalBytes: 5_000_000_000,
    remainingBytes: null,
    sourceUrl: 'https://cloud.tencent.com/document/product/1552/132789',
    checkedAt: '2026-09-06',
  },
} as const;
export async function preflightArtifact(
  directory: string,
  targets: DeploymentTarget[],
): Promise<DeploymentCapacityReport[]> {
  const stored = JSON.parse(
    await readBoundedText(`${directory}.manifest.json`, 8 * 1024 * 1024),
  ) as ArtifactManifest;
  const manifest = await verifyArtifact(directory, stored.releaseId);
  const filesystem = await statfs(tmpdir());
  return capacityReportsForFiles(manifest.files, targets, {
    artifactSha256: manifest.sha256,
    availableDiskBytes: filesystem.bavail * filesystem.bsize,
  });
}
export function capacityReportsForFiles(
  files: ArtifactManifest['files'],
  targets: DeploymentTarget[],
  options: {
    artifactSha256: string;
    stage?: 'input' | 'artifact';
    availableDiskBytes?: number;
  },
): DeploymentCapacityReport[] {
  for (const file of files) {
    if (!Number.isSafeInteger(file.bytes) || file.bytes < 0)
      throw new Error('artifact file size is invalid');
  }
  const totalBytes = files.reduce((total, file) => {
    const next = total + file.bytes;
    if (!Number.isSafeInteger(next))
      throw new Error('artifact total size is invalid');
    return next;
  }, 0);
  const largestFile = [...files].sort(
    (a, b) => b.bytes - a.bytes || a.path.localeCompare(b.path, 'en'),
  )[0];
  const localAssets = files.some((file) => file.path.startsWith('_media/'));
  const stage = options.stage || 'artifact';
  return targets.map((target) => {
    const policy = CAPACITY_POLICIES[target.provider];
    const issues: DeploymentCapacityIssue[] = [];
    const measure = (
      code: string,
      actual: number,
      limit: number,
      message: string,
      path?: string,
    ) => {
      if (actual > limit)
        issues.push({ code, severity: 'error', message, path, actual, limit });
      else if (actual >= limit * 0.8)
        issues.push({
          code: `${code}_${actual >= limit * 0.9 ? '90' : '80'}`,
          severity: 'warning',
          message: `${message}（已达到限额的 ${Math.floor((actual / limit) * 100)}%）`,
          path,
          actual,
          limit,
        });
    };
    measure(
      'LOCAL_TOTAL_BYTES',
      totalBytes,
      ARTIFACT_LIMITS.expanded,
      '站点总体积接近或超过当前部署包处理预算，请减少随站素材',
    );
    measure(
      'LOCAL_FILE_COUNT',
      files.length,
      ARTIFACT_LIMITS.count,
      '站点文件数量接近或超过当前处理预算',
    );
    measure(
      'PROVIDER_FILE_COUNT',
      files.length,
      policy.fileCount,
      '站点文件数量接近或超过目标平台限制',
    );
    for (const file of files) {
      measure(
        'LOCAL_FILE_BYTES',
        file.bytes,
        ARTIFACT_LIMITS.file,
        '文件接近或超过本机处理上限，请转存到对象存储',
        file.path,
      );
      measure(
        'PROVIDER_FILE_BYTES',
        file.bytes,
        policy.fileBytes,
        '文件接近或超过目标平台单文件上限，请转存到对象存储',
        file.path,
      );
    }
    // Wrangler stages a complete second copy. Reserve a further copy for SDK work.
    if (
      target.provider === 'cloudflare-pages' &&
      options.availableDiskBytes !== undefined &&
      options.availableDiskBytes < totalBytes * 2
    )
      issues.push({
        code: 'UPLOAD_DISK_BUDGET',
        severity: 'error',
        message: '临时磁盘空间不足以准备 Cloudflare 上传，请释放空间后重试',
        actual: totalBytes * 2,
        limit: options.availableDiskBytes,
      });
    if (target.provider === 'edgeone' && localAssets && stage === 'artifact')
      issues.push({
        code: 'PROVIDER_REMAINING_UNKNOWN',
        severity: 'warning',
        message:
          '无法确认 EdgeOne 剩余存储空间，请核对平台用量；该站点下所有项目与保留部署共享容量',
      });
    if (target.provider === 'cloudflare-pages' && stage === 'artifact') {
      const mediaFiles = files.filter((file) =>
        /^_media\/.*\.(mp3|m4a|ogg|oga|opus|wav|mp4|webm)$/.test(file.path),
      );
      if (mediaFiles.length)
        issues.push({
          code: 'PROVIDER_MEDIA_RANGE_UNAVAILABLE',
          severity: 'warning',
          message: `本包有 ${mediaFiles.length} 个随站音视频。Cloudflare Pages 当前会返回完整文件，可能影响起播和拖动进度；建议转存到对象存储或选择 EdgeOne`,
          path: mediaFiles[0].path,
          actual: mediaFiles.length,
        });
    }
    if (stage === 'input')
      for (const issue of issues)
        issue.message = `随站素材预检查：${issue.message}；最终站点尚未生成`;
    const fingerprint = sha256(
      JSON.stringify({
        artifact: options.artifactSha256,
        stage,
        target,
        policyVersion: CAPACITY_POLICY_VERSION,
        policy,
        local: ARTIFACT_LIMITS,
        issues,
      }),
    );
    return {
      targetId: target.id,
      provider: target.provider,
      artifactSha256: options.artifactSha256,
      stage,
      fingerprint,
      checkedAt: new Date().toISOString(),
      policyVersion: CAPACITY_POLICY_VERSION,
      totalBytes,
      fileCount: files.length,
      largestFile: largestFile
        ? { path: largestFile.path, bytes: largestFile.bytes }
        : null,
      issues,
      blocked: issues.some((i) => i.severity === 'error'),
      needsAcknowledgement: issues.some((i) => i.severity === 'warning'),
    };
  });
}

/** This preliminary report is emitted only when the frozen media alone cannot fit. */
export function preflightBundleInput(
  bundle: ContentBundle,
  targets: DeploymentTarget[],
): DeploymentCapacityReport[] {
  const files = [
    ...new Map(
      (bundle.localAssets || []).map((file) => [
        bundledAssetPath(file),
        { path: bundledAssetPath(file), bytes: file.size, sha256: file.sha256 },
      ]),
    ).values(),
  ].sort((a, b) => a.path.localeCompare(b.path, 'en'));
  if (!files.length) return [];
  const reports = capacityReportsForFiles(files, targets, {
    artifactSha256: sha256(JSON.stringify(bundle)),
    stage: 'input',
  });
  return reports.some((report) => report.blocked) ? reports : [];
}

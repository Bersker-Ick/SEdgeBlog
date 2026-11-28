import type {
  ReleaseSummary,
  DeploymentState,
  ThemeSnapshot,
} from '@sedge/contracts';

export type ReleaseItem = ReleaseSummary & { theme?: ThemeSnapshot | null };

export const deploymentLabels: Record<DeploymentState, string> = {
  queued: '等待发布',
  uploading: '正在上传',
  verifying: '正在核对',
  succeeded: '已上线',
  failed: '发布失败',
  unknown: '结果待核对',
  superseded: '已被后续发布替代',
  blocked: '需要重新确认发布',
};
const active = new Set<DeploymentState>(['queued', 'uploading', 'verifying']);

// Only a target that is still moving means work is in progress. A set of terminal
// states, including a mix of succeeded and superseded, has already finished, so
// it must never be reported as an ongoing publish.
export function releaseStatus(item: ReleaseItem) {
  if (item.state === 'failed') return '构建失败';
  if (item.state === 'queued') return '排队中';
  if (item.state === 'awaiting_builder') return '等待本机构建器';
  if (item.state === 'building') return '正在生成页面';
  if (!item.deployments.length) return '已生成页面，尚未上线';
  if (item.deployments.some((x) => x.state === 'unknown'))
    return '需要核对发布结果';
  if (item.deployments.some((x) => x.state === 'blocked'))
    return '需要重新确认发布';
  if (item.deployments.some((x) => x.state === 'failed'))
    return '部分目标发布失败';
  // A single still-moving target means the publish is ongoing, even when another
  // target already finished.
  if (item.deployments.some((x) => active.has(x.state))) return '正在发布';
  if (
    item.deployments.every(
      (x) => x.state === 'succeeded' || x.state === 'superseded',
    )
  )
    return item.deployments.some((x) => x.state === 'superseded')
      ? '已结束，部分目标已被后续发布替代'
      : '发布完成';
  return '已结束，请查看各目标明细';
}

export function needsAttention(item: ReleaseItem) {
  return (
    item.state === 'queued' ||
    item.state === 'awaiting_builder' ||
    item.state === 'building' ||
    item.state === 'failed' ||
    item.deployments.some((d) =>
      ['unknown', 'blocked', 'failed'].includes(d.state),
    ) ||
    !!item.cleanup?.some((task) => task.state !== 'deleted')
  );
}

export function targetName(target: string) {
  return target.toLowerCase().includes('cloudflare')
    ? 'Cloudflare'
    : target.toLowerCase().includes('edgeone')
      ? 'EdgeOne'
      : target;
}

export function cleanupLabel(state: string) {
  return state === 'deleted'
    ? '已清理'
    : state === 'waiting'
      ? '等待清理'
      : state === 'unknown'
        ? '结果待核对'
        : '需要处理';
}

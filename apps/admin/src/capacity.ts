import type { DeploymentCapacityReport } from '../../../packages/contracts/src/storage';
export interface ReleaseCapacity {
  reports: DeploymentCapacityReport[];
  acknowledged: string[];
}
export function unacknowledgedCapacity(data: ReleaseCapacity) {
  return data.reports.filter(
    (report) =>
      report.needsAcknowledgement &&
      !data.acknowledged.includes(report.fingerprint),
  );
}
export function capacityIsBlocked(data: ReleaseCapacity) {
  return data.reports.some(
    (report) =>
      report.blocked ||
      report.issues.some((issue) => issue.severity === 'error'),
  );
}
export function capacityMediaLocation(
  path: string | undefined,
  releaseId: string,
) {
  const match = path?.match(/^\/?_media\/([a-f0-9-]{36})\//i);
  return {
    path: '/media',
    query: {
      fromRelease: releaseId,
      ...(match ? { versionId: match[1] } : {}),
    },
  };
}

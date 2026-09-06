import { readFile } from 'node:fs/promises';
import { z } from 'zod';
import type { DeploymentCapacityReport } from '@sedge/contracts';
import {
  CAPACITY_POLICIES,
  CAPACITY_POLICY_VERSION,
  preflightArtifact,
  sha256,
  verifyArtifact,
  DeploymentError,
  type DeploymentTarget,
  type ArtifactManifest,
} from '@sedge/publisher';
import { type Db, now, audit } from './db.ts';
import { authorize, type AccountActor } from './authorization.ts';
import { validateReleaseGrant } from './reviews.ts';
import { fail } from './errors.ts';

export function initReleaseCapacity(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS deployment_preflights(release_id TEXT NOT NULL REFERENCES releases(id),target_id TEXT NOT NULL,artifact_sha256 TEXT NOT NULL,fingerprint TEXT NOT NULL,report TEXT NOT NULL,target_snapshot TEXT NOT NULL,quota_snapshot TEXT NOT NULL,checked_at TEXT NOT NULL,PRIMARY KEY(release_id,target_id));
  CREATE TABLE IF NOT EXISTS release_capacity_state(release_id TEXT PRIMARY KEY REFERENCES releases(id),state TEXT NOT NULL,checked_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS release_capacity_acknowledgements(release_id TEXT NOT NULL REFERENCES releases(id),fingerprint TEXT NOT NULL,actor_id TEXT NOT NULL,security_version INTEGER NOT NULL,permissions_version INTEGER NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(release_id,fingerprint));
  CREATE TABLE IF NOT EXISTS release_capacity_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,release_id TEXT NOT NULL REFERENCES releases(id),created_at TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));`);
}
export interface ReleaseCapacityPage {
  reports: DeploymentCapacityReport[];
  acknowledged: string[];
}
type ReleaseRow = {
  id: string;
  revoked: number;
  artifact_dir: string | null;
  targets: string;
};
function releaseOf(db: Db, id: string) {
  const release = db
    .prepare('SELECT id,revoked,artifact_dir,targets FROM releases WHERE id=?')
    .get(id) as ReleaseRow | undefined;
  if (!release) fail(404, 'NOT_FOUND', '发布记录不存在');
  return release;
}
export function releaseCapacityPage(
  db: Db,
  id: string,
  actor?: AccountActor,
): ReleaseCapacityPage {
  initReleaseCapacity(db);
  if (actor) authorize(db, actor, 'content.publish');
  releaseOf(db, id);
  const reports = (
    db
      .prepare(
        'SELECT report FROM deployment_preflights WHERE release_id=? ORDER BY target_id',
      )
      .all(id) as { report: string }[]
  ).map((row) => JSON.parse(row.report) as DeploymentCapacityReport);
  const valid = new Set(reports.map((report) => report.fingerprint));
  const acknowledged = (
    db
      .prepare(
        `SELECT a.fingerprint FROM release_capacity_acknowledgements a JOIN account_profiles p ON p.account_id=a.actor_id WHERE a.release_id=? AND p.status='active' AND p.role IN ('owner','admin','editor') AND p.security_version=a.security_version AND p.permissions_version=a.permissions_version ORDER BY a.fingerprint`,
      )
      .all(id) as { fingerprint: string }[]
  )
    .map((row) => row.fingerprint)
    .filter((fingerprint) => valid.has(fingerprint));
  return { reports, acknowledged };
}
function capacityState(page: ReleaseCapacityPage) {
  if (page.reports.some((report) => report.blocked)) return 'blocked';
  if (
    page.reports.some(
      (report) =>
        report.needsAcknowledgement &&
        !page.acknowledged.includes(report.fingerprint),
    )
  )
    return 'awaiting_ack';
  return 'ready';
}
function persistGateState(db: Db, id: string, page: ReleaseCapacityPage) {
  const state = capacityState(page);
  db.prepare(
    'INSERT INTO release_capacity_state VALUES(?,?,?) ON CONFLICT(release_id) DO UPDATE SET state=excluded.state,checked_at=excluded.checked_at',
  ).run(id, state, now());
  if (state === 'ready') {
    // Only a capacity blocker is resumable here. Authorization/revocation failures stay blocked.
    db.prepare(
      "UPDATE deployments SET state='queued',error=NULL WHERE release_id=? AND state='blocked' AND error LIKE '容量检查：%'",
    ).run(id);
  } else {
    const message =
      state === 'blocked'
        ? page.reports
            .flatMap((report) => report.issues)
            .find((issue) => issue.severity === 'error')!.message
        : '发布前需要确认容量风险，请查看发布容量';
    db.prepare(
      "UPDATE deployments SET state='blocked',error=? WHERE release_id=? AND (state='queued' OR (state='blocked' AND error LIKE '容量检查：%'))",
    ).run(`容量检查：${message}`, id);
  }
  return state === 'ready';
}
export function storeReleaseCapacityReports(
  db: Db,
  id: string,
  targets: DeploymentTarget[],
  reports: DeploymentCapacityReport[],
) {
  initReleaseCapacity(db);
  return db.transaction(() => {
    const targetMap = new Map(targets.map((target) => [target.id, target]));
    db.prepare('DELETE FROM deployment_preflights WHERE release_id=?').run(id);
    for (const report of reports) {
      const target = targetMap.get(report.targetId);
      db.prepare(
        'INSERT INTO deployment_preflights VALUES(?,?,?,?,?,?,?,?)',
      ).run(
        id,
        report.targetId,
        report.artifactSha256,
        report.fingerprint,
        JSON.stringify(report),
        JSON.stringify(target || null),
        JSON.stringify(target ? CAPACITY_POLICIES[target.provider] : null),
        report.checkedAt,
      );
    }
    const current = releaseCapacityPage(db, id);
    return { ...current, allowed: persistGateState(db, id, current) };
  })();
}
/** Every selected target is evaluated as one local transaction before the first upload. */
export async function ensureReleaseCapacity(
  db: Db,
  id: string,
  targets: DeploymentTarget[],
  options: { force?: boolean; owns?: () => boolean } = {},
): Promise<ReleaseCapacityPage & { allowed: boolean }> {
  initReleaseCapacity(db);
  const release = releaseOf(db, id),
    selected = JSON.parse(release.targets) as string[];
  if (release.revoked) fail(409, 'REVOKED_RELEASE', '此发布包含已撤回内容');
  if (!release.artifact_dir)
    fail(409, 'ARTIFACT_MISSING', '站点尚未构建完成，请等待构建后检查容量');
  const targetMap = new Map(targets.map((target) => [target.id, target]));
  const stored = db
    .prepare(
      'SELECT * FROM deployment_preflights WHERE release_id=? ORDER BY target_id',
    )
    .all(id) as {
    target_id: string;
    target_snapshot: string;
    artifact_sha256: string;
    report: string;
    checked_at: string;
  }[];
  const page = releaseCapacityPage(db, id);
  // Waiting confirmations can reuse a short-lived report; an allowed upload and
  // every acknowledgement always re-hash the immutable artifact before acting.
  if (
    !options.force &&
    capacityState(page) !== 'ready' &&
    stored.length === selected.length &&
    stored.length > 0
  ) {
    let manifest: ArtifactManifest | undefined;
    try {
      manifest = JSON.parse(
        await readFile(`${release.artifact_dir}.manifest.json`, 'utf8'),
      );
    } catch {}
    if (
      manifest?.releaseId === id &&
      selected.every((targetId) =>
        stored.some(
          (row) =>
            row.target_id === targetId &&
            row.target_snapshot ===
              JSON.stringify(targetMap.get(targetId) || null) &&
            row.artifact_sha256 === manifest!.sha256 &&
            JSON.parse(row.report).policyVersion === CAPACITY_POLICY_VERSION &&
            Date.now() - Date.parse(row.checked_at) < 60_000,
        ),
      )
    ) {
      if (options.owns && !options.owns()) return { ...page, allowed: false };
      return {
        ...page,
        allowed: db.transaction(() => persistGateState(db, id, page))(),
      };
    }
  }
  const configured = selected
    .map((targetId) => targetMap.get(targetId))
    .filter((target): target is DeploymentTarget => !!target);
  const reports = await preflightArtifact(release.artifact_dir, configured);
  // Missing targets block every target, even if another target would fit.
  if (configured.length !== selected.length) {
    const manifest = await verifyArtifact(release.artifact_dir, id),
      totalBytes = manifest.files.reduce((n, file) => n + file.bytes, 0),
      largest = [...manifest.files].sort((a, b) => b.bytes - a.bytes)[0];
    for (const targetId of selected.filter(
      (targetId) => !targetMap.has(targetId),
    )) {
      const issue = {
        code: 'TARGET_NOT_CONFIGURED',
        severity: 'error' as const,
        message: '发布目标配置缺失，请恢复所选目标配置后再发布',
      };
      reports.push({
        targetId,
        provider: 'unknown',
        artifactSha256: manifest.sha256,
        fingerprint: sha256(
          JSON.stringify({
            artifact: manifest.sha256,
            targetId,
            policyVersion: CAPACITY_POLICY_VERSION,
            issue,
          }),
        ),
        checkedAt: now(),
        policyVersion: CAPACITY_POLICY_VERSION,
        totalBytes,
        fileCount: manifest.files.length,
        largestFile: largest
          ? { path: largest.path, bytes: largest.bytes }
          : null,
        issues: [issue],
        blocked: true,
        needsAcknowledgement: false,
      });
    }
  }
  if (options.owns && !options.owns()) return { ...page, allowed: false };
  return db.transaction(() => {
    const fresh = releaseOf(db, id);
    if (
      fresh.revoked ||
      fresh.artifact_dir !== release.artifact_dir ||
      fresh.targets !== release.targets
    )
      fail(409, 'CAPACITY_CHANGED', '发布内容或目标已改变，请重新读取容量检查');
    return storeReleaseCapacityReports(db, id, targets, reports);
  })();
}
const AcknowledgeInput = z
  .object({
    operationId: z.uuid(),
    fingerprints: z
      .array(z.string().regex(/^[a-f0-9]{64}$/))
      .min(1)
      .max(100),
  })
  .strict();
export async function acknowledgeReleaseCapacity(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
  targets: DeploymentTarget[],
): Promise<ReleaseCapacityPage> {
  const input = AcknowledgeInput.parse(raw),
    fingerprints = [...new Set(input.fingerprints)].sort();
  authorize(db, actor, 'content.publish');
  const release = releaseOf(db, id);
  if (release.revoked) fail(409, 'REVOKED_RELEASE', '此发布包含已撤回内容');
  validateReleaseGrant(db, id);
  if (
    !release.artifact_dir &&
    releaseCapacityPage(db, id).reports.some((report) => report.blocked)
  )
    fail(409, 'CAPACITY_BLOCKED', '随站素材超过已知限制，请转存后重新发布');
  const checked = await ensureReleaseCapacity(db, id, targets, { force: true });
  return db.transaction(() => {
    authorize(db, actor, 'content.publish');
    validateReleaseGrant(db, id);
    if (releaseOf(db, id).revoked)
      fail(409, 'REVOKED_RELEASE', '此发布包含已撤回内容');
    const requestHash = sha256(JSON.stringify({ id, fingerprints }));
    const prior = db
      .prepare(
        'SELECT request_hash FROM release_capacity_operations WHERE actor_id=? AND operation_id=?',
      )
      .get(actor.accountId, input.operationId) as
      { request_hash: string } | undefined;
    if (prior && prior.request_hash !== requestHash)
      fail(409, 'OPERATION_CONFLICT', '同一次操作的容量确认内容已改变');
    const current = releaseCapacityPage(db, id),
      warnings = current.reports.filter(
        (report) => report.needsAcknowledgement,
      );
    if (current.reports.some((report) => report.blocked))
      fail(
        409,
        'CAPACITY_BLOCKED',
        '站点超过已知限制，无法通过风险确认继续发布',
      );
    if (
      JSON.stringify(
        current.reports.map((report) => report.fingerprint).sort(),
      ) !==
      JSON.stringify(checked.reports.map((report) => report.fingerprint).sort())
    )
      fail(409, 'CAPACITY_CHANGED', '容量检查已更新，请重新核对');
    if (
      fingerprints.some(
        (fingerprint) =>
          !warnings.some((report) => report.fingerprint === fingerprint),
      ) ||
      warnings.some(
        (report) =>
          !fingerprints.includes(report.fingerprint) &&
          !current.acknowledged.includes(report.fingerprint),
      )
    )
      fail(409, 'CAPACITY_CHANGED', '容量检查已更新，请重新核对全部未确认风险');
    for (const fingerprint of fingerprints)
      db.prepare(
        'INSERT INTO release_capacity_acknowledgements VALUES(?,?,?,?,?,?) ON CONFLICT(release_id,fingerprint) DO UPDATE SET actor_id=excluded.actor_id,security_version=excluded.security_version,permissions_version=excluded.permissions_version,created_at=excluded.created_at',
      ).run(
        id,
        fingerprint,
        actor.accountId,
        actor.securityVersion,
        actor.permissionsVersion,
        now(),
      );
    if (!prior) {
      db.prepare(
        'INSERT INTO release_capacity_operations VALUES(?,?,?,?,?)',
      ).run(actor.accountId, input.operationId, requestHash, id, now());
      audit(db, 'release.capacity.acknowledge', id);
    }
    const result = releaseCapacityPage(db, id);
    persistGateState(db, id, result);
    return result;
  })();
}
export function capacityFailure(db: Db, id: string, error: unknown) {
  initReleaseCapacity(db);
  const message =
    error instanceof DeploymentError
      ? error.message
      : '无法确认冻结站点文件，请检查构建产物后重试';
  db.prepare(
    "UPDATE deployments SET state='blocked',error=? WHERE release_id=? AND (state='queued' OR (state='blocked' AND error LIKE '容量检查：%'))",
  ).run(`容量检查：${message}`, id);
  db.prepare(
    "INSERT INTO release_capacity_state VALUES(?,'blocked',?) ON CONFLICT(release_id) DO UPDATE SET state='blocked',checked_at=excluded.checked_at",
  ).run(id, now());
}

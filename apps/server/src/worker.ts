import { backgroundTasksReady } from './task-authorization.ts';
import { assertBundleScanAccepted } from './bundled-media.ts';
import { runAssetJob, assetRoot } from './assets.ts';
import {
  initReleaseCapacity,
  ensureReleaseCapacity,
  capacityFailure,
  storeReleaseCapacityReports,
} from './release-capacity.ts';
import { maintainAnalytics } from './analytics.ts';
import { runSecurityJobs } from './security-jobs.ts';
import { validateReleaseGrant, queueServiceRefresh } from './reviews.ts';
import { runOperations } from './operations.ts';
import { runReplyNotification } from './moderation.ts';
import { readFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { createHash } from 'node:crypto';
import { type ContentBundle } from '@sedge/contracts';
import {
  buildRelease,
  preflightBundleInput,
  capacityReportsForFiles,
  sha256,
  deployArtifact,
  reconcileDeployment,
  removeDeployment,
  DeploymentError,
  type DeploymentTarget,
} from '@sedge/publisher';
import { type Db, openDb, uid } from './db.ts';
import { loadLocalEnv } from './config.ts';
import { runExtensionJob, type ExtensionHooks } from './extension-jobs.ts';
import { ensureExtensions } from './extensions.ts';
import { runThemePreviewJob } from './theme-previews.ts';
export type WorkerHooks = {
  build: typeof buildRelease;
  deploy: typeof deployArtifact;
  reconcile: typeof reconcileDeployment;
  remove?: typeof removeDeployment;
};
const defaults: WorkerHooks = {
  build: buildRelease,
  deploy: deployArtifact,
  reconcile: reconcileDeployment,
  remove: removeDeployment,
};
type DeploymentRow = {
  id: string;
  release_id: string;
  target: string;
  generation: number;
  state: string;
  provider_id: string | null;
  artifact_dir: string;
  revoked: number;
  bundle: string;
};
export async function readTargets(): Promise<DeploymentTarget[]> {
  return process.env.SEDGE_TARGETS_FILE
    ? JSON.parse(await readFile(process.env.SEDGE_TARGETS_FILE, 'utf8'))
    : [];
}
export function acquireWorker(db: Db, owner: string, ttl = 45_000) {
  return db.transaction(() => {
    const row = db
      .prepare('SELECT owner,expires_at FROM worker_lock WHERE id=1')
      .get() as { owner: string; expires_at: number } | undefined;
    if (row && row.owner !== owner && row.expires_at > Date.now()) return false;
    db.prepare(
      'INSERT INTO worker_lock VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at',
    ).run(owner, Date.now() + ttl);
    return true;
  })();
}
// A target ID is only a local label. Persist the cloud identity independently
// of editable configuration so a pending upload or historical cleanup cannot
// silently move to another project, account, branch, or environment.
function targetIdentity(target: DeploymentTarget) {
  return JSON.stringify([
    target.provider,
    target.accountId ?? null,
    target.projectName,
    target.projectId ?? null,
    target.environment,
    target.branch ?? null,
    target.region ?? 'china',
    target.projectUrl ?? null,
  ]);
}
function deploymentTargetMatches(
  db: Db,
  deploymentId: string,
  releaseId: string,
  target: DeploymentTarget,
  allowInitialBinding = false,
) {
  const bound = db
    .prepare(
      'SELECT target_snapshot FROM deployment_target_bindings WHERE deployment_id=?',
    )
    .get(deploymentId) as { target_snapshot: string } | undefined;
  const preflight =
    bound ||
    (db
      .prepare(
        'SELECT target_snapshot FROM deployment_preflights WHERE release_id=? AND target_id=?',
      )
      .get(releaseId, target.id) as { target_snapshot: string } | undefined);
  const snapshot = preflight ? JSON.parse(preflight.target_snapshot) : null;
  // Current configuration cannot prove where an earlier external write went.
  // Only a first, unsent deployment may acquire a new identity binding.
  if (!snapshot && !allowInitialBinding) return false;
  if (snapshot && targetIdentity(snapshot) !== targetIdentity(target))
    return false;
  db.prepare(
    'INSERT OR IGNORE INTO deployment_target_bindings VALUES(?,?)',
  ).run(deploymentId, JSON.stringify(snapshot || target));
  return true;
}
export async function runWorkerOnce(
  db: Db,
  options: {
    owner?: string;
    targets?: DeploymentTarget[];
    hooks?: WorkerHooks;
    dataDir?: string;
    extensionHooks?: ExtensionHooks;
  } = {},
) {
  if (!backgroundTasksReady(db)) return false;
  initReleaseCapacity(db);
  db.exec(
    'CREATE TABLE IF NOT EXISTS deployment_target_bindings(deployment_id TEXT PRIMARY KEY REFERENCES deployments(id),target_snapshot TEXT NOT NULL)',
  );
  db.exec(
    `INSERT OR IGNORE INTO deployment_target_bindings(deployment_id,target_snapshot) SELECT d.id,p.target_snapshot FROM deployments d JOIN deployment_preflights p ON p.release_id=d.release_id AND p.target_id=d.target WHERE p.target_snapshot!='null'`,
  );
  const owner = options.owner || uid(),
    hooks = options.hooks || defaults;
  const acquired = acquireWorker(db, owner);
  if (!acquired) return false;
  let lockLost = false;
  const heartbeat = setInterval(() => {
    try {
      const changed = db
        .prepare(
          'UPDATE worker_lock SET expires_at=? WHERE id=1 AND owner=? AND expires_at>?',
        )
        .run(Date.now() + 45000, owner, Date.now()).changes;
      if (!changed) lockLost = true;
    } catch {
      lockLost = true;
    }
  }, 10000);
  heartbeat.unref();
  const owns = () =>
    !lockLost &&
    !!db
      .prepare(
        'SELECT 1 FROM worker_lock WHERE id=1 AND owner=? AND expires_at>?',
      )
      .get(owner, Date.now());
  try {
    const targets = options.targets || (await readTargets());
    const targetMap = new Map(targets.map((t) => [t.id, t]));
    if (await runOperations(db, { owner, owns, dataDir: options.dataDir }))
      return true;
    if (!owns()) return false;
    if (await runAssetJob(db, { owner, owns, dataDir: options.dataDir }))
      return true;
    maintainAnalytics(db);
    if (await runSecurityJobs(db, undefined, owns)) return true;
    if (await runReplyNotification(db, undefined, owns)) return true;
    if (!owns()) return false;
    // A dead uploader may already have reached the provider: never automatically replay it.
    db.prepare(
      "UPDATE deployments SET state='unknown',error='进程中断后需要核对远端结果',lease_owner=NULL WHERE state='uploading'",
    ).run();
    db.prepare(
      "UPDATE jobs SET state='queued',lease_owner=NULL WHERE state='running'",
    ).run();
    db.prepare(
      "UPDATE theme_previews SET state='queued' WHERE state='building'",
    ).run();
    const job = db
      .prepare(
        "SELECT j.id,j.release_id,j.attempts,r.bundle,r.revoked FROM jobs j JOIN releases r ON r.id=j.release_id WHERE j.state='queued' AND j.next_attempt<=? ORDER BY r.generation LIMIT 1",
      )
      .get(Date.now()) as
      | {
          id: string;
          release_id: string;
          attempts: number;
          bundle: string;
          revoked: number;
        }
      | undefined;
    if (job) {
      if (job.revoked) {
        db.prepare("UPDATE jobs SET state='cancelled' WHERE id=?").run(job.id);
        db.prepare(
          "UPDATE releases SET state='failed',error='内容已撤回' WHERE id=?",
        ).run(job.release_id);
        return true;
      }
      db.transaction(() => {
        db.prepare(
          "UPDATE jobs SET state='running',attempts=attempts+1,lease_owner=?,lease_until=? WHERE id=?",
        ).run(owner, Date.now() + 45000, job.id);
        db.prepare(
          "UPDATE releases SET state='building',error=NULL WHERE id=?",
        ).run(job.release_id);
      })();
      try {
        const bundle = JSON.parse(job.bundle) as ContentBundle;
        assertBundleScanAccepted(db, bundle);
        const selectedTargets = JSON.parse(
          (
            db
              .prepare('SELECT targets FROM releases WHERE id=?')
              .get(bundle.releaseId) as { targets: string }
          ).targets,
        ) as string[];
        const inputReports = preflightBundleInput(
          bundle,
          targets.filter((target) => selectedTargets.includes(target.id)),
        );
        if (inputReports.length) {
          storeReleaseCapacityReports(
            db,
            bundle.releaseId,
            targets,
            inputReports,
          );
          throw new DeploymentError(
            'DEPLOYMENT_CAPACITY_BLOCKED',
            '随站素材超过已知部署限制，请查看发布容量并转存对应素材',
          );
        }
        const directory = resolve(
          options.dataDir || process.env.SEDGE_DATA_DIR || '.local/data',
          'releases',
          bundle.releaseId,
        );
        const result = await hooks.build(bundle, directory, {
          assetRoot: assetRoot(db, options.dataDir),
        });
        if (!owns()) return true;
        db.transaction(() => {
          assertBundleScanAccepted(db, bundle);
          const revoked = (
            db
              .prepare('SELECT revoked FROM releases WHERE id=?')
              .get(bundle.releaseId) as any
          ).revoked;
          if (revoked) {
            db.prepare(
              "UPDATE releases SET state='failed',error='构建期间内容已撤回' WHERE id=?",
            ).run(bundle.releaseId);
            db.prepare("UPDATE jobs SET state='cancelled' WHERE id=?").run(
              job.id,
            );
            return;
          }
          db.prepare(
            "UPDATE releases SET state='built',artifact_dir=? WHERE id=?",
          ).run(result.directory, bundle.releaseId);
          db.prepare(
            "UPDATE jobs SET state='succeeded',lease_owner=NULL,error=NULL WHERE id=?",
          ).run(job.id);
          const selected = JSON.parse(
            (
              db
                .prepare('SELECT targets FROM releases WHERE id=?')
                .get(bundle.releaseId) as any
            ).targets,
          ) as string[];
          for (const target of selected)
            db.prepare(
              'INSERT OR IGNORE INTO deployments(id,release_id,target,generation) VALUES(?,?,?,?)',
            ).run(uid(), bundle.releaseId, target, bundle.generation);
        })();
      } catch (error) {
        if (owns()) {
          if (error instanceof DeploymentError && error.capacityFiles) {
            const selectedTargets = JSON.parse(
              (
                db
                  .prepare('SELECT targets FROM releases WHERE id=?')
                  .get(job.release_id) as { targets: string }
              ).targets,
            ) as string[];
            storeReleaseCapacityReports(
              db,
              job.release_id,
              targets,
              capacityReportsForFiles(
                error.capacityFiles,
                targets.filter((target) => selectedTargets.includes(target.id)),
                { artifactSha256: sha256(JSON.stringify(error.capacityFiles)) },
              ),
            );
          }
          const message =
            error instanceof DeploymentError
              ? error.message
              : '构建未完成，请查看构建诊断后重试';
          db.transaction(() => {
            db.prepare(
              "UPDATE releases SET state='failed',error=? WHERE id=?",
            ).run(message, job.release_id);
            db.prepare(
              "UPDATE jobs SET state='failed',lease_owner=NULL,error=? WHERE id=?",
            ).run(message, job.id);
          })();
        }
      }
      return true;
    }
    if (
      await runThemePreviewJob(db, {
        build: hooks.build,
        dataDir: options.dataDir,
        owns,
      })
    )
      return true;
    const rows = db
      .prepare(
        "SELECT d.*,r.artifact_dir,r.revoked,r.bundle FROM deployments d JOIN releases r ON r.id=d.release_id WHERE d.state IN ('unknown','verifying','queued') OR (d.state='blocked' AND d.error LIKE '容量检查：%' AND EXISTS(SELECT 1 FROM release_capacity_state cs WHERE cs.release_id=d.release_id AND cs.state IN ('blocked','awaiting_ack'))) ORDER BY CASE WHEN d.state IN ('unknown','verifying') THEN 0 ELSE 1 END,d.generation,d.target",
      )
      .all() as DeploymentRow[];
    // One tick may advance several independent targets, but never more than the
    // budget so the earlier task classes are not starved.
    const deadline = Date.now() + 1000;
    let deploymentProgress = false;
    const seen = new Set<string>();
    for (const d of rows) {
      if (Date.now() > deadline) break;
      if (seen.has(d.target)) continue;
      seen.add(d.target);
      const target = targetMap.get(d.target);
      if (!target) {
        db.prepare(
          "UPDATE deployments SET error='发布目标配置缺失，等待恢复配置' WHERE id=?",
        ).run(d.id);
        continue;
      }
      const bundle = JSON.parse(d.bundle) as ContentBundle;
      try {
        assertBundleScanAccepted(db, bundle);
      } catch {
        db.prepare(
          "UPDATE deployments SET state=CASE WHEN state IN ('queued','blocked') THEN 'blocked' ELSE state END,error='发布引用的附件未通过检查，请移除附件后重新发布' WHERE id=?",
        ).run(d.id);
        continue;
      }
      if (
        d.state !== 'blocked' &&
        !deploymentTargetMatches(
          db,
          d.id,
          d.release_id,
          target,
          d.state === 'queued' && !d.provider_id,
        )
      ) {
        db.prepare('UPDATE deployments SET error=? WHERE id=?').run(
          '发布目标身份已改变或历史快照缺失，请从备份恢复原目标快照与配置后再核对；新项目请使用新的目标名称',
          d.id,
        );
        continue;
      }
      if (d.state === 'unknown' || d.state === 'verifying') {
        const result = await hooks.reconcile(
          target,
          d.provider_id,
          d.release_id,
        );
        if (!owns()) return true;
        try {
          assertBundleScanAccepted(db, bundle);
        } catch {
          db.prepare(
            "UPDATE deployments SET error='发布引用的附件未通过检查，远端结果仍需核对' WHERE id=?",
          ).run(d.id);
          continue;
        }
        db.prepare(
          'UPDATE deployments SET state=?,provider_id=coalesce(?,provider_id),url=coalesce(?,url),error=? WHERE id=?',
        ).run(
          result.state,
          result.deploymentId || null,
          result.url || null,
          result.error || null,
          d.id,
        );
        continue;
      }
      if (d.revoked) {
        db.prepare(
          "UPDATE deployments SET state='blocked',error='内容已撤回' WHERE id=?",
        ).run(d.id);
        continue;
      }
      // Do not upload a newer release while an earlier intent is still building or its cloud result is unresolved.
      const earlier = db
        .prepare(
          "SELECT id,targets FROM releases WHERE generation<? AND state IN ('queued','building') AND revoked=0",
        )
        .all(d.generation) as { id: string; targets: string }[];
      if (
        earlier.some((r) =>
          (JSON.parse(r.targets) as string[]).includes(d.target),
        )
      )
        continue;
      if (
        db
          .prepare(
            "SELECT id FROM deployments WHERE target=? AND id!=? AND state IN ('unknown','uploading','verifying')",
          )
          .get(d.target, d.id)
      )
        continue;
      if (
        db
          .prepare(
            "SELECT id FROM deployments WHERE target=? AND generation>? AND state='succeeded'",
          )
          .get(d.target, d.generation)
      ) {
        db.prepare("UPDATE deployments SET state='superseded' WHERE id=?").run(
          d.id,
        );
        continue;
      }
      try {
        validateReleaseGrant(db, d.release_id);
      } catch {
        db.prepare(
          "UPDATE deployments SET state='blocked',error='发布授权已失效，请重新确认发布' WHERE id=?",
        ).run(d.id);
        continue;
      }
      try {
        const capacity = await ensureReleaseCapacity(
          db,
          d.release_id,
          targets,
          { owns },
        );
        if (!owns()) return true;
        if (!capacity.allowed) {
          // A corrected later release may proceed; this frozen release still
          // requires its own acknowledgement and will be superseded if needed.
          seen.delete(d.target);
          continue;
        }
      } catch (error) {
        if (!owns()) return true;
        capacityFailure(db, d.release_id, error);
        seen.delete(d.target);
        continue;
      }
      const currentDeployment = db
        .prepare('SELECT state,provider_id FROM deployments WHERE id=?')
        .get(d.id) as { state: string; provider_id: string | null };
      if (
        !deploymentTargetMatches(
          db,
          d.id,
          d.release_id,
          target,
          currentDeployment.state === 'queued' &&
            !currentDeployment.provider_id,
        )
      ) {
        db.prepare('UPDATE deployments SET error=? WHERE id=?').run(
          '发布目标身份已改变或历史快照缺失，请从备份恢复原目标快照与配置后再核对；新项目请使用新的目标名称',
          d.id,
        );
        continue;
      }
      db.prepare(
        "UPDATE deployments SET state='uploading',lease_owner=?,lease_until=? WHERE id=?",
      ).run(owner, Date.now() + 45000, d.id);
      try {
        validateReleaseGrant(db, d.release_id);
        assertBundleScanAccepted(db, bundle);
        const result = await hooks.deploy(target, d.artifact_dir, d.release_id);
        if (!owns()) return true;
        assertBundleScanAccepted(db, bundle);
        db.prepare(
          'UPDATE deployments SET state=?,provider_id=?,url=?,lease_owner=NULL WHERE id=?',
        ).run(result.state, result.deploymentId, result.url, d.id);
      } catch (error) {
        if (owns()) {
          const uncertain =
            error instanceof DeploymentError ? error.uncertain : true;
          db.prepare(
            'UPDATE deployments SET state=?,error=?,lease_owner=NULL WHERE id=?',
          ).run(
            uncertain ? 'unknown' : 'failed',
            error instanceof DeploymentError
              ? error.message
              : '平台响应尚未确认',
            d.id,
          );
        }
      }
      deploymentProgress = true;
    }
    if (deploymentProgress) return true;
    // Cleanup requires both provider removal and loss of access to the historical content URL.
    const cleanups = db
      .prepare(
        `SELECT c.*,d.provider_id,d.url,d.generation,d.state as deployment_state,r.bundle,r.artifact_dir FROM cleanup_jobs c JOIN deployments d ON d.id=c.deployment_id JOIN releases r ON r.id=c.release_id WHERE c.state IN ('waiting','unknown') ORDER BY c.updated_at`,
      )
      .all() as any[];
    const cleanupDeadline = Date.now() + 1000;
    let cleanupProgress = false;
    // Historical copies of one target are removed oldest first, so a target
    // still advances at most one cleanup per tick.
    const cleaned = new Set<string>();
    for (const cleanup of cleanups) {
      if (Date.now() > cleanupDeadline) break;
      if (cleaned.has(cleanup.target)) continue;
      const target = targetMap.get(cleanup.target);
      if (!target) continue;
      cleaned.add(cleanup.target);
      if (
        !deploymentTargetMatches(
          db,
          cleanup.deployment_id,
          cleanup.release_id,
          target,
        )
      ) {
        db.prepare(
          'UPDATE cleanup_jobs SET error=?,updated_at=? WHERE id=?',
        ).run(
          '历史发布目标身份已改变或快照缺失，请从备份恢复原目标快照与配置后再清理',
          new Date().toISOString(),
          cleanup.id,
        );
        continue;
      }
      if (!cleanup.provider_id) {
        db.prepare(
          'UPDATE cleanup_jobs SET error=?,updated_at=? WHERE id=?',
        ).run(
          '先核对原发布身份，再清理历史副本',
          new Date().toISOString(),
          cleanup.id,
        );
        continue;
      }
      const current = db
        .prepare(
          `SELECT d.id FROM deployments d JOIN releases r ON r.id=d.release_id WHERE d.target=? AND d.generation>? AND d.state='succeeded' AND r.revoked=0 ORDER BY d.generation DESC LIMIT 1`,
        )
        .get(cleanup.target, cleanup.generation);
      if (!current) continue;
      const paths = new Set<string>();
      if (target.provider === 'cloudflare-pages') {
        try {
          if (!cleanup.artifact_dir) throw Error('Missing artifact manifest');
          const manifest = JSON.parse(
            await readFile(`${cleanup.artifact_dir}.manifest.json`, 'utf8'),
          );
          const digest = (value: string) =>
            createHash('sha256').update(value).digest('hex');
          if (
            manifest.schemaVersion !== 1 ||
            manifest.releaseId !== cleanup.release_id ||
            manifest.generation !== cleanup.generation ||
            manifest.bundleSha256 !== digest(cleanup.bundle) ||
            !Array.isArray(manifest.files) ||
            !manifest.files.length ||
            manifest.sha256 !== digest(JSON.stringify(manifest.files))
          )
            throw Error('Invalid artifact manifest');
          for (const file of manifest.files) {
            if (
              typeof file.path !== 'string' ||
              !file.path ||
              file.path.startsWith('/') ||
              file.path.includes('\\') ||
              file.path
                .split('/')
                .some((part: string) => !part || part === '..' || part === '.')
            )
              throw Error('Invalid artifact path');
            const path =
              '/' + file.path.split('/').map(encodeURIComponent).join('/');
            paths.add(path);
            if (path.endsWith('/index.html')) {
              const directory = path.slice(0, -'index.html'.length);
              paths.add(directory);
              paths.add(directory.replace(/\/$/, '') || '/');
            }
          }
        } catch {
          db.prepare(
            'UPDATE cleanup_jobs SET state=?,error=?,updated_at=? WHERE id=?',
          ).run(
            'unknown',
            '原发布文件清单缺失或校验失败，请从备份恢复该清单后重试清理',
            new Date().toISOString(),
            cleanup.id,
          );
          continue;
        }
      }
      const result = await (hooks.remove || removeDeployment)(
        target,
        cleanup.provider_id,
        cleanup.release_id,
        {
          url: cleanup.url,
          paths: [...paths],
        },
      );
      if (!owns()) return true;
      db.prepare(
        'UPDATE cleanup_jobs SET state=?,error=?,updated_at=? WHERE id=?',
      ).run(
        result.state,
        result.error || null,
        new Date().toISOString(),
        cleanup.id,
      );
      cleanupProgress = true;
    }
    if (cleanupProgress) return true;
    if (
      await runExtensionJob(db, { owner, hooks: options.extensionHooks, owns })
    )
      return true;
    const dirty = db
      .prepare('SELECT changed_at FROM snapshot_dirty WHERE id=1')
      .get() as { changed_at: number } | undefined;
    if (
      dirty &&
      Date.now() - dirty.changed_at >
        Number(process.env.SNAPSHOT_INTERVAL_SECONDS || 900) * 1000
    ) {
      queueServiceRefresh(
        db,
        targets.map((t) => t.id),
      );
      return true;
    }
    return false;
  } finally {
    clearInterval(heartbeat);
    if (owns())
      db.prepare('DELETE FROM worker_lock WHERE id=1 AND owner=?').run(owner);
  }
}
// Diagnostics keep the failing task identifiable without echoing request
// bodies, tokens, storage keys, signed query values or SQL parameters.
const diagnostic = (value: unknown) =>
  (value instanceof Error ? value.message : String(value))
    .slice(0, 500)
    .replace(/([?&][^=&\s]+)=([^&\s]+)/g, '$1=[redacted]')
    .replace(/[A-Za-z0-9+/_-]{24,}={0,2}/g, '[redacted]');
const errorFrames = (value: unknown) =>
  value instanceof Error && value.stack
    ? value.stack.split('\n').slice(1, 6).join(' | ').slice(0, 1000)
    : undefined;
// Expired rate-limit keys, visitor tokens, one-time subscription tokens and
// finished part leases are removed on a fixed cadence. Each statement stands on
// its own so one failure never blocks the rest, and the retention window keeps
// rows a request may still be holding.
export function maintainExpiringRows(db: Db) {
  const epoch = Date.now(),
    stamp = new Date(epoch).toISOString(),
    settled = new Date(epoch - 86400_000).toISOString();
  const steps: [string, () => unknown][] = [
    [
      'theme_preview_tickets',
      () =>
        db
          .prepare('DELETE FROM theme_preview_tickets WHERE expires_at<?')
          .run(stamp),
    ],
    [
      'theme_preview_sessions',
      () =>
        db
          .prepare('DELETE FROM theme_preview_sessions WHERE expires_at<?')
          .run(stamp),
    ],
    [
      'sessions',
      () => db.prepare('DELETE FROM sessions WHERE expires_at<?').run(stamp),
    ],
    [
      'rate_limits',
      () => db.prepare('DELETE FROM rate_limits WHERE expires_at<?').run(epoch),
    ],
    [
      'visitors',
      () => db.prepare('DELETE FROM visitors WHERE expires_at<?').run(settled),
    ],
    [
      'subscription_tokens',
      () =>
        db
          .prepare('DELETE FROM subscription_tokens WHERE expires_at<?')
          .run(settled),
    ],
    [
      'asset_part_leases',
      () =>
        db
          .prepare('DELETE FROM asset_part_leases WHERE expires_at<?')
          .run(epoch),
    ],
  ];
  for (const [table, remove] of steps)
    try {
      db.transaction(remove)();
    } catch (error) {
      console.error(
        JSON.stringify({
          event: 'expiring_rows_cleanup_failed',
          table,
          kind: error instanceof Error ? error.name : 'Unknown',
          message: diagnostic(error),
        }),
      );
    }
}
export function startWorker(db: Db) {
  ensureExtensions(db);
  let stopped = false;
  let running = false;
  const owner = uid();
  let ticks = 0;
  const tick = async () => {
    if (stopped || running) return;
    running = true;
    try {
      await runWorkerOnce(db, { owner });
      if (++ticks % 720 === 0) maintainExpiringRows(db);
    } catch (error) {
      console.error(
        JSON.stringify({
          event: 'worker_error',
          kind: error instanceof Error ? error.name : 'Unknown',
          message: diagnostic(error),
          stack: errorFrames(error),
        }),
      );
    } finally {
      running = false;
    }
  };
  const timer = setInterval(tick, 5000);
  void tick();
  return async () => {
    stopped = true;
    clearInterval(timer);
    while (running) await new Promise((r) => setTimeout(r, 100));
  };
}
if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(resolve(process.argv[1])).href
) {
  loadLocalEnv();
  const db = openDb();
  const stop = startWorker(db);
  for (const signal of ['SIGTERM', 'SIGINT'] as const)
    process.on(signal, async () => {
      await stop();
      db.close();
      process.exit(0);
    });
}

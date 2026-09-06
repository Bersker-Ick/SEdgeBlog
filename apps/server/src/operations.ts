import {
  bindTask,
  validateTask,
  backgroundTasksReady,
  type TaskIdentity,
} from './task-authorization.ts';
import { resolveActor, authorize, type AccountActor } from './authorization.ts';
import {
  createPublicationGrant,
  validateGrant,
  queueAuthorizedRelease,
} from './reviews.ts';
import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { lstat, rm, mkdir, statfs } from 'node:fs/promises';
import { resolve } from 'node:path';
import OSS from 'ali-oss';
import { z } from 'zod';
import {
  OperationsSettingsSchema,
  SchedulePublishInputSchema,
  type OperationsState,
  type PublishSchedule,
} from '../../../packages/contracts/src/operations.ts';
import { type Db, uid, now, audit } from './db.ts';
import { fail, AppError } from './errors.ts';
import { queueRelease } from './content.ts';
import { requireContentPlugin } from './extensions.ts';
import { deploymentTargets } from './config.ts';
import { createFullBackup } from './archive.ts';

export function initOperations(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS ops_settings(id INTEGER PRIMARY KEY CHECK(id=1),value TEXT NOT NULL,revision INTEGER NOT NULL,next_backup_at TEXT,instance_id TEXT NOT NULL,disk TEXT);
 CREATE TABLE IF NOT EXISTS ops_schedules(id TEXT PRIMARY KEY,revision INTEGER NOT NULL,content_id TEXT NOT NULL,content_revision INTEGER NOT NULL,title TEXT NOT NULL,scheduled_at TEXT NOT NULL,targets TEXT NOT NULL,state TEXT NOT NULL,created_at TEXT NOT NULL,error TEXT,release_id TEXT);
 CREATE INDEX IF NOT EXISTS ops_schedules_due ON ops_schedules(state,scheduled_at);
 CREATE TABLE IF NOT EXISTS ops_requests(actor TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,PRIMARY KEY(actor,operation_id));
 CREATE TABLE IF NOT EXISTS ops_backups(id TEXT PRIMARY KEY,trigger TEXT NOT NULL,state TEXT NOT NULL,created_at TEXT NOT NULL,started_at TEXT,finished_at TEXT,backup_id TEXT,size INTEGER,sha256 TEXT,metadata_sha256 TEXT,metadata_size INTEGER,remote_required INTEGER NOT NULL,remote_verified INTEGER NOT NULL DEFAULT 0,local_deleted_at TEXT,attempts INTEGER NOT NULL DEFAULT 0,error TEXT,remote_target TEXT,remote_key TEXT,action TEXT NOT NULL DEFAULT 'backup');
 CREATE TABLE IF NOT EXISTS ops_alerts(id TEXT PRIMARY KEY,source TEXT NOT NULL UNIQUE,kind TEXT NOT NULL,severity TEXT NOT NULL,state TEXT NOT NULL,title TEXT NOT NULL,message TEXT NOT NULL,first_seen_at TEXT NOT NULL,last_seen_at TEXT NOT NULL,acknowledged_at TEXT,resolved_at TEXT,occurrences INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS ops_lock(id INTEGER PRIMARY KEY CHECK(id=1),owner TEXT,expires_at INTEGER NOT NULL);`);
  db.prepare(
    'INSERT OR IGNORE INTO ops_settings VALUES(1,?,1,NULL,?,NULL)',
  ).run(JSON.stringify(OperationsSettingsSchema.parse({})), uid());
}
const settingsRow = (db: Db) =>
  db.prepare('SELECT * FROM ops_settings WHERE id=1').get() as any;
const hash = (value: string | Buffer) =>
  createHash('sha256').update(value).digest('hex');
const rowSchedule = (r: any): PublishSchedule => ({
  id: r.id,
  revision: r.revision,
  contentId: r.content_id,
  contentRevision: r.content_revision,
  title: r.title,
  scheduledAt: r.scheduled_at,
  targets: JSON.parse(r.targets),
  state: r.state,
  createdAt: r.created_at,
  error: r.error,
  releaseId: r.release_id,
});
export function schedules(db: Db, contentId?: string) {
  return (
    db
      .prepare(
        `SELECT * FROM ops_schedules ${contentId ? 'WHERE content_id=?' : ''} ORDER BY created_at DESC LIMIT 100`,
      )
      .all(...(contentId ? [contentId] : [])) as any[]
  ).map(rowSchedule);
}
function receipt<T>(
  db: Db,
  actor: string,
  operationId: string,
  input: unknown,
  execute: () => T,
): T {
  return db.transaction(() => {
    const digest = hash(JSON.stringify(input));
    const prior = db
      .prepare('SELECT * FROM ops_requests WHERE actor=? AND operation_id=?')
      .get(actor, operationId) as any;
    if (prior) {
      if (prior.request_hash !== digest)
        fail(409, 'OPERATION_CONFLICT', '此操作已提交其他内容，请重新操作');
      return JSON.parse(prior.result);
    }
    const result = execute();
    db.prepare('INSERT INTO ops_requests VALUES(?,?,?,?)').run(
      actor,
      operationId,
      digest,
      JSON.stringify(result),
    );
    return result;
  })();
}
function future(value: string) {
  const stamp = Date.parse(value);
  if (stamp <= Date.now() || stamp > Date.now() + 365 * 86400000)
    fail(400, 'INVALID_SCHEDULE', '请选择未来一年内的发布时间');
  return new Date(stamp).toISOString();
}
export function schedulePublish(db: Db, actor: string, raw: unknown) {
  const input = SchedulePublishInputSchema.parse(raw);
  const account = resolveActor(db, actor);
  authorize(db, account, 'content.publish', { contentId: input.contentId });
  return receipt(db, actor, input.operationId, input, () => {
    const scheduledAt = future(input.scheduledAt);
    const r = db
      .prepare(
        'SELECT r.value,c.withdrawn FROM revisions r JOIN contents c ON c.id=r.content_id WHERE r.content_id=? AND r.revision=?',
      )
      .get(input.contentId, input.revision) as any;
    if (!r || r.withdrawn)
      fail(
        409,
        'CONTENT_UNAVAILABLE',
        '这篇内容已撤回或修订不存在，请重新读取',
      );
    const content = JSON.parse(r.value);
    requireContentPlugin(db, content);
    const available = deploymentTargets(),
      targets = input.targets ?? available;
    if (
      new Set(targets).size !== targets.length ||
      targets.some((t) => !available.includes(t))
    )
      fail(400, 'TARGET_UNAVAILABLE', '发布目标已变更，请重新读取');
    const id = uid();
    db.prepare(
      "INSERT INTO ops_schedules VALUES(?,1,?,?,?,?,?,'scheduled',?,NULL,NULL)",
    ).run(
      id,
      input.contentId,
      input.revision,
      content.title,
      scheduledAt,
      JSON.stringify(targets),
      now(),
    );
    const grantId = createPublicationGrant(
      db,
      account,
      [{ id: input.contentId, revision: input.revision }],
      targets,
      input.reason,
    );
    db.prepare('INSERT INTO schedule_grants VALUES(?,?)').run(id, grantId);
    audit(db, 'schedule.create', id);
    return rowSchedule(
      db.prepare('SELECT * FROM ops_schedules WHERE id=?').get(id),
    );
  });
}
export function cancelSchedule(db: Db, id: string, revision: number) {
  const changed = db
    .prepare(
      "UPDATE ops_schedules SET state='cancelled',revision=revision+1 WHERE id=? AND revision=? AND state='scheduled'",
    )
    .run(id, revision);
  if (!changed.changes)
    fail(409, 'SCHEDULE_CHANGED', '计划已变更或开始发布，请重新读取');
  audit(db, 'schedule.cancel', id);
  return { cancelled: true };
}
export function reschedulePublish(
  db: Db,
  actor: string,
  id: string,
  raw: unknown,
) {
  const input = z
    .object({
      operationId: z.uuid(),
      baseRevision: z.number().int().positive(),
      scheduledAt: z.iso.datetime(),
      reason: z.string().trim().max(2000).default(''),
    })
    .strict()
    .parse(raw);
  const account = resolveActor(db, actor);
  authorize(db, account, 'content.publish');
  return receipt(db, actor, input.operationId, { id, ...input }, () => {
    const row = db
      .prepare('SELECT * FROM ops_schedules WHERE id=?')
      .get(id) as any;
    if (!row) fail(404, 'NOT_FOUND', '计划不存在');
    const grantId = createPublicationGrant(
      db,
      account,
      [{ id: row.content_id, revision: row.content_revision }],
      JSON.parse(row.targets),
      input.reason,
    );
    db.prepare('INSERT OR REPLACE INTO schedule_grants VALUES(?,?)').run(
      id,
      grantId,
    );
    const scheduledAt = future(input.scheduledAt);
    const changed = db
      .prepare(
        "UPDATE ops_schedules SET scheduled_at=?,state='scheduled',error=NULL,revision=revision+1 WHERE id=? AND revision=? AND state IN ('failed','cancelled')",
      )
      .run(scheduledAt, id, input.baseRevision);
    if (!changed.changes)
      fail(409, 'SCHEDULE_CHANGED', '计划已变更，请重新读取');
    audit(db, 'schedule.reschedule', id);
    return rowSchedule(
      db.prepare('SELECT * FROM ops_schedules WHERE id=?').get(id),
    );
  });
}
export function updateOperations(db: Db, raw: unknown) {
  const input = z
    .object({
      baseRevision: z.number().int().positive(),
      settings: OperationsSettingsSchema,
    })
    .strict()
    .parse(raw);
  if (input.settings.remoteEnabled) remoteConfig();
  return db.transaction(() => {
    const current = settingsRow(db);
    if (current.revision !== input.baseRevision)
      fail(409, 'SETTINGS_CHANGED', '设置已变更，请重新读取后保存');
    const old = JSON.parse(current.value);
    const next = input.settings.enabled
      ? old.enabled && old.intervalHours === input.settings.intervalHours
        ? current.next_backup_at
        : new Date(
            Date.now() + input.settings.intervalHours * 3600000,
          ).toISOString()
      : null;
    db.prepare(
      'UPDATE ops_settings SET value=?,revision=revision+1,next_backup_at=? WHERE id=1',
    ).run(JSON.stringify(input.settings), next);
    audit(db, 'operations.settings');
    return operationsState(db);
  })();
}
function newBackup(db: Db, trigger: string, identity: TaskIdentity) {
  const id = uid(),
    config = JSON.parse(settingsRow(db).value);
  db.prepare(
    "INSERT INTO ops_backups(id,trigger,state,created_at,remote_required) VALUES(?,?,'queued',?,?)",
  ).run(id, trigger, now(), Number(config.remoteEnabled));
  bindTask(db, 'backup', id, identity, 'backup.manage');
  return { id };
}
export function enqueueBackup(
  db: Db,
  actor: string | AccountActor,
  operationId: string,
) {
  z.uuid().parse(operationId);
  const identity = typeof actor === 'string' ? resolveActor(db, actor) : actor;
  authorize(db, identity, 'backup.manage');
  return receipt(db, identity.accountId, operationId, { kind: 'backup' }, () =>
    newBackup(db, 'manual', identity),
  );
}
export function retryBackup(
  db: Db,
  id: string,
  reconcile = false,
  actor?: AccountActor,
) {
  return db
    .transaction(() => {
      const row = db
        .prepare('SELECT * FROM ops_backups WHERE id=?')
        .get(id) as any;
      if (!row) fail(404, 'BACKUP_MISSING', '备份记录不存在');
      if (
        reconcile
          ? row.state !== 'unknown'
          : row.state !== 'failed' || row.attempts >= 3
      )
        fail(409, 'BACKUP_STATE', '此备份当前不能执行该操作');
      if (actor) bindTask(db, 'backup', id, actor, 'backup.manage');
      else validateTask(db, 'backup', id, 'backup-scheduler');
      db.prepare(
        "UPDATE ops_backups SET state='queued',action=?,error=NULL WHERE id=?",
      ).run(reconcile ? 'check' : 'backup', id);
      return { id };
    })
    .immediate();
}
export function acknowledgeAlert(db: Db, id: string) {
  db.prepare(
    "UPDATE ops_alerts SET state='acknowledged',acknowledged_at=? WHERE id=? AND state='open'",
  ).run(now(), id);
  return { acknowledged: true };
}
function alertAction(db: Db, source: string) {
  if (source.startsWith('ops_backups:'))
    return { actionPath: '#backup-history', actionLabel: '查看备份记录' };
  if (source.startsWith('ops_schedules:')) {
    const row = db
      .prepare(
        'SELECT s.content_id,r.value FROM ops_schedules s JOIN revisions r ON r.content_id=s.content_id AND r.revision=s.content_revision WHERE s.id=?',
      )
      .get(source.slice('ops_schedules:'.length)) as any;
    if (row) {
      const kind = JSON.parse(row.value).kind;
      const section =
        (
          {
            post: 'posts',
            page: 'pages',
            link: 'links',
            moment: 'moments',
            album: 'albums',
          } as Record<string, string>
        )[kind] || 'posts';
      return {
        actionPath: `/${section}/${row.content_id}`,
        actionLabel: '处理发布计划',
      };
    }
  }
  if (source.startsWith('extension_jobs:'))
    return { actionPath: '/plugins', actionLabel: '查看扩展任务' };
  if (source.startsWith('jobs:') || source.startsWith('deployments:'))
    return { actionPath: '/releases', actionLabel: '查看发布记录' };
  return { actionPath: '/backups', actionLabel: '查看备份文件' };
}
export function operationsState(db: Db): OperationsState {
  const row = settingsRow(db);
  let remoteConfigured = true,
    remoteError: null | string = null;
  try {
    remoteConfig();
  } catch (e) {
    remoteConfigured = false;
    remoteError = e instanceof AppError ? e.message : '异地存储配置不可用';
  }
  return {
    settings: JSON.parse(row.value),
    revision: row.revision,
    nextBackupAt: row.next_backup_at,
    remoteConfigured,
    remoteError,
    availableTargets: deploymentTargets(),
    disk: row.disk ? JSON.parse(row.disk) : null,
    backups: (
      db
        .prepare(
          'SELECT * FROM ops_backups ORDER BY created_at DESC,rowid DESC LIMIT 100',
        )
        .all() as any[]
    ).map((r) => ({
      id: r.id,
      trigger: r.trigger,
      state: r.state,
      createdAt: r.created_at,
      startedAt: r.started_at,
      finishedAt: r.finished_at,
      backupId: r.backup_id,
      size: r.size,
      sha256: r.sha256,
      remoteRequired: !!r.remote_required,
      remoteVerified: !!r.remote_verified,
      localAvailable:
        !!r.backup_id &&
        !r.local_deleted_at &&
        !!db.prepare('SELECT 1 FROM backups WHERE id=?').get(r.backup_id),
      attempts: r.attempts,
      error: r.error,
    })),
    alerts: (
      db
        .prepare(
          "SELECT * FROM ops_alerts ORDER BY CASE state WHEN 'open' THEN 0 WHEN 'acknowledged' THEN 1 ELSE 2 END,last_seen_at DESC LIMIT 100",
        )
        .all() as any[]
    ).map((r) => ({
      id: r.id,
      kind: r.kind,
      severity: r.severity,
      state: r.state,
      title: r.title,
      message: r.message,
      firstSeenAt: r.first_seen_at,
      lastSeenAt: r.last_seen_at,
      acknowledgedAt: r.acknowledged_at,
      resolvedAt: r.resolved_at,
      occurrences: r.occurrences,
      ...alertAction(db, r.source),
    })),
  };
}
export function resetOperationsAfterRestore(db: Db) {
  initOperations(db);
  db.exec(
    "UPDATE ops_schedules SET state='cancelled',revision=revision+1,error='备份恢复后已取消，请重新安排' WHERE state='scheduled'; UPDATE ops_backups SET state='failed',error='备份恢复后已停止，请新建备份',attempts=3 WHERE state IN ('queued','running','uploading','checking','unknown'); DELETE FROM ops_lock;",
  );
  const row = settingsRow(db),
    config = JSON.parse(row.value);
  config.enabled = false;
  db.prepare(
    'UPDATE ops_settings SET value=?,revision=revision+1,next_backup_at=NULL,instance_id=? WHERE id=1',
  ).run(JSON.stringify(config), uid());
}

// Backups use independent credentials and a private bucket; never the image client.
function remoteConfig() {
  const env = process.env;
  const accessKeyId = env.SEDGE_BACKUP_OSS_ACCESS_KEY_ID,
    accessKeySecret = env.SEDGE_BACKUP_OSS_ACCESS_KEY_SECRET,
    bucket = env.SEDGE_BACKUP_OSS_BUCKET,
    endpoint = env.SEDGE_BACKUP_OSS_ENDPOINT,
    prefix = env.SEDGE_BACKUP_OSS_PREFIX || 'sedge-backups';
  if (!accessKeyId || !accessKeySecret || !bucket || !endpoint)
    fail(409, 'BACKUP_REMOTE_CONFIG', '请先配置独立的私有异地备份存储');
  let url: URL;
  try {
    url = new URL(endpoint);
  } catch {
    fail(409, 'BACKUP_REMOTE_CONFIG', '异地存储地址无效');
  }
  if (
    url.protocol !== 'https:' ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    url.pathname !== '/' ||
    !/^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/.test(bucket) ||
    bucket === (env.OSS_BUCKET || 'kai-p') ||
    !/^[a-zA-Z0-9][a-zA-Z0-9/_-]{0,120}$/.test(prefix) ||
    prefix.includes('//')
  )
    fail(
      409,
      'BACKUP_REMOTE_CONFIG',
      '异地备份必须使用独立私有桶和 HTTPS 地址',
    );
  return {
    accessKeyId,
    accessKeySecret,
    bucket,
    endpoint: url.origin,
    prefix: prefix.replace(/\/$/, ''),
  };
}
export interface BackupRemote {
  identity: string;
  prefix: string;
  assertPrivate(): Promise<void>;
  inspect(
    key: string,
    expected: { owner: string; sha256: string; size: number },
  ): Promise<boolean>;
  put(
    key: string,
    path: string,
    expected: { owner: string; sha256: string; size: number },
  ): Promise<void>;
}
class RemoteMismatch extends Error {}
export function backupRemote(transport?: OSS): BackupRemote {
  const config = remoteConfig(),
    client = transport || new OSS({ ...config, secure: true, timeout: 60000 });
  return {
    identity: JSON.stringify({
      bucket: config.bucket,
      endpoint: config.endpoint,
      prefix: config.prefix,
    }),
    prefix: config.prefix,
    async assertPrivate() {
      if ((await client.getBucketACL(config.bucket)).acl !== 'private')
        throw new RemoteMismatch('private');
      try {
        const result = await client.getBucketPolicy(config.bucket);
        const policy = (result as any).policy;
        if (!policy) throw new RemoteMismatch('policy');
        const parsed = typeof policy === 'string' ? JSON.parse(policy) : policy;
        for (const statement of parsed.Statement || []) {
          if (
            String(statement.Effect).toLowerCase() === 'allow' &&
            JSON.stringify(statement.Principal).includes('*')
          )
            throw new RemoteMismatch('policy');
        }
      } catch (e) {
        if ((e as any)?.code !== 'NoSuchBucketPolicy') throw e;
      }
    },
    async inspect(key, expected) {
      let head: any;
      try {
        head = await client.head(key);
      } catch (e) {
        if ((e as any)?.code === 'NoSuchKey') return false;
        throw e;
      }
      const headers = head.res.headers;
      if (
        Number(headers['content-length']) !== expected.size ||
        headers['x-oss-meta-owner'] !== expected.owner ||
        headers['x-oss-meta-sha256'] !== expected.sha256 ||
        (await client.getACL(key)).acl !== 'private'
      )
        throw new RemoteMismatch('ownership');
      const result = await client.getStream(key),
        digest = createHash('sha256');
      let size = 0;
      for await (const data of result.stream) {
        size += data.length;
        if (size > expected.size) {
          result.stream.destroy();
          throw new RemoteMismatch('size');
        }
        digest.update(data);
      }
      if (size !== expected.size || digest.digest('hex') !== expected.sha256)
        throw new RemoteMismatch('digest');
      return true;
    },
    async put(key, path, expected) {
      await client.put(key, path, {
        headers: {
          'x-oss-object-acl': 'private',
          'x-oss-forbid-overwrite': 'true',
          'Cache-Control': 'no-store',
          'x-oss-meta-owner': expected.owner,
          'x-oss-meta-sha256': expected.sha256,
        },
      });
    },
  };
}
async function fileDigest(path: string) {
  const meta = await lstat(path);
  if (!meta.isFile() || meta.isSymbolicLink()) throw new Error('invalid file');
  const digest = createHash('sha256');
  for await (const part of createReadStream(path)) digest.update(part);
  return { sha256: digest.digest('hex'), size: meta.size };
}
function alert(
  db: Db,
  source: string,
  active: boolean,
  kind: string,
  title: string,
  message: string,
) {
  const stamp = now(),
    prior = db
      .prepare('SELECT * FROM ops_alerts WHERE source=?')
      .get(source) as any;
  if (!active) {
    if (prior && prior.state !== 'resolved')
      db.prepare(
        "UPDATE ops_alerts SET state='resolved',resolved_at=?,last_seen_at=? WHERE source=?",
      ).run(stamp, stamp, source);
    return;
  }
  if (!prior)
    db.prepare(
      "INSERT INTO ops_alerts VALUES(?,?,?,'warning','open',?,?,?,?,NULL,NULL,1)",
    ).run(uid(), source, kind, title, message, stamp, stamp);
  else
    db.prepare(
      "UPDATE ops_alerts SET state=CASE WHEN state='resolved' THEN 'open' ELSE state END,acknowledged_at=CASE WHEN state='resolved' THEN NULL ELSE acknowledged_at END,resolved_at=NULL,occurrences=occurrences+CASE WHEN state='resolved' THEN 1 ELSE 0 END,last_seen_at=?,title=?,message=? WHERE source=?",
    ).run(stamp, title, message, source);
}
export async function collectOperationsAlerts(
  db: Db,
  root: string,
  owns = () => true,
  diskReader = statfs,
) {
  try {
    await mkdir(root, { recursive: true, mode: 0o700 });
    const disk = await diskReader(root);
    if (!owns()) return;
    const availableBytes = Number(disk.bavail) * Number(disk.bsize),
      totalBytes = Number(disk.blocks) * Number(disk.bsize),
      config = JSON.parse(settingsRow(db).value);
    db.prepare('UPDATE ops_settings SET disk=? WHERE id=1').run(
      JSON.stringify({ availableBytes, totalBytes, measuredAt: now() }),
    );
    alert(
      db,
      'disk',
      availableBytes < config.diskMinimumBytes ||
        (totalBytes > 0 &&
          (availableBytes / totalBytes) * 100 < config.diskMinimumPercent),
      'disk',
      '磁盘空间不足',
      '请清理不再需要的文件或扩容，避免发布与备份失败',
    );
    alert(db, 'disk-check', false, 'disk', '', '');
  } catch {
    if (!owns()) return;
    alert(
      db,
      'disk-check',
      true,
      'disk',
      '无法检查磁盘空间',
      '请检查数据目录权限',
    );
  }
  if (!owns()) return;
  for (const [table, kind, title] of [
    ['ops_backups', 'backup', '备份需要处理'],
    ['ops_schedules', 'task', '定时发布失败'],
    ['jobs', 'task', '站点构建失败'],
    ['deployments', 'task', '站点部署需要处理'],
    ['extension_jobs', 'task', '扩展任务需要处理'],
  ]) {
    for (const row of db
      .prepare(`SELECT id,state FROM ${table}`)
      .all() as any[])
      alert(
        db,
        `${table}:${row.id}`,
        ['failed', 'unknown'].includes(row.state),
        kind!,
        title!,
        '请打开对应记录查看原因并重试或核对结果',
      );
  }
}
async function retainBackups(db: Db, root: string, owns: () => boolean) {
  const config = JSON.parse(settingsRow(db).value),
    rows = db
      .prepare(
        "SELECT * FROM ops_backups WHERE state='succeeded' AND local_deleted_at IS NULL ORDER BY finished_at DESC,rowid DESC",
      )
      .all() as any[];
  for (const row of rows.slice(config.retainCount)) {
    if (!owns()) return;
    try {
      const path = resolve(
        root,
        'backups',
        `${z.uuid().parse(row.backup_id)}.tar.gz`,
      );
      const record = db
        .prepare('SELECT path FROM backups WHERE id=?')
        .get(row.backup_id) as any;
      if (!record || resolve(record.path) !== path) continue;
      const digest = await fileDigest(path),
        meta = await fileDigest(path + '.json');
      if (
        digest.sha256 !== row.sha256 ||
        meta.sha256 !== row.metadata_sha256 ||
        !owns()
      )
        continue;
      await rm(path);
      await rm(path + '.json');
      if (!owns()) return;
      db.transaction(() => {
        db.prepare('DELETE FROM backups WHERE id=?').run(row.backup_id);
        db.prepare('UPDATE ops_backups SET local_deleted_at=? WHERE id=?').run(
          now(),
          row.id,
        );
      })();
    } catch {
      /* Unowned or changed files are preserved for operator review. */
    }
  }
}
export interface OperationsRunOptions {
  dataDir?: string;
  owner?: string;
  owns?: () => boolean;
  remote?: () => BackupRemote;
  getMedia?: (key: string) => Promise<Buffer>;
  diskReader?: typeof statfs;
}
export async function runOperations(
  db: Db,
  options: OperationsRunOptions = {},
): Promise<boolean> {
  const root = resolve(
      options.dataDir || process.env.SEDGE_DATA_DIR || '.local/data',
    ),
    owner = options.owner || uid(),
    external = options.owns || (() => true);
  if (!external() || !backgroundTasksReady(db)) return false;
  const acquired = db
    .prepare(
      'INSERT INTO ops_lock VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at WHERE ops_lock.expires_at<?',
    )
    .run(owner, Date.now() + 900000, Date.now());
  if (!acquired.changes) return false;
  const owns = () =>
    external() &&
    !!db
      .prepare('SELECT 1 FROM ops_lock WHERE id=1 AND owner=? AND expires_at>?')
      .get(owner, Date.now());
  const timer = setInterval(() => {
    if (owns())
      db.prepare('UPDATE ops_lock SET expires_at=? WHERE id=1 AND owner=?').run(
        Date.now() + 900000,
        owner,
      );
  }, 30000);
  timer.unref();
  let worked = false;
  try {
    if (!owns()) return false;
    db.prepare(
      "UPDATE ops_backups SET state=CASE WHEN state IN ('uploading','checking') OR action='check' THEN 'unknown' ELSE 'queued' END,error='上次运行已中断，请核对状态' WHERE state IN ('running','uploading','checking')",
    ).run();
    const due = db
      .prepare(
        "SELECT * FROM ops_schedules WHERE state='scheduled' AND scheduled_at<=? ORDER BY scheduled_at LIMIT 20",
      )
      .all(now()) as any[];
    for (const row of due) {
      if (!owns()) return worked;
      try {
        db.transaction(() => {
          const current = db
            .prepare(
              'SELECT state,revision,scheduled_at FROM ops_schedules WHERE id=?',
            )
            .get(row.id) as any;
          if (
            !current ||
            current.state !== 'scheduled' ||
            current.revision !== row.revision ||
            current.scheduled_at > now()
          )
            return;
          const targets = JSON.parse(row.targets);
          if (targets.some((t: string) => !deploymentTargets().includes(t)))
            fail(409, 'TARGET_UNAVAILABLE', '发布目标已变更，请恢复配置后重排');
          const link = db
            .prepare('SELECT grant_id FROM schedule_grants WHERE schedule_id=?')
            .get(row.id) as any;
          if (!link) fail(409, 'PUBLISH_RECONFIRM', '旧计划需要重新确认发布');
          validateGrant(db, link.grant_id);
          const grant = validateGrant(db, link.grant_id);
          const release = queueAuthorizedRelease(
            db,
            resolveActor(db, grant.username),
            [{ id: row.content_id, revision: row.content_revision }],
            targets,
          );
          db.prepare(
            "UPDATE ops_schedules SET state='queued',revision=revision+1,release_id=?,error=NULL WHERE id=? AND state='scheduled'",
          ).run(release.releaseId, row.id);
        }).immediate();
      } catch (e) {
        db.prepare(
          "UPDATE ops_schedules SET state='failed',revision=revision+1,error=? WHERE id=? AND state='scheduled' AND revision=?",
        ).run(
          e instanceof AppError
            ? e.message
            : '发布准备失败，请检查内容与主题设置后重排',
          row.id,
          row.revision,
        );
      }
      worked = true;
    }
    const settings = settingsRow(db),
      config = JSON.parse(settings.value);
    if (
      config.enabled &&
      settings.next_backup_at &&
      settings.next_backup_at <= now()
    )
      db.transaction(() => {
        const latest = settingsRow(db),
          current = JSON.parse(latest.value);
        if (
          !current.enabled ||
          !latest.next_backup_at ||
          latest.next_backup_at > now()
        )
          return;
        newBackup(db, 'scheduled', { service: 'backup-scheduler' });
        db.prepare('UPDATE ops_settings SET next_backup_at=? WHERE id=1').run(
          new Date(Date.now() + current.intervalHours * 3600000).toISOString(),
        );
      }).immediate();
    await collectOperationsAlerts(db, root, owns, options.diskReader);
    if (!owns()) return worked;
    let row = db
      .prepare(
        "SELECT * FROM ops_backups WHERE state='queued' ORDER BY created_at,rowid LIMIT 1",
      )
      .get() as any;
    if (!row) {
      await retainBackups(db, root, owns);
      return worked;
    }
    worked = true;
    db.prepare(
      'UPDATE ops_backups SET state=?,started_at=?,attempts=attempts+1,error=NULL WHERE id=?',
    ).run(row.action === 'check' ? 'checking' : 'running', now(), row.id);
    let remoteStarted = row.action === 'check';
    const check = () => validateTask(db, 'backup', row.id, 'backup-scheduler');
    const authorizedOwns = () => {
      if (!owns()) return false;
      check();
      return true;
    };
    try {
      check();
      let remote: BackupRemote | undefined;
      if (row.remote_required) {
        remote = (options.remote || backupRemote)();
        await remote.assertPrivate();
        if (!owns()) return worked;
        check();
        if (row.remote_target && row.remote_target !== remote.identity)
          throw new RemoteMismatch('target changed');
        if (!row.remote_target) {
          const key = `${remote.prefix}/${settings.instance_id}/${row.id}.tar.gz`;
          db.prepare(
            'UPDATE ops_backups SET remote_target=?,remote_key=? WHERE id=?',
          ).run(remote.identity, key, row.id);
          row.remote_target = remote.identity;
          row.remote_key = key;
        }
      }
      if (!row.backup_id) {
        if (row.action === 'check') throw new RemoteMismatch('missing receipt');
        const backup = await createFullBackup(db, root, {
          getMedia: options.getMedia,
          owns: authorizedOwns,
        });
        if (!owns()) return worked;
        check();
        const path = resolve(root, 'backups', backup.id + '.tar.gz'),
          digest = await fileDigest(path),
          meta = await fileDigest(path + '.json');
        if (!owns()) return worked;
        check();
        db.prepare(
          'UPDATE ops_backups SET backup_id=?,size=?,sha256=?,metadata_sha256=?,metadata_size=? WHERE id=?',
        ).run(
          backup.id,
          digest.size,
          digest.sha256,
          meta.sha256,
          meta.size,
          row.id,
        );
        row = {
          ...row,
          backup_id: backup.id,
          size: digest.size,
          sha256: digest.sha256,
          metadata_sha256: meta.sha256,
          metadata_size: meta.size,
        };
      }
      const path = resolve(
        root,
        'backups',
        `${z.uuid().parse(row.backup_id)}.tar.gz`,
      );
      if (row.action !== 'check') {
        for (const [file, sha, size] of [
          [path, row.sha256, row.size],
          [path + '.json', row.metadata_sha256, row.metadata_size],
        ]) {
          const digest = await fileDigest(file);
          check();
          if (digest.sha256 !== sha || digest.size !== size)
            throw new RemoteMismatch('local changed');
        }
      }
      if (remote) {
        for (const [key, file, sha256, size] of [
          [row.remote_key, path, row.sha256, row.size],
          [
            row.remote_key + '.json',
            path + '.json',
            row.metadata_sha256,
            row.metadata_size,
          ],
        ]) {
          if (!owns()) return worked;
          check();
          const expected = { owner: row.id, sha256, size };
          const present = await remote.inspect(key, expected);
          if (!owns()) return worked;
          check();
          if (!present) {
            if (row.action === 'check')
              throw new RemoteMismatch('missing object');
            db.prepare(
              "UPDATE ops_backups SET state='uploading' WHERE id=?",
            ).run(row.id);
            remoteStarted = true;
            await remote.put(key, file, expected);
            if (!owns()) return worked;
            check();
            if (!(await remote.inspect(key, expected)))
              throw new Error('verification pending');
          }
        }
      }
      if (!owns()) return worked;
      check();
      db.prepare(
        "UPDATE ops_backups SET state='succeeded',remote_verified=?,finished_at=?,error=NULL,action='backup' WHERE id=?",
      ).run(Number(!!remote), now(), row.id);
      await retainBackups(db, root, owns);
    } catch (e) {
      if (!owns()) return worked;
      const unknown = remoteStarted && !(e instanceof RemoteMismatch);
      db.prepare(
        'UPDATE ops_backups SET state=?,finished_at=?,error=? WHERE id=?',
      ).run(
        unknown ? 'unknown' : 'failed',
        now(),
        unknown
          ? '异地上传结果尚未确认，请核对结果后再决定重试'
          : e instanceof AppError
            ? e.message
            : e instanceof RemoteMismatch
              ? '备份文件、归属或私有存储检查未通过，请检查配置与文件后重试'
              : '备份未完成，请检查数据目录与存储连接后重试',
        row.id,
      );
    }
    await collectOperationsAlerts(db, root, owns, options.diskReader);
    return worked;
  } finally {
    clearInterval(timer);
    db.prepare('DELETE FROM ops_lock WHERE owner=?').run(owner);
  }
}

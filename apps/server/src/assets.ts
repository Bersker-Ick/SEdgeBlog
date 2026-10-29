import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import {
  mkdir,
  open,
  lstat,
  rm,
  link,
  statfs,
} from 'node:fs/promises';
import { resolve, dirname, join, sep } from 'node:path';
import { z } from 'zod';
import {
  ASSET_LIMITS,
  AssetTransferInputSchema,
  AssetShareInputSchema,
  ASSET_PART_BYTES,
  AssetUploadSchema,
  AssetVersionInputSchema,
  AssetPatchSchema,
  ImageRecipeSchema,
  type AssetItem,
  type AssetUploadReceipt,
  type AssetVersion,
  type AssetJob,
  type AssetMediaManifest,
} from '../../../packages/contracts/src/assets.ts';
import { type Db, uid, now, audit } from './db.ts';
import { AppError, fail } from './errors.ts';
import {
  authorize,
  resolveActor,
  ownMedia,
  type AccountActor,
} from './authorization.ts';
import {
  assetProcessorVersion,
  processAssetImage,
  validateAssetType,
  declaredAssetType,
  probeAsset,
  scanAsset,
  assetCapabilities,
  type ScanResult,
  type ProcessedImage,
} from './asset-process.ts';
import {
  AssetObjectMismatch,
  AssetDeliveryError,
  type AssetStorage,
} from './asset-storage.ts';
import type { StoragePolicyBinding } from '../../../packages/contracts/src/storage.ts';
import {
  legacyStorageBinding,
  selectStoragePolicy,
  authorizeStorageBinding,
} from './storage-policies.ts';
import { storageAdapter } from './asset-storage.ts';
import {
  getMedia,
  queryLegacyMedia,
  type MediaItem,
} from './media.ts';
export function initAssets(db: Db) {
  db.exec(`
CREATE TABLE IF NOT EXISTS asset_storage_bindings(entity_type TEXT NOT NULL,entity_id TEXT NOT NULL,binding TEXT NOT NULL,PRIMARY KEY(entity_type,entity_id));
CREATE TABLE IF NOT EXISTS asset_transfers(version_id TEXT PRIMARY KEY,source_version_id TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS asset_sources(id TEXT PRIMARY KEY,account_id TEXT NOT NULL,name TEXT NOT NULL,mime TEXT NOT NULL,kind TEXT NOT NULL,size INTEGER NOT NULL,sha256 TEXT NOT NULL,path TEXT NOT NULL,width INTEGER,height INTEGER,animated INTEGER NOT NULL DEFAULT 0,playable INTEGER NOT NULL DEFAULT 0,scan_state TEXT NOT NULL DEFAULT 'pending',scan_version TEXT,alt TEXT NOT NULL,group_name TEXT NOT NULL,shared INTEGER NOT NULL DEFAULT 0,archived INTEGER NOT NULL DEFAULT 0,revision INTEGER NOT NULL DEFAULT 1,poster_media_id TEXT,created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS asset_versions(id TEXT PRIMARY KEY,source_id TEXT NOT NULL REFERENCES asset_sources(id),recipe TEXT NOT NULL,processor_version TEXT NOT NULL,identity TEXT NOT NULL UNIQUE,state TEXT NOT NULL,media_id TEXT UNIQUE,created_at TEXT NOT NULL,error TEXT);
CREATE TABLE IF NOT EXISTS asset_files(id TEXT PRIMARY KEY,version_id TEXT NOT NULL REFERENCES asset_versions(id),role TEXT NOT NULL,path TEXT NOT NULL,mime TEXT NOT NULL,size INTEGER NOT NULL,sha256 TEXT NOT NULL,width INTEGER,height INTEGER,object_key TEXT,url TEXT,storage_id TEXT,remote_verified INTEGER NOT NULL DEFAULT 0,checkpoint TEXT,UNIQUE(version_id,role));
CREATE TABLE IF NOT EXISTS asset_jobs(id TEXT PRIMARY KEY,version_id TEXT NOT NULL UNIQUE REFERENCES asset_versions(id),actor_id TEXT NOT NULL,username TEXT NOT NULL,security_version INTEGER NOT NULL,permissions_version INTEGER NOT NULL,state TEXT NOT NULL,action TEXT NOT NULL DEFAULT 'process',progress INTEGER NOT NULL DEFAULT 0,attempts INTEGER NOT NULL DEFAULT 0,error TEXT,lease_owner TEXT,lease_until INTEGER,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS asset_uploads(id TEXT PRIMARY KEY,account_id TEXT NOT NULL,request_hash TEXT NOT NULL,name TEXT NOT NULL,mime TEXT NOT NULL,size INTEGER NOT NULL,sha256 TEXT NOT NULL,alt TEXT NOT NULL,group_name TEXT NOT NULL,state TEXT NOT NULL,source_id TEXT,job_id TEXT,expires_at TEXT NOT NULL,created_at TEXT NOT NULL,error TEXT,lease_owner TEXT,lease_until INTEGER);
CREATE TABLE IF NOT EXISTS asset_parts(upload_id TEXT NOT NULL REFERENCES asset_uploads(id),part INTEGER NOT NULL,size INTEGER NOT NULL,sha256 TEXT NOT NULL,path TEXT NOT NULL,PRIMARY KEY(upload_id,part));
CREATE TABLE IF NOT EXISTS asset_part_leases(upload_id TEXT NOT NULL,part INTEGER NOT NULL,owner TEXT NOT NULL,expires_at INTEGER NOT NULL,PRIMARY KEY(upload_id,part));
CREATE TABLE IF NOT EXISTS asset_upload_cleanup(upload_id TEXT PRIMARY KEY,cleaned_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS asset_requests(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));
CREATE TABLE IF NOT EXISTS asset_lock(id INTEGER PRIMARY KEY CHECK(id=1),owner TEXT,expires_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS asset_jobs_queue ON asset_jobs(state,created_at);
`);
}
export function assetStorageBinding(
  db: Db,
  entity: 'upload' | 'version',
  id: string,
): StoragePolicyBinding {
  const row = db
    .prepare(
      'SELECT binding FROM asset_storage_bindings WHERE entity_type=? AND entity_id=?',
    )
    .get(entity, id) as any;
  return row ? JSON.parse(row.binding) : legacyStorageBinding(db);
}
function bindStorage(
  db: Db,
  entity: string,
  id: string,
  binding: StoragePolicyBinding,
) {
  db.prepare('INSERT INTO asset_storage_bindings VALUES(?,?,?)').run(
    entity,
    id,
    JSON.stringify(binding),
  );
}
function storageFields(db: Db, id: string) {
  const binding = assetStorageBinding(db, 'version', id);
  const policy = db
    .prepare('SELECT name FROM storage_policies WHERE id=?')
    .get(binding.policyId) as any;
  return {
    storagePolicyId: binding.policyId,
    storageName: policy?.name || '原存储',
    deliveryMode:
      binding.driver === 'local-bundle'
        ? ('bundled' as const)
        : ('external' as const),
  };
}
export function assetRoot(db: Db, dataDir?: string) {
  if (db.name === ':memory:' && !dataDir)
    fail(500, 'ASSET_DIRECTORY', '内存数据库必须指定隔离素材目录');
  return resolve(
    dataDir || (db.name ? dirname(resolve(db.name)) : ''),
    'assets',
  );
}
function filePath(root: string, path: string) {
  if (
    !/^(sources|versions|uploads)\/[a-f0-9-]{36}\/[a-zA-Z0-9_.-]+$/.test(path)
  )
    throw Error('Asset path is invalid');
  const result = resolve(root, path);
  // 用 path.sep 而不是字面 '/'：Windows 下 resolve 产出反斜杠，写死 '/' 会把
  // 合法路径判成越界。path 已由上面的正则限制为三段安全片段，此处只做冗余校验。
  if (!result.startsWith(root + sep)) throw Error('Asset path escapes root');
  return result;
}
const digest = (value: string | Buffer) =>
  createHash('sha256').update(value).digest('hex');
export async function digestAssetFile(path: string) {
  const entry = await lstat(path);
  if (!entry.isFile() || entry.isSymbolicLink())
    throw Error('Asset file is not regular');
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(path)) hash.update(chunk);
  return { size: entry.size, sha256: hash.digest('hex') };
}
function sourceRow(db: Db, id: string) {
  const row = db
    .prepare('SELECT * FROM asset_sources WHERE id=?')
    .get(id) as any;
  if (!row) fail(404, 'ASSET_MISSING', '素材不存在');
  return row;
}
export function authorizeAsset(
  db: Db,
  actor: AccountActor,
  id: string,
  write = false,
) {
  const fresh = authorize(db, actor, write ? 'media.write' : 'media.read'),
    source = sourceRow(db, id);
  if (
    !['owner', 'admin'].includes(fresh.role) &&
    source.account_id !== fresh.accountId &&
    !(source.shared && !write)
  )
    fail(404, 'ASSET_MISSING', '素材不存在或无权访问');
  return source;
}
function request<T>(
  db: Db,
  actor: AccountActor,
  operationId: string,
  value: unknown,
  execute: () => T,
): T {
  return db
    .transaction(() => {
      authorize(db, actor, 'media.write');
      const hash = digest(JSON.stringify(value)),
        prior = db
          .prepare(
            'SELECT * FROM asset_requests WHERE actor_id=? AND operation_id=?',
          )
          .get(actor.accountId, operationId) as any;
      if (prior) {
        if (prior.request_hash !== hash)
          fail(
            409,
            'ASSET_OPERATION_CONFLICT',
            '此操作已用于其他内容，请重新操作',
          );
        return JSON.parse(prior.result);
      }
      const result = execute();
      db.prepare('INSERT INTO asset_requests VALUES(?,?,?,?)').run(
        actor.accountId,
        operationId,
        hash,
        JSON.stringify(result),
      );
      return result;
    })
    .immediate();
}
function publicVersion(db: Db, row: any): AssetVersion {
  return {
    ...storageFields(db, row.id),
    id: row.id,
    jobId:
      (
        db
          .prepare('SELECT id FROM asset_jobs WHERE version_id=?')
          .get(row.id) as { id: string } | undefined
      )?.id || null,
    sourceId: row.source_id,
    state: row.state,
    recipe: JSON.parse(row.recipe),
    processorVersion: row.processor_version,
    mediaId: row.media_id,
    createdAt: row.created_at,
    error: row.error,
    variants:
      row.state === 'ready'
        ? (
            db
              .prepare(
                'SELECT * FROM asset_files WHERE version_id=? AND remote_verified=1 ORDER BY width,role',
              )
              .all(row.id) as any[]
          ).map((f) => ({
            id: f.id,
            role: f.role,
            url: f.url,
            mime: f.mime,
            size: f.size,
            sha256: f.sha256,
            width: f.width,
            height: f.height,
          }))
        : [],
  };
}
const placeholders = (count: number) =>
  Array.from({ length: count }, () => '?').join(',');
function groupBy(rows: any[], key: string) {
  const result = new Map<string, any[]>();
  for (const row of rows) {
    const list = result.get(row[key]);
    if (list) list.push(row);
    else result.set(row[key], [row]);
  }
  return result;
}
// Hydrates one page of sources with a fixed number of queries instead of the
// per-source queries getAsset() would issue.
function hydrateAssets(
  db: Db,
  actor: AccountActor,
  sources: any[],
): AssetItem[] {
  if (!sources.length) return [];
  const ids = sources.map((s) => s.id),
    versions = db
      .prepare(
        `SELECT * FROM asset_versions WHERE source_id IN (${placeholders(ids.length)}) ORDER BY created_at DESC,rowid DESC`,
      )
      .all(...ids) as any[],
    versionIds = versions.map((v) => v.id),
    files = versionIds.length
      ? (db
          .prepare(
            `SELECT * FROM asset_files WHERE version_id IN (${placeholders(versionIds.length)}) AND remote_verified=1 ORDER BY width,role`,
          )
          .all(...versionIds) as any[])
      : [],
    jobs = versionIds.length
      ? (db
          .prepare(
            `SELECT id,version_id FROM asset_jobs WHERE version_id IN (${placeholders(versionIds.length)})`,
          )
          .all(...versionIds) as any[])
      : [],
    bindings = versionIds.length
      ? (db
          .prepare(
            `SELECT entity_id,binding FROM asset_storage_bindings WHERE entity_type='version' AND entity_id IN (${placeholders(versionIds.length)})`,
          )
          .all(...versionIds) as any[])
      : [],
    posterIds = [
      ...new Set(sources.map((s) => s.poster_media_id).filter(Boolean)),
    ],
    posters = posterIds.length
      ? (db
          .prepare(
            `SELECT id,url FROM media WHERE id IN (${placeholders(posterIds.length)})`,
          )
          .all(...posterIds) as any[])
      : [];
  const versionsBySource = groupBy(versions, 'source_id'),
    filesByVersion = groupBy(files, 'version_id'),
    jobByVersion = new Map(jobs.map((j) => [j.version_id, j.id])),
    bindingByVersion = new Map(
      bindings.map((b) => [b.entity_id, JSON.parse(b.binding)]),
    ),
    posterUrls = new Map(posters.map((p) => [p.id, p.url])),
    policyIds = [
      ...new Set([...bindingByVersion.values()].map((b: any) => b.policyId)),
    ],
    policies = policyIds.length
      ? (db
          .prepare(
            `SELECT id,name FROM storage_policies WHERE id IN (${placeholders(policyIds.length)})`,
          )
          .all(...policyIds) as any[])
      : [],
    policyNames = new Map(policies.map((p) => [p.id, p.name]));
  let inherited: StoragePolicyBinding | undefined;
  const storageOf = (versionId: string) => {
    const binding =
      bindingByVersion.get(versionId) ||
      (inherited ??= legacyStorageBinding(db));
    return {
      storagePolicyId: binding.policyId,
      storageName: policyNames.get(binding.policyId) || '原存储',
      deliveryMode:
        binding.driver === 'local-bundle'
          ? ('bundled' as const)
          : ('external' as const),
    };
  };
  return sources.map((source) => {
    const list: AssetVersion[] = (versionsBySource.get(source.id) ?? []).map(
      (v) => ({
        ...storageOf(v.id),
        id: v.id,
        jobId: jobByVersion.get(v.id) || null,
        sourceId: v.source_id,
        state: v.state,
        recipe: JSON.parse(v.recipe),
        processorVersion: v.processor_version,
        mediaId: v.media_id,
        createdAt: v.created_at,
        error: v.error,
        variants:
          v.state === 'ready'
            ? (filesByVersion.get(v.id) ?? []).map((f) => ({
                id: f.id,
                role: f.role,
                url: f.url,
                mime: f.mime,
                size: f.size,
                sha256: f.sha256,
                width: f.width,
                height: f.height,
              }))
            : [],
      }),
    );
    const ready = list.find((v) => v.state === 'ready'),
      original = ready?.variants.find((v) => v.role === 'original');
    return {
      ...(ready ? storageOf(ready.id) : list[0] ? storageOf(list[0].id) : {}),
      id: source.id,
      kind: source.kind,
      name: source.name,
      mime: source.mime,
      size: source.size,
      alt: source.alt,
      group: source.group_name,
      width: source.width,
      height: source.height,
      animated: !!source.animated,
      playable: !!source.playable,
      scanState: source.scan_state,
      archived: !!source.archived,
      shared: !!source.shared,
      revision: source.revision,
      createdAt: source.created_at,
      legacy: false,
      canEdit:
        ['owner', 'admin'].includes(actor.role) ||
        source.account_id === actor.accountId,
      state: list[0]?.state || 'processing',
      url: original?.url || null,
      originalUrl: original?.url || null,
      posterUrl: source.poster_media_id
        ? (posterUrls.get(source.poster_media_id) ?? null)
        : null,
      versions: list,
    };
  });
}
function assetSourceFilter(
  actor: AccountActor,
  input: Record<string, string | undefined>,
) {
  const clauses: string[] = [],
    values: (string | number)[] = [];
  if (!['owner', 'admin'].includes(actor.role)) {
    clauses.push('(s.account_id=? OR s.shared=1)');
    values.push(actor.accountId);
  }
  clauses.push(`s.archived ${input.state === 'archived' ? '<>' : '='}0`);
  const kinds = (input.kind || '')
    .split(',')
    .filter((k) => ['image', 'audio', 'video', 'pdf'].includes(k));
  if (kinds.length) {
    clauses.push(`s.kind IN (${placeholders(kinds.length)})`);
    values.push(...kinds);
  }
  const search = (input.q || '').slice(0, 200);
  if (search) {
    // The exact comparison keeps non-ASCII case folding that SQLite's ASCII
    // lower() cannot reproduce.
    clauses.push(
      "(instr(s.name||' '||s.alt||' '||s.group_name,?)>0 OR instr(lower(s.name||' '||s.alt||' '||s.group_name),lower(?))>0)",
    );
    values.push(search, search);
  }
  if (input.versionId) {
    clauses.push(
      'EXISTS(SELECT 1 FROM asset_versions v WHERE v.source_id=s.id AND v.id=?)',
    );
    values.push(input.versionId);
  }
  return {
    where: clauses.length ? ` WHERE ${clauses.join(' AND ')}` : '',
    values,
    kinds,
    search,
  };
}
function legacyAssetItem(media: MediaItem): AssetItem {
  return {
    id: media.id,
    kind: 'image',
    name: media.name,
    mime: media.mime,
    size: media.size,
    alt: media.alt,
    group: media.group,
    width: null,
    height: null,
    animated: media.mime === 'image/gif',
    playable: false,
    scanState: 'not-required',
    archived: !!media.archivedAt,
    shared: false,
    revision: media.revision,
    createdAt: media.createdAt,
    legacy: true,
    canEdit: false,
    state: 'ready',
    url: media.url,
    originalUrl: media.originalUrl,
    posterUrl: null,
    versions: [],
  };
}
export async function listAssets(
  db: Db,
  actor: AccountActor,
  input: Record<string, string | undefined> = {},
) {
  authorize(db, actor, 'media.read');
  const page = Math.max(1, Number(input.page) || 1),
    pageSize = Math.min(100, Math.max(1, Number(input.pageSize) || 24)),
    filter = assetSourceFilter(actor, input),
    offset = (page - 1) * pageSize,
    sourceTotal = (
      db
        .prepare(`SELECT count(*) n FROM asset_sources s${filter.where}`)
        .get(...filter.values) as any
    ).n,
    items = hydrateAssets(
      db,
      actor,
      db
        .prepare(
          `SELECT s.* FROM asset_sources s${filter.where} ORDER BY s.created_at DESC,s.id DESC LIMIT ? OFFSET ?`,
        )
        .all(...filter.values, pageSize, offset) as any[],
    );
  // Legacy public URLs stay intact. They are not downloaded or silently reprocessed.
  let total = sourceTotal;
  if (!filter.kinds.length || filter.kinds.includes('image')) {
    const query = {
      state: input.state === 'archived' ? 'archived' : 'active',
      q: filter.search,
    } as const;
    const legacyTotal = queryLegacyMedia(db, query, actor).total;
    total = sourceTotal + legacyTotal;
    const legacyOffset = Math.max(0, offset - sourceTotal);
    if (legacyTotal && items.length < pageSize) {
      const legacy = queryLegacyMedia(
        db,
        {
          ...query,
          page: Math.floor(legacyOffset / 100) + 1,
          pageSize: 100,
        },
        actor,
      );
      for (const media of legacy.items.slice(legacyOffset % 100)) {
        if (items.length >= pageSize) break;
        items.push(legacyAssetItem(media));
      }
    }
  }
  const uploads = (
    db
      .prepare(
        "SELECT id FROM asset_uploads WHERE account_id=? AND state!='ready' ORDER BY created_at DESC LIMIT 30",
      )
      .all(actor.accountId) as any[]
  ).map((r) => assetUploadReceipt(db, actor, r.id));
  const capabilities = await assetCapabilities();
  authorize(db, actor, 'media.read');
  return {
    items,
    total,
    page,
    pageSize,
    totalPages: Math.ceil(total / pageSize),
    uploads,
    capabilities,
  };
}
export function getAsset(db: Db, actor: AccountActor, id: string): AssetItem {
  const source = authorizeAsset(db, actor, id);
  const rows = db
      .prepare(
        'SELECT * FROM asset_versions WHERE source_id=? ORDER BY created_at DESC,rowid DESC',
      )
      .all(id) as any[],
    versions = rows.map((r) => publicVersion(db, r)),
    ready = versions.find((v) => v.state === 'ready'),
    original = ready?.variants.find((v) => v.role === 'original');
  let posterUrl: string | null = null;
  if (source.poster_media_id) {
    try {
      posterUrl = getMedia(db, source.poster_media_id).url;
    } catch {}
  }
  return {
    ...(ready
      ? storageFields(db, ready.id)
      : versions[0]
        ? storageFields(db, versions[0].id)
        : {}),
    id: source.id,
    kind: source.kind,
    name: source.name,
    mime: source.mime,
    size: source.size,
    alt: source.alt,
    group: source.group_name,
    width: source.width,
    height: source.height,
    animated: !!source.animated,
    playable: !!source.playable,
    scanState: source.scan_state,
    archived: !!source.archived,
    shared: !!source.shared,
    revision: source.revision,
    createdAt: source.created_at,
    legacy: false,
    canEdit:
      ['owner', 'admin'].includes(actor.role) ||
      source.account_id === actor.accountId,
    state: versions[0]?.state || 'processing',
    url: original?.url || null,
    originalUrl: original?.url || null,
    posterUrl,
    versions,
  };
}
export function assetUploadReceipt(
  db: Db,
  actor: AccountActor,
  id: string,
): AssetUploadReceipt {
  authorize(db, actor, 'media.read');
  const row = db
    .prepare('SELECT * FROM asset_uploads WHERE id=?')
    .get(id) as any;
  if (!row || row.account_id !== actor.accountId)
    fail(404, 'ASSET_UPLOAD_MISSING', '上传记录不存在，请重新选择文件');
  return {
    id: row.id,
    state: row.state,
    name: row.name,
    mime: row.mime,
    size: row.size,
    sha256: row.sha256,
    partBytes: ASSET_PART_BYTES,
    partCount: Math.ceil(row.size / ASSET_PART_BYTES),
    receivedParts: db
      .prepare(
        'SELECT part,sha256,size FROM asset_parts WHERE upload_id=? ORDER BY part',
      )
      .all(id) as any[],
    expiresAt: row.expires_at,
    sourceId: row.source_id,
    jobId: row.job_id,
    error: row.error,
    ...(row.source_id &&
    db.prepare('SELECT 1 FROM asset_sources WHERE id=?').get(row.source_id)
      ? { asset: getAsset(db, actor, row.source_id) }
      : {}),
  };
}
async function space(db: Db, root: string, additional: number) {
  await mkdir(root, { recursive: true, mode: 0o700 });
  const disk = await statfs(root),
    free = Number(disk.bavail) * Number(disk.bsize);
  if (free - additional < 512 * 1024 * 1024)
    fail(507, 'ASSET_DISK_FULL', '磁盘空间不足，请联系管理员清理后再上传');
  quotaSpace(db, additional);
}
function quotaSpace(db: Db, additional: number) {
  const used =
    (
      db
        .prepare('SELECT COALESCE(sum(size),0) n FROM asset_sources')
        .get() as any
    ).n +
    (db.prepare('SELECT COALESCE(sum(size),0) n FROM asset_files').get() as any)
      .n;
  const reserved = (
    db
      .prepare(
        "SELECT COALESCE(sum(size),0) n FROM asset_uploads WHERE state IN ('receiving','validating') AND expires_at>?",
      )
      .get(now()) as any
  ).n;
  const quota =
    Number(process.env.SEDGE_ASSET_STORAGE_MAX_BYTES) || 10 * 1024 ** 3;
  if (used + reserved + additional > quota)
    fail(507, 'ASSET_QUOTA', '素材存储空间已达上限，请联系管理员扩容');
}
export async function createAssetUpload(
  db: Db,
  actor: AccountActor,
  raw: unknown,
  dataDir?: string,
) {
  const input = AssetUploadSchema.parse(raw);
  authorize(db, actor, 'media.write');
  const existing = db
    .prepare('SELECT account_id,request_hash FROM asset_uploads WHERE id=?')
    .get(input.operationId) as any;
  if (existing) {
    if (
      existing.account_id !== actor.accountId ||
      existing.request_hash !== digest(JSON.stringify(input))
    )
      fail(409, 'ASSET_UPLOAD_CONFLICT', '上传编号对应其他文件，请重新选择');
    return assetUploadReceipt(db, actor, input.operationId);
  }
  const type = declaredAssetType(input.name, input.mime, input.size);
  const binding = selectStoragePolicy(
    db,
    actor,
    input.storagePolicyId,
    type.kind,
  );
  if (type.kind !== 'image' && !(await assetCapabilities()).scannerConfigured)
    fail(
      409,
      'ASSET_SCANNER_UNAVAILABLE',
      '附件上传尚未启用，请联系管理员配置扫描组件',
    );
  const root = assetRoot(db, dataDir);
  await space(db, root, input.size);
  return db
    .transaction(() => {
      authorize(db, actor, 'media.write');
      const requestHash = digest(JSON.stringify(input)),
        prior = db
          .prepare('SELECT * FROM asset_uploads WHERE id=?')
          .get(input.operationId) as any;
      if (prior) {
        if (
          prior.account_id !== actor.accountId ||
          prior.request_hash !== requestHash
        )
          fail(
            409,
            'ASSET_UPLOAD_CONFLICT',
            '上传编号对应其他文件，请重新选择',
          );
        return assetUploadReceipt(db, actor, prior.id);
      }
      const active = db
        .prepare(
          "SELECT count(*) n FROM asset_uploads WHERE account_id=? AND state IN ('receiving','validating') AND expires_at>?",
        )
        .get(actor.accountId, now()) as any;
      if (active.n >= ASSET_LIMITS.activeUploads)
        fail(429, 'ASSET_UPLOAD_LIMIT', '请先完成或取消当前上传，再选择新文件');
      const reserved = db
        .prepare(
          "SELECT COALESCE(sum(size),0) n FROM asset_uploads WHERE state IN ('receiving','validating') AND expires_at>?",
        )
        .get(now()) as any;
      if (reserved.n + input.size > ASSET_LIMITS.temporaryBytes)
        fail(507, 'ASSET_TEMP_QUOTA', '暂存空间不足，请稍后重试');
      quotaSpace(db, input.size);
      const stamp = now();
      db.prepare(
        "INSERT INTO asset_uploads VALUES(?,?,?,?,?,?,?,?,?,'receiving',NULL,NULL,?,?,NULL,NULL,NULL)",
      ).run(
        input.operationId,
        actor.accountId,
        requestHash,
        input.name,
        input.mime,
        input.size,
        input.sha256,
        input.alt,
        input.group,
        new Date(Date.now() + 86400000).toISOString(),
        stamp,
      );
      authorizeStorageBinding(db, actor, binding);
      bindStorage(db, 'upload', input.operationId, binding);
      audit(db, 'asset.upload.start', input.operationId);
      return assetUploadReceipt(db, actor, input.operationId);
    })
    .immediate();
}
function receiving(db: Db, actor: AccountActor, id: string) {
  authorize(db, actor, 'media.write');
  const row = db
    .prepare('SELECT * FROM asset_uploads WHERE id=?')
    .get(id) as any;
  if (!row || row.account_id !== actor.accountId)
    fail(404, 'ASSET_UPLOAD_MISSING', '上传记录不存在');
  authorizeStorageBinding(
    db,
    actor,
    assetStorageBinding(db, 'upload', id),
    declaredAssetType(row.name, row.mime, row.size).kind,
  );
  if (row.expires_at <= now())
    fail(410, 'ASSET_UPLOAD_EXPIRED', '上传已过期，请重新选择文件');
  if (row.state !== 'receiving')
    fail(409, 'ASSET_UPLOAD_STATE', '上传已进入检查或已取消，请刷新状态');
  return row;
}
export async function receiveAssetPart(
  db: Db,
  actor: AccountActor,
  id: string,
  part: number,
  sha256: string,
  body: ReadableStream<Uint8Array> | null,
  dataDir?: string,
) {
  z.uuid().parse(id);
  z.number().int().min(0).parse(part);
  z.string()
    .regex(/^[a-f0-9]{64}$/)
    .parse(sha256);
  const row = receiving(db, actor, id),
    count = Math.ceil(row.size / ASSET_PART_BYTES);
  if (part >= count || !body) fail(400, 'ASSET_PART', '上传分片编号无效');
  const expectedSize = Math.min(
      ASSET_PART_BYTES,
      row.size - part * ASSET_PART_BYTES,
    ),
    prior = db
      .prepare('SELECT * FROM asset_parts WHERE upload_id=? AND part=?')
      .get(id, part) as any;
  if (prior) {
    if (prior.sha256 !== sha256)
      fail(
        409,
        'ASSET_PART_CONFLICT',
        '分片与已接收内容不同，请重新选择原文件',
      );
    return assetUploadReceipt(db, actor, id);
  }
  const leaseOwner = uid();
  const leased = db
    .transaction(() => {
      receiving(db, actor, id);
      db.prepare('DELETE FROM asset_part_leases WHERE expires_at<?').run(
        Date.now(),
      );
      const active = (
        db
          .prepare(
            'SELECT count(*) n FROM asset_part_leases l JOIN asset_uploads u ON u.id=l.upload_id WHERE u.account_id=?',
          )
          .get(actor.accountId) as any
      ).n;
      if (active >= 2)
        fail(429, 'ASSET_PART_BUSY', '已有分片正在接收，请稍后继续');
      return db
        .prepare('INSERT OR IGNORE INTO asset_part_leases VALUES(?,?,?,?)')
        .run(id, part, leaseOwner, Date.now() + 90000).changes;
    })
    .immediate();
  if (!leased) fail(409, 'ASSET_PART_BUSY', '此分片正在接收，请稍后核对');
  const root = assetRoot(db, dataDir),
    folder = join(root, 'uploads', id);
  await mkdir(folder, { recursive: true, mode: 0o700 });
  const temporary = join(folder, uid() + '.partial'),
    handle = await open(temporary, 'wx', 0o600),
    hash = createHash('sha256'),
    reader = body.getReader();
  const timer = setTimeout(() => {
    void reader.cancel().catch(() => {});
  }, 60000);
  let size = 0;
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      size += value.length;
      if (size > expectedSize)
        fail(413, 'ASSET_PART_SIZE', '上传分片超过预期大小');
      hash.update(value);
      await handle.write(value);
    }
    await handle.sync();
    await handle.close();
    if (size !== expectedSize || hash.digest('hex') !== sha256)
      fail(400, 'ASSET_PART_HASH', '上传分片校验失败，请重试');
    receiving(db, actor, id);
    const path = `uploads/${id}/${part}-${sha256}.part`,
      destination = filePath(root, path);
    try {
      await link(temporary, destination);
    } catch (e) {
      if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e;
      const actual = await digestAssetFile(destination);
      if (actual.sha256 !== sha256 || actual.size !== size)
        throw Error('Existing part differs');
    }
    return db
      .transaction(() => {
        receiving(db, actor, id);
        const existing = db
          .prepare(
            'SELECT sha256 FROM asset_parts WHERE upload_id=? AND part=?',
          )
          .get(id, part) as any;
        if (existing && existing.sha256 !== sha256)
          fail(409, 'ASSET_PART_CONFLICT', '分片已被不同内容占用');
        db.prepare('INSERT OR IGNORE INTO asset_parts VALUES(?,?,?,?,?)').run(
          id,
          part,
          size,
          sha256,
          path,
        );
        return assetUploadReceipt(db, actor, id);
      })
      .immediate();
  } finally {
    clearTimeout(timer);
    db.prepare(
      'DELETE FROM asset_part_leases WHERE upload_id=? AND part=? AND owner=?',
    ).run(id, part, leaseOwner);
    await reader.cancel().catch(() => {});
    reader.releaseLock();
    await handle.close().catch(() => {});
    await rm(temporary, { force: true });
  }
}
function enqueueVersion(
  db: Db,
  actor: AccountActor,
  source: any,
  recipe: unknown,
  binding: StoragePolicyBinding = legacyStorageBinding(db),
) {
  authorizeStorageBinding(db, actor, binding);
  const normalized = ImageRecipeSchema.parse(recipe);
  normalized.widths = [...new Set(normalized.widths)].sort((a, b) => a - b);
  const processor = assetProcessorVersion(),
    identity = digest(
      JSON.stringify([
        source.id,
        source.sha256,
        normalized,
        processor,
        binding,
      ]),
    );
  const prior = db
    .prepare(
      'SELECT v.id,j.id job_id FROM asset_versions v JOIN asset_jobs j ON j.version_id=v.id WHERE v.identity=?',
    )
    .get(identity) as any;
  if (prior) return { versionId: prior.id, jobId: prior.job_id };
  const versionId = uid(),
    jobId = uid(),
    stamp = now();
  db.prepare(
    "INSERT INTO asset_versions VALUES(?,?,?,?,?,'processing',NULL,?,NULL)",
  ).run(
    versionId,
    source.id,
    JSON.stringify(normalized),
    processor,
    identity,
    stamp,
  );
  db.prepare(
    "INSERT INTO asset_jobs(id,version_id,actor_id,username,security_version,permissions_version,state,created_at,updated_at) VALUES(?,?,?,?,?,?,'processing',?,?)",
  ).run(
    jobId,
    versionId,
    actor.accountId,
    actor.username,
    actor.securityVersion,
    actor.permissionsVersion,
    stamp,
    stamp,
  );
  bindStorage(db, 'version', versionId, binding);
  return { versionId, jobId };
}
export async function completeAssetUpload(
  db: Db,
  actor: AccountActor,
  id: string,
  dataDir?: string,
) {
  authorize(db, actor, 'media.write');
  let row = db.prepare('SELECT * FROM asset_uploads WHERE id=?').get(id) as any;
  if (!row || row.account_id !== actor.accountId)
    fail(404, 'ASSET_UPLOAD_MISSING', '上传记录不存在');
  if (
    row.source_id &&
    db.prepare('SELECT id FROM asset_sources WHERE id=?').get(row.source_id)
  )
    return assetUploadReceipt(db, actor, id);
  if (row.state === 'validating' && row.lease_until < Date.now())
    db.prepare(
      "UPDATE asset_uploads SET state='receiving',lease_owner=NULL WHERE id=? AND lease_until<?",
    ).run(id, Date.now());
  row = receiving(db, actor, id);
  const parts = db
    .prepare('SELECT * FROM asset_parts WHERE upload_id=? ORDER BY part')
    .all(id) as any[];
  if (parts.length !== Math.ceil(row.size / ASSET_PART_BYTES))
    fail(409, 'ASSET_PARTS_MISSING', '还有文件分片未上传，请继续上传');
  const owner = uid(),
    sourceId = row.source_id || uid();
  if (
    !db
      .prepare(
        "UPDATE asset_uploads SET state='validating',lease_owner=?,lease_until=?,source_id=? WHERE id=? AND state='receiving'",
      )
      .run(owner, Date.now() + 120000, sourceId, id).changes
  )
    fail(409, 'ASSET_UPLOAD_BUSY', '文件正在检查，请稍后刷新');
  const root = assetRoot(db, dataDir),
    type = declaredAssetType(row.name, row.mime, row.size),
    path = `sources/${sourceId}/original.${type.extension}`,
    destination = filePath(root, path);
  await space(db, root, row.size);
  await mkdir(dirname(destination), { recursive: true, mode: 0o700 });
  const temporary = join(dirname(destination), `${uid()}.partial`),
    output = await open(temporary, 'wx', 0o600),
    hash = createHash('sha256');
  let total = 0;
  const owns = () =>
    !!db
      .prepare(
        "SELECT 1 FROM asset_uploads WHERE id=? AND lease_owner=? AND state='validating'",
      )
      .get(id, owner);
  try {
    for (const part of parts) {
      const partPath = filePath(root, part.path),
        actual = await digestAssetFile(partPath);
      if (actual.size !== part.size || actual.sha256 !== part.sha256)
        fail(400, 'ASSET_PART_HASH', '暂存分片校验失败，请重新上传');
      for await (const chunk of createReadStream(partPath)) {
        total += chunk.length;
        hash.update(chunk);
        await output.write(chunk);
      }
    }
    await output.sync();
    await output.close();
    if (total !== row.size || hash.digest('hex') !== row.sha256)
      fail(400, 'ASSET_UPLOAD_HASH', '文件摘要不匹配，请重新选择同一文件');
    await validateAssetType(temporary, row.name, row.mime, row.size);
    authorize(db, actor, 'media.write');
    if (!owns()) fail(409, 'ASSET_UPLOAD_BUSY', '上传状态已变更，请刷新');
    try {
      await link(temporary, destination);
    } catch (e) {
      if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e;
      const actual = await digestAssetFile(destination);
      if (actual.sha256 !== row.sha256 || actual.size !== row.size)
        throw Error('Source mismatch');
    }
    const receipt = db
      .transaction(() => {
        authorize(db, actor, 'media.write');
        if (!owns()) fail(409, 'ASSET_UPLOAD_BUSY', '上传状态已变更');
        db.prepare(
          'INSERT INTO asset_sources(id,account_id,name,mime,kind,size,sha256,path,alt,group_name,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)',
        ).run(
          sourceId,
          actor.accountId,
          row.name,
          type.canonical,
          type.kind,
          row.size,
          row.sha256,
          path,
          row.alt,
          row.group_name,
          now(),
        );
        const version = enqueueVersion(
          db,
          actor,
          sourceRow(db, sourceId),
          {},
          assetStorageBinding(db, 'upload', id),
        );
        db.prepare(
          "UPDATE asset_uploads SET state='processing',job_id=?,lease_owner=NULL,lease_until=NULL,error=NULL WHERE id=?",
        ).run(version.jobId, id);
        audit(db, 'asset.source.create', sourceId);
        return assetUploadReceipt(db, actor, id);
      })
      .immediate();
    await rm(join(root, 'uploads', id), { recursive: true, force: true });
    return receipt;
  } catch (e) {
    if (owns())
      db.prepare(
        "UPDATE asset_uploads SET state='failed',error=?,lease_owner=NULL,lease_until=NULL WHERE id=?",
      ).run(
        e instanceof AppError ? e.message : '文件检查未完成，请取消后重新上传',
        id,
      );
    throw e;
  } finally {
    await output.close().catch(() => {});
    await rm(temporary, { force: true });
  }
}
export function cancelAssetUpload(db: Db, actor: AccountActor, id: string) {
  authorize(db, actor, 'media.write');
  const existing = db
    .prepare('SELECT state,account_id FROM asset_uploads WHERE id=?')
    .get(id) as any;
  if (!existing || existing.account_id !== actor.accountId)
    fail(404, 'ASSET_UPLOAD_MISSING', '上传记录不存在');
  if (existing.state === 'cancelled') return { cancelled: true };
  const change = db
    .prepare(
      "UPDATE asset_uploads SET state='cancelled',error=NULL WHERE id=? AND account_id=? AND state IN ('receiving','failed') AND NOT EXISTS(SELECT 1 FROM asset_sources WHERE id=asset_uploads.source_id)",
    )
    .run(id, actor.accountId);
  if (!change.changes)
    fail(409, 'ASSET_CANCEL_STATE', '文件已进入处理或上传，请刷新状态后核对');
  return { cancelled: true };
}
export function createAssetVersion(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  const source = authorizeAsset(db, actor, id, true),
    input = AssetVersionInputSchema.parse(raw);
  if (source.kind !== 'image')
    fail(400, 'ASSET_NOT_IMAGE', '只有图片可以编辑版本');
  if (source.animated)
    fail(
      409,
      'ANIMATION_EDIT_UNAVAILABLE',
      '动图暂不支持裁剪或旋转，请上传编辑后的文件',
    );
  return request(db, actor, input.operationId, { id, ...input }, () => {
    authorizeAsset(db, actor, id, true);
    const latest = db
      .prepare(
        'SELECT id FROM asset_versions WHERE source_id=? ORDER BY created_at DESC,rowid DESC LIMIT 1',
      )
      .get(id) as any;
    return enqueueVersion(
      db,
      actor,
      source,
      input.recipe,
      latest
        ? assetStorageBinding(db, 'version', latest.id)
        : legacyStorageBinding(db),
    );
  });
}
export function transferAssetVersion(
  db: Db,
  actor: AccountActor,
  id: string,
  versionId: string,
  raw: unknown,
) {
  const input = AssetTransferInputSchema.parse(raw);
  const source = authorizeAsset(db, actor, id, true);
  return request(
    db,
    actor,
    input.operationId,
    { id, versionId, ...input },
    () => {
      const from = db
        .prepare(
          "SELECT * FROM asset_versions WHERE id=? AND source_id=? AND state='ready'",
        )
        .get(versionId, id) as any;
      if (!from) fail(409, 'ASSET_TRANSFER_SOURCE', '请选择处理完成的素材版本');
      const binding = selectStoragePolicy(
        db,
        actor,
        input.storagePolicyId,
        source.kind,
      );
      const identity = digest(JSON.stringify(['transfer', versionId, binding]));
      const prior = db
        .prepare(
          'SELECT j.id FROM asset_versions v JOIN asset_jobs j ON j.version_id=v.id WHERE v.identity=?',
        )
        .get(identity) as any;
      if (prior) return getAssetJob(db, actor, prior.id);
      const next = uid(),
        job = uid(),
        stamp = now();
      db.prepare(
        "INSERT INTO asset_versions VALUES(?,?,?,?,?,'processing',NULL,?,NULL)",
      ).run(next, id, from.recipe, from.processor_version, identity, stamp);
      db.prepare(
        "INSERT INTO asset_jobs(id,version_id,actor_id,username,security_version,permissions_version,state,action,created_at,updated_at) VALUES(?,?,?,?,?,?,'processing','transfer',?,?)",
      ).run(
        job,
        next,
        actor.accountId,
        actor.username,
        actor.securityVersion,
        actor.permissionsVersion,
        stamp,
        stamp,
      );
      bindStorage(db, 'version', next, binding);
      db.prepare('INSERT INTO asset_transfers VALUES(?,?)').run(
        next,
        versionId,
      );
      audit(db, 'asset.version.transfer', next);
      return getAssetJob(db, actor, job);
    },
  );
}
export function patchAsset(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  const input = AssetPatchSchema.parse(raw);
  return db
    .transaction(() => {
      const source = authorizeAsset(db, actor, id, true);
      if (source.revision !== input.baseRevision)
        fail(409, 'ASSET_CONFLICT', '素材已被修改，请刷新后再编辑');
      if (input.posterMediaId) {
        authorize(db, actor, 'media.read', { mediaId: input.posterMediaId });
        getMedia(db, input.posterMediaId);
        if (source.kind !== 'video')
          fail(400, 'ASSET_POSTER', '只有视频可以设置封面');
      }
      db.prepare(
        'UPDATE asset_sources SET name=?,alt=?,group_name=?,archived=?,poster_media_id=?,revision=revision+1 WHERE id=?',
      ).run(
        input.name ?? source.name,
        input.alt ?? source.alt,
        input.group ?? source.group_name,
        input.archived === undefined ? source.archived : Number(input.archived),
        input.posterMediaId === undefined
          ? source.poster_media_id
          : input.posterMediaId,
        id,
      );
      db.prepare(
        'UPDATE media SET name=? WHERE id IN (SELECT media_id FROM asset_versions WHERE source_id=?)',
      ).run(input.name ?? source.name, id);
      db.prepare(
        'UPDATE media_details SET alt=?,group_name=?,archived_at=?,revision=revision+1,updated_at=? WHERE media_id IN (SELECT media_id FROM asset_versions WHERE source_id=?)',
      ).run(
        input.alt ?? source.alt,
        input.group ?? source.group_name,
        (input.archived ?? !!source.archived) ? now() : null,
        now(),
        id,
      );
      audit(db, 'asset.update', id);
      return getAsset(db, actor, id);
    })
    .immediate();
}
export function shareAsset(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  const input = AssetShareInputSchema.parse(raw);
  return db
    .transaction(() => {
      const source = authorizeAsset(db, actor, id, true);
      if (source.revision !== input.baseRevision)
        fail(409, 'ASSET_CONFLICT', '素材已被修改，请刷新');
      db.prepare(
        'UPDATE asset_sources SET shared=?,revision=revision+1 WHERE id=?',
      ).run(Number(input.shared), id);
      db.prepare(
        'UPDATE media_ownership SET shared=? WHERE media_id IN (SELECT media_id FROM asset_versions WHERE source_id=?)',
      ).run(Number(input.shared), id);
      audit(db, 'asset.share', id);
      return getAsset(db, actor, id);
    })
    .immediate();
}
export function getAssetJob(db: Db, actor: AccountActor, id: string): AssetJob {
  const row = db
    .prepare(
      'SELECT j.*,v.source_id FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.id=?',
    )
    .get(id) as any;
  if (!row) fail(404, 'ASSET_JOB_MISSING', '处理记录不存在');
  authorizeAsset(db, actor, row.source_id);
  return {
    id: row.id,
    sourceId: row.source_id,
    versionId: row.version_id,
    state: row.state,
    progress: row.progress,
    attempts: row.attempts,
    createdAt: row.created_at,
    error: row.error,
    canRetry:
      ['failed', 'scanning'].includes(row.state) && row.lease_owner === null,
    canReconcile: row.state === 'unknown',
  };
}
export function retryAssetJob(
  db: Db,
  actor: AccountActor,
  id: string,
  reconcile = false,
) {
  return db
    .transaction(() => {
      const job = getAssetJob(db, actor, id);
      authorizeAsset(db, actor, job.sourceId, true);
      if (reconcile ? !job.canReconcile : !job.canRetry)
        fail(409, 'ASSET_JOB_STATE', '此任务当前不能执行该操作，请刷新状态');
      db.prepare(
        "UPDATE asset_jobs SET state='processing',action=?,error=NULL,actor_id=?,username=?,security_version=?,permissions_version=?,lease_owner=NULL,lease_until=NULL,updated_at=? WHERE id=?",
      ).run(
        reconcile ? 'reconcile' : 'process',
        actor.accountId,
        actor.username,
        actor.securityVersion,
        actor.permissionsVersion,
        now(),
        id,
      );
      db.prepare(
        "UPDATE asset_versions SET state='processing',error=NULL WHERE id=?",
      ).run(job.versionId);
      return getAssetJob(db, actor, id);
    })
    .immediate();
}
export async function assetSourceDownload(
  db: Db,
  actor: AccountActor,
  id: string,
  dataDir?: string,
) {
  const source = authorizeAsset(db, actor, id, true);
  assertAssetScanAccepted(db, id);
  const path = filePath(assetRoot(db, dataDir), source.path),
    actual = await digestAssetFile(path);
  authorizeAsset(db, actor, id, true);
  assertAssetScanAccepted(db, id);
  if (actual.sha256 !== source.sha256 || actual.size !== source.size)
    fail(409, 'ASSET_SOURCE_CHANGED', '原始文件已缺失或改变，请从备份恢复');
  return { path, name: source.name, size: source.size };
}
function setJobState(
  db: Db,
  id: string,
  state: string,
  error: string | null,
  progress: number,
) {
  const job = db
    .prepare('SELECT version_id FROM asset_jobs WHERE id=?')
    .get(id) as any;
  db.prepare(
    'UPDATE asset_jobs SET state=?,error=?,progress=?,updated_at=? WHERE id=?',
  ).run(state, error, progress, now(), id);
  db.prepare('UPDATE asset_versions SET state=?,error=? WHERE id=?').run(
    state,
    error,
    job.version_id,
  );
  db.prepare('UPDATE asset_uploads SET state=?,error=? WHERE job_id=?').run(
    state,
    error,
    id,
  );
}
function jobActor(db: Db, row: any) {
  const actor = resolveActor(db, row.username);
  if (
    actor.accountId !== row.actor_id ||
    actor.securityVersion !== row.security_version ||
    actor.permissionsVersion !== row.permissions_version
  )
    fail(
      401,
      'ASSET_AUTH_CHANGED',
      '上传者的账号权限已改变，请由有权人员重新确认',
    );
  authorizeAsset(db, actor, row.source_id, true);
  assertAssetScanAccepted(db, row.source_id);
  authorizeStorageBinding(
    db,
    actor,
    assetStorageBinding(db, 'version', row.version_id),
    sourceRow(db, row.source_id).kind,
  );
  return actor;
}
export interface AssetJobOptions {
  owner?: string;
  owns?: () => boolean;
  dataDir?: string;
  jobId?: string;
  storage?: AssetStorage;
  scan?: (path: string) => Promise<ScanResult>;
}
export async function runAssetJob(
  db: Db,
  options: AssetJobOptions = {},
): Promise<boolean> {
  const external = options.owns || (() => true);
  if (!external()) return false;
  const root = assetRoot(db, options.dataDir),
    owner = options.owner || uid();
  const claimed = db
    .prepare(
      'INSERT INTO asset_lock VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at WHERE asset_lock.expires_at<?',
    )
    .run(owner, Date.now() + 120000, Date.now());
  if (!claimed.changes) return false;
  let lost = false;
  let job: any;
  const owns = () =>
    !lost &&
    external() &&
    (!job ||
      !!db
        .prepare(
          'SELECT 1 FROM asset_jobs WHERE id=? AND lease_owner=? AND lease_until>?',
        )
        .get(job.id, owner, Date.now())) &&
    !!db
      .prepare(
        'SELECT 1 FROM asset_lock WHERE id=1 AND owner=? AND expires_at>?',
      )
      .get(owner, Date.now());
  const heartbeat = setInterval(() => {
    try {
      if (!owns()) {
        lost = true;
        return;
      }
      db.prepare(
        'UPDATE asset_lock SET expires_at=? WHERE id=1 AND owner=?',
      ).run(Date.now() + 120000, owner);
      db.prepare('UPDATE asset_jobs SET lease_until=? WHERE lease_owner=?').run(
        Date.now() + 120000,
        owner,
      );
    } catch {
      lost = true;
    }
  }, 10000);
  heartbeat.unref();
  try {
    if (!owns()) return false;
    await cleanupAssetUploads(db, options.dataDir, owns);
    if (!owns()) return false;
    // Uploads in flight may have reached OSS. Recovery never starts a second write.
    for (const stale of db
      .prepare(
        'SELECT id,state FROM asset_jobs WHERE lease_owner IS NOT NULL AND lease_until<?',
      )
      .all(Date.now()) as any[]) {
      setJobState(
        db,
        stale.id,
        stale.state === 'uploading'
          ? 'unknown'
          : stale.state === 'scanning'
            ? 'scanning'
            : 'processing',
        stale.state === 'uploading'
          ? '上传已中断，请先核对远端结果'
          : '处理已中断，可重新检查',
        0,
      );
      db.prepare(
        'UPDATE asset_jobs SET lease_owner=NULL,lease_until=NULL WHERE id=?',
      ).run(stale.id);
    }
    job = db
      .prepare(
        `SELECT j.*,v.source_id,v.recipe,v.processor_version FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.state='processing' AND j.lease_owner IS NULL ${options.jobId ? 'AND j.id=?' : ''} ORDER BY j.created_at,j.rowid LIMIT 1`,
      )
      .get(...(options.jobId ? [options.jobId] : [])) as any;
    if (!job) return false;
    db.prepare(
      'UPDATE asset_jobs SET lease_owner=?,lease_until=?,attempts=attempts+1,updated_at=? WHERE id=?',
    ).run(owner, Date.now() + 120000, now(), job.id);
    let actor = jobActor(db, job),
      source = sourceRow(db, job.source_id);
    const original = filePath(root, source.path),
      sourceDigest = await digestAssetFile(original);
    if (!owns()) return true;
    actor = jobActor(db, job);
    if (
      sourceDigest.sha256 !== source.sha256 ||
      sourceDigest.size !== source.size
    )
      throw new AssetObjectMismatch('原始文件已改变，请从备份恢复');
    let files = db
      .prepare('SELECT * FROM asset_files WHERE version_id=? ORDER BY role')
      .all(job.version_id) as any[];
    const transfer = db
      .prepare(
        'SELECT source_version_id FROM asset_transfers WHERE version_id=?',
      )
      .get(job.version_id) as any;
    if (transfer) {
      const originals = db
        .prepare(
          'SELECT * FROM asset_files WHERE version_id=? AND remote_verified=1 ORDER BY role',
        )
        .all(transfer.source_version_id) as any[];
      if (!originals.length) throw new AssetObjectMismatch('原版本文件缺失');
      await space(
        db,
        root,
        originals
          .filter((f) => !files.some((v) => v.role === f.role))
          .reduce((n, f) => n + f.size, 0),
      );
      for (const file of originals) {
        if (!owns()) return true;
        actor = jobActor(db, job);
        const actual = await digestAssetFile(filePath(root, file.path));
        if (actual.sha256 !== file.sha256 || actual.size !== file.size)
          throw new AssetObjectMismatch('原版本文件校验失败');
        const existing = files.find((f) => f.role === file.role);
        if (existing) {
          if (existing.sha256 !== file.sha256 || existing.size !== file.size)
            throw new AssetObjectMismatch('转存文件不一致');
          continue;
        }
        const path = `versions/${job.version_id}/${file.path.split('/').at(-1)}`,
          target = filePath(root, path);
        await mkdir(dirname(target), { recursive: true, mode: 0o700 });
        try {
          await link(filePath(root, file.path), target);
        } catch (e) {
          if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e;
        }
        const copied = await digestAssetFile(target);
        if (copied.sha256 !== file.sha256 || copied.size !== file.size)
          throw new AssetObjectMismatch('转存副本校验失败');
        if (!owns()) return true;
        actor = jobActor(db, job);
        db.prepare(
          'INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,width,height) VALUES(?,?,?,?,?,?,?,?,?)',
        ).run(
          uid(),
          job.version_id,
          file.role,
          path,
          file.mime,
          file.size,
          file.sha256,
          file.width,
          file.height,
        );
      }
      files = db
        .prepare('SELECT * FROM asset_files WHERE version_id=? ORDER BY role')
        .all(job.version_id) as any[];
    }
    if (!files.length) {
      if (job.action === 'reconcile')
        throw new AssetObjectMismatch('没有可核对的上传记录');
      if (job.processor_version !== assetProcessorVersion())
        fail(
          409,
          'ASSET_PROCESSOR_CHANGED',
          '处理组件已更新，请为此原件创建新版本',
        );
      await space(
        db,
        root,
        source.kind === 'image' ? ASSET_LIMITS.outputBytes : source.size,
      );
      if (!owns()) return true;
      actor = jobActor(db, job);
      if (source.kind === 'image') {
        const output = join(root, 'processing', uid());
        await mkdir(output, { recursive: true, mode: 0o700 });
        let processed: ProcessedImage;
        try {
          processed = await processAssetImage(
            original,
            output,
            JSON.parse(job.recipe),
          );
          if (!owns()) return true;
          actor = jobActor(db, job);
          if (processed.processorVersion !== job.processor_version)
            throw Error('Processor mismatch');
          const prepared: (ProcessedImage['files'][number] & {
            id: string;
            path: string;
          })[] = [];
          for (const file of processed.files) {
            if (!/^[\w.-]+$/.test(file.name))
              throw Error('Invalid output name');
            const path = `versions/${job.version_id}/${file.name}`,
              target = filePath(root, path);
            await mkdir(dirname(target), { recursive: true, mode: 0o700 });
            const actual = await digestAssetFile(join(output, file.name));
            if (actual.sha256 !== file.sha256 || actual.size !== file.size)
              throw Error('Output mismatch');
            try {
              await link(join(output, file.name), target);
            } catch (e) {
              if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e;
              const existing = await digestAssetFile(target);
              if (
                existing.sha256 !== file.sha256 ||
                existing.size !== file.size
              )
                throw new AssetObjectMismatch(
                  '版本文件与处理结果不同，不能覆盖',
                );
            }
            prepared.push({ ...file, id: uid(), path });
          }
          if (!owns()) return true;
          actor = jobActor(db, job);
          db.transaction(() => {
            for (const file of prepared)
              db.prepare(
                'INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,width,height) VALUES(?,?,?,?,?,?,?,?,?)',
              ).run(
                file.id,
                job.version_id,
                file.role,
                file.path,
                file.mime,
                file.size,
                file.sha256,
                file.width,
                file.height,
              );
            db.prepare(
              "UPDATE asset_sources SET width=COALESCE(width,?),height=COALESCE(height,?),animated=?,scan_state='not-required' WHERE id=?",
            ).run(
              processed.width,
              processed.height,
              Number(processed.animated),
              source.id,
            );
            setJobState(db, job.id, 'processing', null, 55);
          }).immediate();
        } finally {
          await rm(output, { recursive: true, force: true });
        }
      } else {
        const probe = await probeAsset(original, source.kind, source.mime);
        if (!owns()) return true;
        actor = jobActor(db, job);
        setJobState(db, job.id, 'scanning', null, 30);
        const scan = await (options.scan || scanAsset)(original);
        if (!owns()) return true;
        actor = jobActor(db, job);
        db.prepare(
          'UPDATE asset_sources SET scan_state=?,scan_version=?,width=?,height=?,playable=? WHERE id=?',
        ).run(
          scan.state,
          scan.version,
          probe.width,
          probe.height,
          Number(probe.playable),
          source.id,
        );
        if (scan.state === 'unavailable') {
          setJobState(db, job.id, 'scanning', scan.message, 30);
          return true;
        }
        if (scan.state !== 'clean')
          fail(422, 'ASSET_SCAN_REJECTED', scan.message);
        const extension = declaredAssetType(
            source.name,
            source.mime,
            source.size,
          ).extension,
          path = `versions/${job.version_id}/original.${extension}`,
          target = filePath(root, path);
        await mkdir(dirname(target), { recursive: true, mode: 0o700 });
        try {
          await link(original, target);
        } catch (e) {
          if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e;
          const existing = await digestAssetFile(target);
          if (
            existing.sha256 !== source.sha256 ||
            existing.size !== source.size
          )
            throw new AssetObjectMismatch('附件版本内容不同');
        }
        if (!owns()) return true;
        actor = jobActor(db, job);
        db.prepare(
          'INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,width,height) VALUES(?,?,?,?,?,?,?,?,?)',
        ).run(
          uid(),
          job.version_id,
          'original',
          path,
          source.mime,
          source.size,
          source.sha256,
          probe.width,
          probe.height,
        );
        setJobState(db, job.id, 'processing', null, 55);
      }
      files = db
        .prepare('SELECT * FROM asset_files WHERE version_id=? ORDER BY role')
        .all(job.version_id) as any[];
    }
    const binding = assetStorageBinding(db, 'version', job.version_id);
    const storage =
      binding.driver === 'local-bundle'
        ? null
        : options.storage || storageAdapter(db, binding);
    for (const file of files) {
      if (!owns()) return true;
      actor = jobActor(db, job);
      const local = filePath(root, file.path),
        actual = await digestAssetFile(local);
      if (!owns()) return true;
      actor = jobActor(db, job);
      if (actual.sha256 !== file.sha256 || actual.size !== file.size)
        throw new AssetObjectMismatch('版本文件校验失败，请从备份恢复');
      if (!storage) {
        const extension = file.path.split('.').at(-1);
        const key = `_media/${job.version_id}/${source.kind === 'pdf' ? 'pdf/' : ''}${file.id}.${extension}`;
        if (file.storage_id && file.storage_id !== binding.identity)
          throw new AssetObjectMismatch('素材存储位置不一致');
        file.object_key = key;
        file.url = `/${key}`;
        db.prepare(
          'UPDATE asset_files SET object_key=?,url=?,storage_id=?,remote_verified=1,checkpoint=NULL WHERE id=?',
        ).run(key, file.url, binding.identity, file.id);
        continue;
      }
      if (file.storage_id && file.storage_id !== storage.identity)
        throw new AssetObjectMismatch('素材存储位置已变更，请恢复原配置后核对');
      if (!file.object_key) {
        const extension = file.path.split('.').at(-1),
          key = `${storage.prefix}/assets/${source.id}/${job.version_id}/${file.id}.${extension}`;
        db.prepare(
          'UPDATE asset_files SET object_key=?,url=?,storage_id=? WHERE id=?',
        ).run(key, `${storage.publicUrl}/${key}`, storage.identity, file.id);
        file.object_key = key;
        file.url = `${storage.publicUrl}/${key}`;
      }
      const expected = {
        owner: file.id,
        sha256: file.sha256,
        size: file.size,
        mime: file.mime,
      };
      const present = await storage.inspect(file.object_key, expected);
      if (!owns()) return true;
      actor = jobActor(db, job);
      if (!present) {
        if (job.action === 'reconcile')
          throw new AssetObjectMismatch('尚未找到完整的远端版本，可以重试补齐');
        setJobState(db, job.id, 'uploading', null, 65);
        job.externalStarted = true;
        await storage.write(
          file.object_key,
          local,
          expected,
          file.checkpoint ? JSON.parse(file.checkpoint) : undefined,
          async (value) => {
            if (!owns()) throw Error('Ownership lost');
            jobActor(db, job);
            const encoded = JSON.stringify(value);
            if (encoded.length > 100000) throw Error('Checkpoint too large');
            db.prepare('UPDATE asset_files SET checkpoint=? WHERE id=?').run(
              encoded,
              file.id,
            );
          },
        );
        if (!owns()) return true;
        actor = jobActor(db, job);
        if (!(await storage.inspect(file.object_key, expected)))
          throw Error('Remote verification pending');
      }
      if (!owns()) return true;
      actor = jobActor(db, job);
      if (source.kind !== 'image') {
        job.externalStarted = true;
        await storage.verifyDelivery(file.url, expected, source.kind === 'pdf');
        if (!owns()) return true;
        actor = jobActor(db, job);
      }
      db.prepare(
        'UPDATE asset_files SET remote_verified=1,checkpoint=NULL WHERE id=?',
      ).run(file.id);
    }
    if (!owns()) return true;
    actor = jobActor(db, job);
    source = sourceRow(db, source.id);
    db.transaction(() => {
      const originalFile = files.find((f) => f.role === 'original');
      if (!originalFile) throw Error('Original output missing');
      if (source.kind === 'image') {
        const version = db
          .prepare('SELECT media_id FROM asset_versions WHERE id=?')
          .get(job.version_id) as any;
        if (!version.media_id) {
          const mediaId = uid();
          db.prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)').run(
            mediaId,
            originalFile.object_key,
            originalFile.url,
            originalFile.url,
            source.name,
            originalFile.mime,
            originalFile.size,
            originalFile.sha256,
            now(),
          );
          db.prepare('INSERT INTO media_details VALUES(?,?,?,?,1,?)').run(
            mediaId,
            source.alt,
            source.group_name,
            source.archived ? now() : null,
            now(),
          );
          ownMedia(db, mediaId, { ...actor, accountId: source.account_id });
          db.prepare(
            'UPDATE media_ownership SET shared=? WHERE media_id=?',
          ).run(source.shared, mediaId);
          db.prepare('UPDATE asset_versions SET media_id=? WHERE id=?').run(
            mediaId,
            job.version_id,
          );
        }
      }
      setJobState(db, job.id, 'ready', null, 100);
      audit(db, 'asset.version.ready', job.version_id);
    }).immediate();
    return true;
  } catch (e) {
    if (job && owns()) {
      const unknown =
        !(e instanceof AssetObjectMismatch) &&
        !(e instanceof AppError) &&
        (job.externalStarted || job.action === 'reconcile');
      setJobState(
        db,
        job.id,
        unknown ? 'unknown' : 'failed',
        e instanceof AppError
          ? e.message
          : e instanceof AssetObjectMismatch || e instanceof AssetDeliveryError
            ? e.message
            : unknown
              ? '远端结果尚未确认，请先核对再决定重试'
              : e instanceof Error && /^[\u4e00-\u9fff]/.test(e.message)
                ? e.message
                : '素材处理未完成，请检查文件与服务配置后重试',
        0,
      );
    }
    return !!job;
  } finally {
    clearInterval(heartbeat);
    if (job && owns())
      db.prepare(
        'UPDATE asset_jobs SET lease_owner=NULL,lease_until=NULL WHERE id=? AND lease_owner=?',
      ).run(job.id, owner);
    db.prepare('DELETE FROM asset_lock WHERE owner=?').run(owner);
  }
}
export function assertAssetScanAccepted(db: Db, sourceId: string) {
  const source = db
    .prepare('SELECT scan_state FROM asset_sources WHERE id=?')
    .get(sourceId) as { scan_state: string } | undefined;
  if (source?.scan_state === 'rejected')
    fail(
      422,
      'ASSET_SCAN_REJECTED',
      '附件未通过检查，请从内容中移除或使用可信来源重新导出',
    );
}
export function assetMediaManifest(db: Db): AssetMediaManifest {
  const images: AssetMediaManifest['images'] = [],
    attachments: AssetMediaManifest['attachments'] = [],
    ready = db
      .prepare(
        "SELECT v.*,s.kind,s.playable,s.animated,s.poster_media_id FROM asset_versions v JOIN asset_sources s ON s.id=v.source_id WHERE v.state='ready' AND s.scan_state!='rejected'",
      )
      .all() as any[];
  // One pass for every ready version keeps preview and publish packaging free of
  // a per-version query.
  const filesByVersion = new Map<string, any[]>();
  for (let i = 0; i < ready.length; i += 200) {
    const chunk = ready.slice(i, i + 200);
    for (const row of db
      .prepare(
        `SELECT * FROM asset_files WHERE version_id IN (${placeholders(chunk.length)}) AND remote_verified=1`,
      )
      .all(...chunk.map((r) => r.id)) as any[]) {
      const list = filesByVersion.get(row.version_id);
      if (list) list.push(row);
      else filesByVersion.set(row.version_id, [row]);
    }
  }
  for (const row of ready) {
    const files = filesByVersion.get(row.id) ?? [],
      original = files.find((f) => f.role === 'original');
    if (!original) continue;
    if (row.kind === 'image') {
      images.push({
        mediaId: row.media_id,
        sourceId: row.source_id,
        versionId: row.id,
        url: original.url,
        originalUrl: original.url,
        width: original.width,
        height: original.height,
        variants: row.animated
          ? []
          : files
              .filter((f) => f.role.startsWith('responsive-'))
              .map((f) => ({
                url: f.url,
                width: f.width,
                height: f.height,
                mime: f.mime,
                sha256: f.sha256,
              })),
      });
    } else {
      let posterUrl: string | undefined;
      try {
        if (row.poster_media_id)
          posterUrl = getMedia(db, row.poster_media_id).url;
      } catch {}
      attachments.push({
        sourceId: row.source_id,
        versionId: row.id,
        url: original.url,
        mime: original.mime,
        size: original.size,
        sha256: original.sha256,
        kind: row.kind,
        playable: !!row.playable,
        ...(posterUrl ? { posterUrl } : {}),
      });
    }
  }
  return { schemaVersion: 1, images, attachments };
}
export function assetBackupFiles(db: Db) {
  return [
    ...db.prepare('SELECT path,sha256,size FROM asset_sources').all(),
    ...db.prepare('SELECT path,sha256,size FROM asset_files').all(),
  ] as { path: string; sha256: string; size: number }[];
}
export function resetAssetsAfterRestore(db: Db) {
  initAssets(db);
  db.exec(
    "UPDATE asset_jobs SET state='cancelled',lease_owner=NULL,lease_until=NULL,error='备份恢复后已停止，请创建新版本' WHERE state!='ready'; UPDATE asset_versions SET state='cancelled',error='备份恢复后已停止，请创建新版本' WHERE state!='ready'; UPDATE asset_uploads SET state='cancelled',lease_owner=NULL,lease_until=NULL,error='备份恢复后已取消，请重新选择文件' WHERE state!='ready'; DELETE FROM asset_parts; DELETE FROM asset_part_leases; DELETE FROM asset_lock; UPDATE asset_files SET checkpoint=NULL;",
  );
}
export function transferAssetOwnership(db: Db, from: string, to: string) {
  db.prepare(
    'UPDATE asset_sources SET account_id=?,revision=revision+1 WHERE account_id=?',
  ).run(to, from);
}
export async function verifyAssetBackupFiles(db: Db, root: string) {
  for (const file of assetBackupFiles(db)) {
    const actual = await digestAssetFile(filePath(root, file.path));
    if (actual.sha256 !== file.sha256 || actual.size !== file.size)
      throw Error('Asset backup is incomplete');
  }
}
export async function uploadAssetImage(
  db: Db,
  actor: AccountActor,
  file: File,
  input: {
    operationId?: string;
    alt?: string;
    group?: string;
    storagePolicyId?: string;
  } = {},
) {
  if (file.size > ASSET_LIMITS.image || !file.size)
    fail(413, 'ASSET_SIZE', '请选择 15 MB 以内的非空图片');
  const sha256 = digest(Buffer.from(await file.arrayBuffer())),
    operationId = input.operationId || uid();
  let receipt = await createAssetUpload(db, actor, {
    operationId,
    name: file.name,
    mime: file.type,
    size: file.size,
    sha256,
    storagePolicyId: input.storagePolicyId,
    alt: input.alt || '',
    group: input.group || '',
  });
  if (receipt.state === 'receiving') {
    for (let part = 0; part < receipt.partCount; part++) {
      if (receipt.receivedParts.some((p) => p.part === part)) continue;
      const chunk = file.slice(
        part * ASSET_PART_BYTES,
        (part + 1) * ASSET_PART_BYTES,
      );
      await receiveAssetPart(
        db,
        actor,
        operationId,
        part,
        digest(Buffer.from(await chunk.arrayBuffer())),
        chunk.stream(),
      );
    }
    receipt = await completeAssetUpload(db, actor, operationId);
  }
  if (receipt.jobId && receipt.state !== 'ready') {
    const job = getAssetJob(db, actor, receipt.jobId);
    if (job.canReconcile) retryAssetJob(db, actor, job.id, true);
    else if (job.canRetry) retryAssetJob(db, actor, job.id);
    await runAssetJob(db, { jobId: job.id });
    receipt = assetUploadReceipt(db, actor, operationId);
  }
  if (receipt.state === 'ready') {
    const job = db
      .prepare(
        'SELECT v.media_id FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.id=?',
      )
      .get(receipt.jobId) as any;
    authorize(db, actor, 'media.read', { mediaId: job.media_id });
    return getMedia(db, job.media_id);
  }
  fail(
    receipt.state === 'unknown' ? 502 : 409,
    receipt.state === 'unknown' ? 'UPLOAD_UNKNOWN' : 'UPLOAD_IN_PROGRESS',
    receipt.error || '图片仍在处理，请稍后刷新上传记录',
  );
}
export function imageAssetUploadReceipt(
  db: Db,
  actor: AccountActor,
  id: string,
) {
  const receipt = assetUploadReceipt(db, actor, id);
  let media;
  if (receipt.state === 'ready') {
    const version = db
      .prepare(
        'SELECT v.media_id FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.id=?',
      )
      .get(receipt.jobId) as any;
    authorize(db, actor, 'media.read', { mediaId: version.media_id });
    media = getMedia(db, version.media_id);
  }
  return {
    operationId: id,
    state:
      receipt.state === 'ready'
        ? 'succeeded'
        : receipt.state === 'unknown'
          ? 'unknown'
          : receipt.state === 'failed' || receipt.state === 'cancelled'
            ? 'failed'
            : receipt.state === 'receiving'
              ? 'pending'
              : 'uploading',
    ...(media ? { media } : {}),
    ...(receipt.error ? { error: receipt.error } : {}),
    updatedAt: now(),
  };
}
export function cancelAccountAssetWork(db: Db, accountId: string) {
  db.prepare(
    "UPDATE asset_uploads SET state='cancelled',error='上传账号已停用，请由有权人员重新选择文件',lease_owner=NULL,lease_until=NULL WHERE account_id=? AND state IN ('receiving','validating')",
  ).run(accountId);
  for (const job of db
    .prepare(
      "SELECT id,state FROM asset_jobs WHERE actor_id=? AND state NOT IN ('ready','cancelled','unknown')",
    )
    .all(accountId) as any[]) {
    setJobState(
      db,
      job.id,
      job.state === 'uploading' ? 'unknown' : 'failed',
      job.state === 'uploading'
        ? '上传账号已停用，请核对已发出的远端结果'
        : '上传账号已停用，请由有权人员重新确认',
      0,
    );
    db.prepare(
      'UPDATE asset_jobs SET lease_owner=NULL,lease_until=NULL WHERE id=?',
    ).run(job.id);
  }
}
export async function cleanupAssetUploads(
  db: Db,
  dataDir?: string,
  owns = () => true,
) {
  const root = assetRoot(db, dataDir);
  db.exec(
    'CREATE TABLE IF NOT EXISTS asset_upload_cleanup(upload_id TEXT PRIMARY KEY,cleaned_at TEXT NOT NULL)',
  );
  db.prepare(
    "UPDATE asset_uploads SET state='receiving',lease_owner=NULL,lease_until=NULL WHERE state='validating' AND lease_until<?",
  ).run(Date.now());
  for (const row of db
    .prepare(
      "SELECT * FROM asset_uploads WHERE (state='cancelled' OR (expires_at<? AND state IN ('receiving','failed'))) AND NOT EXISTS(SELECT 1 FROM asset_upload_cleanup WHERE upload_id=asset_uploads.id) ORDER BY created_at LIMIT 20",
    )
    .all(now()) as any[]) {
    if (!owns()) return;
    z.uuid().parse(row.id);
    db.prepare(
      "UPDATE asset_uploads SET state='cancelled',error=COALESCE(error,'上传已过期，请重新选择文件') WHERE id=?",
    ).run(row.id);
    await rm(join(root, 'uploads', row.id), { recursive: true, force: true });
    if (
      row.source_id &&
      !db.prepare('SELECT 1 FROM asset_sources WHERE id=?').get(row.source_id)
    ) {
      z.uuid().parse(row.source_id);
      await rm(join(root, 'sources', row.source_id), {
        recursive: true,
        force: true,
      });
    }
    if (!owns()) return;
    db.prepare('DELETE FROM asset_parts WHERE upload_id=?').run(row.id);
    db.prepare('INSERT OR IGNORE INTO asset_upload_cleanup VALUES(?,?)').run(
      row.id,
      now(),
    );
  }
}

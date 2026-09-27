import OSS from 'ali-oss';
import { authorize, can, type AccountActor } from './authorization.ts';
import { type Db, uid, now, audit } from './db.ts';
import { createHash } from 'node:crypto';
import { fail } from './errors.ts';
export function ossClient() {
  const accessKeyId = process.env.OSS_ACCESS_KEY_ID;
  const accessKeySecret = process.env.OSS_ACCESS_KEY_SECRET;
  if (!accessKeyId || !accessKeySecret)
    fail(503, 'MEDIA_UNAVAILABLE', '图片上传尚未配置，请联系站点管理员');
  return new OSS({
    accessKeyId,
    accessKeySecret,
    bucket: process.env.OSS_BUCKET || 'kai-p',
    endpoint: process.env.OSS_ENDPOINT || 'https://oss-accelerate.aliyuncs.com',
    secure: true,
    timeout: 30000,
  });
}
function imageType(data: Buffer): { ext: string; mime: string } | null {
  if (
    data.length > 8 &&
    data.subarray(0, 8).equals(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]))
  )
    return { ext: 'png', mime: 'image/png' };
  if (data.length > 3 && data[0] === 255 && data[1] === 216 && data[2] === 255)
    return { ext: 'jpg', mime: 'image/jpeg' };
  if (data.length > 6 && /^GIF8[79]a$/.test(data.subarray(0, 6).toString()))
    return { ext: 'gif', mime: 'image/gif' };
  if (
    data.length > 12 &&
    data.subarray(0, 4).toString() === 'RIFF' &&
    data.subarray(8, 12).toString() === 'WEBP'
  )
    return { ext: 'webp', mime: 'image/webp' };
  return null;
}
export function initMedia(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS media_details(media_id TEXT PRIMARY KEY REFERENCES media(id),alt TEXT NOT NULL DEFAULT '',group_name TEXT NOT NULL DEFAULT '',archived_at TEXT,revision INTEGER NOT NULL DEFAULT 1,updated_at TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS media_upload_operations(operation_id TEXT PRIMARY KEY,account_id TEXT NOT NULL DEFAULT 'legacy',media_id TEXT NOT NULL UNIQUE,sha256 TEXT NOT NULL,size INTEGER NOT NULL,mime TEXT NOT NULL,name TEXT NOT NULL,alt TEXT NOT NULL,group_name TEXT NOT NULL,object_key TEXT NOT NULL UNIQUE,url TEXT NOT NULL,original_url TEXT NOT NULL,storage_id TEXT NOT NULL,state TEXT NOT NULL,error TEXT,lease_owner TEXT,lease_until INTEGER,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);`);
}
import {
  MediaUploadInputSchema,
  MediaQuerySchema,
  MediaUpdateSchema,
  MediaBatchSchema,
  type MediaItem,
  type MediaUploadInput,
  type MediaUploadReceipt,
  type MediaReference,
  type MediaPage,
} from '@sedge/contracts';
export type { MediaItem };
const mediaSelect = `SELECT m.id,m.url,m.original_url originalUrl,m.name,m.mime,m.size,m.created_at createdAt,COALESCE(d.alt,'') alt,COALESCE(d.group_name,'') "group",d.archived_at archivedAt,COALESCE(d.revision,1) revision,COALESCE(d.updated_at,m.created_at) updatedAt FROM media m LEFT JOIN media_details d ON d.media_id=m.id`;
export function getMedia(db: Db, id: string): MediaItem {
  const item = db.prepare(`${mediaSelect} WHERE m.id=?`).get(id) as
    MediaItem | undefined;
  if (!item) fail(404, 'MEDIA_NOT_FOUND', '图片不存在');
  return mediaStorageFields(db, item);
}
function mediaStorageFields(db: Db, item: MediaItem): MediaItem {
  const row = db
    .prepare(
      "SELECT b.binding FROM asset_versions v JOIN asset_storage_bindings b ON b.entity_type='version' AND b.entity_id=v.id WHERE v.media_id=?",
    )
    .get(item.id) as any;
  if (!row) return item;
  const binding = JSON.parse(row.binding),
    policy = db
      .prepare('SELECT name FROM storage_policies WHERE id=?')
      .get(binding.policyId) as any;
  return {
    ...item,
    storagePolicyId: binding.policyId,
    storageName: policy?.name || '原存储',
    deliveryMode: binding.driver === 'local-bundle' ? 'bundled' : 'external',
  };
}
export function queryMedia(
  db: Db,
  input: unknown,
  actor?: AccountActor,
): MediaPage {
  return mediaQuery(db, input, actor);
}
// Media already claimed by a new asset version keeps its asset identity; legacy
// listing must not show the same object twice.
export function queryLegacyMedia(
  db: Db,
  input: unknown,
  actor?: AccountActor,
): MediaPage {
  return mediaQuery(db, input, actor, true);
}
function mediaQuery(
  db: Db,
  input: unknown,
  actor?: AccountActor,
  excludeAssetMedia = false,
): MediaPage {
  const q = MediaQuerySchema.parse(input),
    clauses: string[] = [],
    values: (string | number)[] = [];
  if (actor) {
    authorize(db, actor, 'media.read');
    if (!['owner', 'admin'].includes(actor.role)) {
      clauses.push(
        'EXISTS (SELECT 1 FROM media_ownership o WHERE o.media_id=m.id AND (o.account_id=? OR o.shared=1))',
      );
      values.push(actor.accountId);
    }
  }
  if (excludeAssetMedia)
    clauses.push(
      'NOT EXISTS (SELECT 1 FROM asset_versions v WHERE v.media_id=m.id)',
    );
  if (q.state !== 'all')
    clauses.push(
      `d.archived_at IS ${q.state === 'archived' ? 'NOT ' : ''}NULL`,
    );
  if (q.group !== undefined) {
    clauses.push("COALESCE(d.group_name,'')=?");
    values.push(q.group);
  }
  if (q.mime) {
    clauses.push('m.mime=?');
    values.push(q.mime);
  }
  if (q.q) {
    clauses.push(
      "(instr(lower(m.name),lower(?)) OR instr(lower(COALESCE(d.alt,'')),lower(?)) OR instr(lower(COALESCE(d.group_name,'')),lower(?)))",
    );
    values.push(q.q, q.q, q.q);
  }
  const where = clauses.length ? ` WHERE ${clauses.join(' AND ')}` : '';
  const total = (
    db
      .prepare(
        `SELECT COUNT(*) n FROM media m LEFT JOIN media_details d ON d.media_id=m.id${where}`,
      )
      .get(...values) as { n: number }
  ).n;
  return {
    items: db
      .prepare(
        `${mediaSelect}${where} ORDER BY m.created_at DESC,m.id DESC LIMIT ? OFFSET ?`,
      )
      .all(...values, q.pageSize, (q.page - 1) * q.pageSize)
      .map((item) => mediaStorageFields(db, item as MediaItem)),
    page: q.page,
    pageSize: q.pageSize,
    total,
    totalPages: Math.ceil(total / q.pageSize),
  };
}
function writeDetails(db: Db, item: MediaItem) {
  db.prepare(
    `INSERT INTO media_details(media_id,alt,group_name,archived_at,revision,updated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(media_id) DO UPDATE SET alt=excluded.alt,group_name=excluded.group_name,archived_at=excluded.archived_at,revision=excluded.revision,updated_at=excluded.updated_at`,
  ).run(
    item.id,
    item.alt,
    item.group,
    item.archivedAt,
    item.revision,
    item.updatedAt,
  );
  db.prepare('UPDATE media SET name=? WHERE id=?').run(item.name, item.id);
  if (
    db
      .prepare(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name='asset_versions'",
      )
      .get()
  ) {
    const version = db
      .prepare('SELECT source_id FROM asset_versions WHERE media_id=?')
      .get(item.id) as { source_id: string } | undefined;
    if (version) {
      db.prepare(
        'UPDATE asset_sources SET name=?,alt=?,group_name=?,archived=?,revision=revision+1 WHERE id=?',
      ).run(
        item.name,
        item.alt,
        item.group,
        Number(!!item.archivedAt),
        version.source_id,
      );
      db.prepare(
        'UPDATE media SET name=? WHERE id IN(SELECT media_id FROM asset_versions WHERE source_id=?)',
      ).run(item.name, version.source_id);
      db.prepare(
        'UPDATE media_details SET alt=?,group_name=?,archived_at=?,revision=revision+1,updated_at=? WHERE media_id!=? AND media_id IN(SELECT media_id FROM asset_versions WHERE source_id=?)',
      ).run(
        item.alt,
        item.group,
        item.archivedAt,
        item.updatedAt,
        item.id,
        version.source_id,
      );
    }
  }
}
export function updateMedia(
  db: Db,
  id: string,
  input: unknown,
  actor?: AccountActor,
) {
  const patch = MediaUpdateSchema.parse(input);
  return db.transaction(() => {
    if (actor) authorize(db, actor, 'media.write', { mediaId: id });
    const item = getMedia(db, id);
    if (item.revision !== patch.baseRevision)
      fail(409, 'MEDIA_CONFLICT', '图片已被修改，请刷新后重新编辑');
    const updated = {
      ...item,
      ...(patch.name !== undefined ? { name: patch.name } : {}),
      ...(patch.alt !== undefined ? { alt: patch.alt } : {}),
      ...(patch.group !== undefined ? { group: patch.group } : {}),
      revision: item.revision + 1,
      updatedAt: now(),
    };
    writeDetails(db, updated);
    audit(db, 'media.update', id);
    return updated;
  })();
}
export function batchMedia(db: Db, input: unknown, actor?: AccountActor) {
  const action = MediaBatchSchema.parse(input);
  return db.transaction(() => {
    const items = action.selections.map((selected) => {
      if (actor) authorize(db, actor, 'media.write', { mediaId: selected.id });
      const item = getMedia(db, selected.id);
      if (item.revision !== selected.revision)
        fail(409, 'MEDIA_CONFLICT', '所选图片已被修改，请刷新后重新选择');
      return item;
    });
    return items.map((item) => {
      const updated = {
        ...item,
        group: action.action === 'group' ? action.group! : item.group,
        archivedAt:
          action.action === 'archive'
            ? now()
            : action.action === 'restore'
              ? null
              : item.archivedAt,
        revision: item.revision + 1,
        updatedAt: now(),
      };
      writeDetails(db, updated);
      audit(db, `media.${action.action}`, item.id);
      return updated;
    });
  })();
}
export function mediaGroups(db: Db, actor?: AccountActor) {
  if (actor) {
    const groups = new Map<string, number>();
    let page = 1;
    while (true) {
      const result = queryMedia(db, { page, pageSize: 100 }, actor);
      for (const item of result.items)
        groups.set(item.group, (groups.get(item.group) || 0) + 1);
      if (page >= result.totalPages) break;
      page++;
    }
    return [...groups].map(([name, count]) => ({ name, count }));
  }

  return db
    .prepare(
      `SELECT COALESCE(d.group_name,'') name,COUNT(*) count FROM media m LEFT JOIN media_details d ON d.media_id=m.id GROUP BY COALESCE(d.group_name,'') ORDER BY name`,
    )
    .all();
}
export interface MediaStorage {
  identity: string;
  prefix: string;
  publicUrl: string;
  read(key: string): Promise<{ bytes: Buffer; ownerId: string } | null>;
  write(
    key: string,
    bytes: Buffer,
    metadata: { id: string; digest: string; mime: string },
  ): Promise<void>;
}
export function mediaStorage(): MediaStorage {
  const client = ossClient(),
    prefix = (process.env.OSS_PREFIX || 'sorkai').replace(/^\/+|\/+$/g, ''),
    publicUrl = (
      process.env.OSS_PUBLIC_URL || 'https://img.kai233.top'
    ).replace(/\/$/, '');
  if (!/^[-\w/]+$/.test(prefix)) fail(503, 'MEDIA_CONFIG', '图片目录配置无效');
  let origin: URL;
  try {
    origin = new URL(publicUrl);
  } catch {
    fail(503, 'MEDIA_CONFIG', '图片地址配置无效');
  }
  if (
    !['http:', 'https:'].includes(origin.protocol) ||
    origin.username ||
    origin.password ||
    origin.search ||
    origin.hash
  )
    fail(503, 'MEDIA_CONFIG', '图片地址配置无效');
  return {
    prefix,
    publicUrl,
    identity: createHash('sha256')
      .update(
        JSON.stringify([
          process.env.OSS_BUCKET || 'kai-p',
          process.env.OSS_ENDPOINT || 'https://oss-accelerate.aliyuncs.com',
          prefix,
          publicUrl,
        ]),
      )
      .digest('hex'),
    async read(key) {
      try {
        const result = await client.get(key);
        const headers = result.res.headers as Record<string, string>;
        return {
          bytes: Buffer.from(result.content),
          ownerId: headers['x-oss-meta-sedgeblog'] || '',
        };
      } catch (error) {
        if ((error as { code?: string }).code === 'NoSuchKey') return null;
        throw new Error('图片状态暂时无法核对');
      }
    },
    async write(key, bytes, metadata) {
      await client.put(key, bytes, {
        mime: metadata.mime,
        headers: {
          'x-oss-forbid-overwrite': 'true',
          'Cache-Control': 'public, max-age=31536000, immutable',
          'x-oss-meta-sedgeblog': metadata.id,
          'x-oss-meta-sha256': metadata.digest,
        },
      });
    },
  };
}
type UploadRow = {
  account_id: string;
  operation_id: string;
  media_id: string;
  sha256: string;
  size: number;
  mime: string;
  name: string;
  alt: string;
  group_name: string;
  object_key: string;
  url: string;
  original_url: string;
  storage_id: string;
  state: MediaUploadReceipt['state'];
  error: string | null;
  lease_owner: string | null;
  lease_until: number | null;
  created_at: string;
  updated_at: string;
};
export function mediaUploadReceipt(
  db: Db,
  id: string,
  accountId = 'legacy',
): MediaUploadReceipt {
  const row = db
    .prepare('SELECT * FROM media_upload_operations WHERE operation_id=?')
    .get(id) as UploadRow | undefined;
  if (!row || row.account_id !== accountId)
    fail(404, 'UPLOAD_NOT_FOUND', '未找到上传记录，可使用原文件重试');
  return {
    operationId: id,
    state: row.state,
    ...(row.state === 'succeeded' ? { media: getMedia(db, row.media_id) } : {}),
    ...(row.error ? { error: row.error } : {}),
    updatedAt: row.updated_at,
  };
}
export async function uploadMedia(
  db: Db,
  file: File,
  input: MediaUploadInput = {},
  injectedStorage?: MediaStorage,
  accountId = 'legacy',
): Promise<MediaItem> {
  const options = MediaUploadInputSchema.parse(input),
    operationId = options.operationId || uid();
  if (!file.size || file.size > 15 * 1024 * 1024)
    fail(413, 'FILE_TOO_LARGE', '请选择 15 MB 以内的非空图片');
  const bytes = Buffer.from(await file.arrayBuffer()),
    type = imageType(bytes);
  if (!type) fail(400, 'INVALID_IMAGE', '请选择 PNG、JPEG、GIF 或 WebP 图片');
  const digest = createHash('sha256').update(bytes).digest('hex');
  let row = db
    .prepare('SELECT * FROM media_upload_operations WHERE operation_id=?')
    .get(operationId) as UploadRow | undefined;
  if (row && row.account_id !== accountId)
    fail(409, 'UPLOAD_CONFLICT', '该上传编号已被使用，请重新选择图片');
  if (
    row &&
    (row.sha256 !== digest || row.size !== file.size || row.mime !== type.mime)
  )
    fail(409, 'UPLOAD_CONFLICT', '该上传记录对应不同文件，请重新选择图片');
  if (row?.state === 'succeeded') return getMedia(db, row.media_id);
  const storage = injectedStorage || mediaStorage();
  if (!row) {
    const id = uid(),
      stamp = now(),
      key = `${storage.prefix}/${stamp.slice(0, 7)}/${id}.${type.ext}`,
      originalUrl = `${storage.publicUrl}/${key}`,
      url = originalUrl + (type.ext === 'webp' ? '' : '!webp');
    db.prepare(
      `INSERT OR IGNORE INTO media_upload_operations(operation_id,account_id,media_id,sha256,size,mime,name,alt,group_name,object_key,url,original_url,storage_id,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
    ).run(
      operationId,
      accountId,
      id,
      digest,
      file.size,
      type.mime,
      file.name.slice(0, 240) || '图片',
      options.alt,
      options.group,
      key,
      url,
      originalUrl,
      storage.identity,
      'pending',
      stamp,
      stamp,
    );
    row = db
      .prepare('SELECT * FROM media_upload_operations WHERE operation_id=?')
      .get(operationId) as UploadRow;
  }
  if (row.account_id !== accountId)
    fail(409, 'UPLOAD_CONFLICT', '该上传编号已被使用，请重新选择图片');
  if (row.sha256 !== digest || row.size !== file.size || row.mime !== type.mime)
    fail(409, 'UPLOAD_CONFLICT', '该上传记录对应不同文件，请重新选择图片');
  if (row.storage_id !== storage.identity)
    fail(
      409,
      'MEDIA_CONFIG_CHANGED',
      '上传位置已变更，请联系管理员核对原上传记录',
    );
  const owner = uid();
  const claimed = db
    .prepare(
      `UPDATE media_upload_operations SET state='uploading',lease_owner=?,lease_until=?,updated_at=?,error=NULL WHERE operation_id=? AND state!='succeeded' AND (lease_until IS NULL OR lease_until<?)`,
    )
    .run(owner, Date.now() + 120000, now(), operationId, Date.now());
  if (!claimed.changes) {
    const receipt = mediaUploadReceipt(db, operationId, accountId);
    if (receipt.media) return receipt.media;
    fail(
      409,
      'UPLOAD_IN_PROGRESS',
      '图片仍在上传或核对，请稍后使用同一文件重试',
    );
  }
  const reserved = row;
  try {
    let object = await storage.read(reserved.object_key);
    if (!object) {
      try {
        await storage.write(reserved.object_key, bytes, {
          id: reserved.media_id,
          digest,
          mime: type.mime,
        });
      } catch {
        /* Always reconcile a potentially successful write. */
      }
      object = await storage.read(reserved.object_key);
    }
    if (
      !object ||
      object.ownerId !== reserved.media_id ||
      createHash('sha256').update(object.bytes).digest('hex') !== digest
    )
      throw new Error('未确认图片归属或完整性');
    return db.transaction(() => {
      const current = db
        .prepare('SELECT * FROM media_upload_operations WHERE operation_id=?')
        .get(operationId) as UploadRow;
      if (current.state === 'succeeded') return getMedia(db, current.media_id);
      if (current.lease_owner !== owner)
        fail(409, 'UPLOAD_IN_PROGRESS', '图片正在核对，请稍后刷新');
      db.prepare(
        'INSERT INTO media(id,object_key,url,original_url,name,mime,size,sha256,created_at) VALUES(?,?,?,?,?,?,?,?,?)',
      ).run(
        reserved.media_id,
        reserved.object_key,
        reserved.url,
        reserved.original_url,
        reserved.name,
        reserved.mime,
        reserved.size,
        reserved.sha256,
        reserved.created_at,
      );
      writeDetails(db, {
        id: reserved.media_id,
        url: reserved.url,
        originalUrl: reserved.original_url,
        name: reserved.name,
        mime: reserved.mime as MediaItem['mime'],
        size: reserved.size,
        createdAt: reserved.created_at,
        alt: reserved.alt,
        group: reserved.group_name,
        archivedAt: null,
        revision: 1,
        updatedAt: now(),
      });
      db.prepare(
        "UPDATE media_upload_operations SET state='succeeded',lease_owner=NULL,lease_until=NULL,error=NULL,updated_at=? WHERE operation_id=?",
      ).run(now(), operationId);
      audit(db, 'media.upload', reserved.media_id);
      return getMedia(db, reserved.media_id);
    })();
  } catch {
    db.prepare(
      "UPDATE media_upload_operations SET state='unknown',error=?,lease_owner=NULL,lease_until=NULL,updated_at=? WHERE operation_id=? AND lease_owner=?",
    ).run('尚未确认上传结果，请保留原文件并重试', now(), operationId, owner);
    fail(502, 'UPLOAD_UNKNOWN', '尚未确认上传结果，请保留原文件并重试');
  }
}
export function mediaReferences(
  db: Db,
  id: string,
  actor?: AccountActor,
): MediaReference[] {
  if (actor) authorize(db, actor, 'media.read', { mediaId: id });
  const item = getMedia(db, id),
    result: MediaReference[] = [];
  const scans: {
    table: string;
    fields: string[];
    kind: MediaReference['kind'];
    id: string;
    revision?: string;
    label: string;
  }[] = [
    {
      table: 'revisions',
      fields: ['value'],
      kind: 'revision',
      id: 'content_id',
      revision: 'revision',
      label: '内容修订',
    },
    {
      table: 'releases',
      fields: ['bundle'],
      kind: 'release',
      id: 'id',
      label: '发布快照',
    },
    {
      table: 'theme_configs',
      fields: ['options'],
      kind: 'theme',
      id: 'package_digest',
      revision: 'revision',
      label: '主题配置',
    },
    {
      table: 'theme_state',
      fields: ['published_snapshot'],
      kind: 'theme',
      id: 'id',
      label: '已发布主题',
    },
    {
      table: 'theme_previews',
      fields: ['bundle'],
      kind: 'preview',
      id: 'id',
      label: '主题预览',
    },
    {
      table: 'settings',
      fields: ['value'],
      kind: 'settings',
      id: 'id',
      label: '站点设置',
    },
    {
      table: 'plugins',
      fields: ['settings'],
      kind: 'plugin',
      id: 'id',
      label: '扩展配置',
    },
    {
      table: 'plugin_revisions',
      fields: ['settings'],
      kind: 'plugin',
      id: 'plugin_id',
      revision: 'revision',
      label: '扩展历史配置',
    },
    {
      table: 'extension_jobs',
      fields: ['payload', 'result'],
      kind: 'task',
      id: 'id',
      label: '任务记录',
    },
  ];
  for (const scan of scans) {
    if (
      actor &&
      !['owner', 'admin'].includes(actor.role) &&
      scan.table !== 'revisions'
    )
      continue;
    if (
      !db
        .prepare("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?")
        .get(scan.table)
    )
      continue;
    // Match inside SQLite so large snapshot columns never enter this process.
    // `\/` is the JSON-escaped form of the same URL substring.
    const rows = db
      .prepare(
        `SELECT * FROM ${scan.table} WHERE ${scan.fields
          .map(
            (field) =>
              `(typeof(${field})='text' AND instr(replace(${field},'\\/','/'),?)>0)`,
          )
          .join(' OR ')}`,
      )
      .all(...scan.fields.map(() => item.originalUrl)) as Record<
      string,
      unknown
    >[];
    for (const row of rows) {
      if (
        actor &&
        scan.table === 'revisions' &&
        !can(db, actor, 'content.read', { contentId: String(row.content_id) })
      )
        continue;
      let label = scan.label;
      let href: string | undefined;
      if (scan.kind === 'revision') {
        try {
          const value = JSON.parse(String(row.value));
          if (typeof value.title === 'string')
            label = value.title.slice(0, 200);
          const section = (
            {
              post: 'posts',
              page: 'pages',
              link: 'links',
              moment: 'moments',
              album: 'albums',
            } as Record<string, string>
          )[value.kind];
          if (section) href = `/admin/${section}/${row[scan.id]}`;
        } catch {}
      }
      result.push({
        kind: scan.kind,
        label,
        id: String(row[scan.id]),
        ...(scan.revision ? { revision: Number(row[scan.revision]) } : {}),
        ...(typeof row.created_at === 'string'
          ? { createdAt: row.created_at }
          : {}),
        ...(href ? { href } : {}),
      });
    }
  }
  return result;
}

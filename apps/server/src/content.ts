import { freezeBundleMedia } from './bundled-media.ts';
import { publicAnalytics } from './analytics.ts';
import {
  ContentInputSchema,
  SiteSettingsSchema,
  validatePublicPaths,
  type AdminContent,
  type ContentBundle,
  type ContentInput,
  type PublicContent,
  type PublicComment,
  type Snapshot,
  type ThemeSnapshot,
  type PublishedExtensions,
} from '@sedge/contracts';
import { type Db, now, uid, audit } from './db.ts';
import { fail } from './errors.ts';
import type { AccountActor } from './authorization.ts';
import {
  contentEnabled,
  requireContentPlugin,
  freezeExtensions,
} from './extensions.ts';
import { publishingTheme, assertPublishingCompatibility } from './themes.ts';
export type ContentRow = {
  id: string;
  path: string;
  revision: number;
  selected_revision: number | null;
  withdrawn: number;
  updated_at: string;
  source_key: string | null;
  source_hash: string | null;
  import_revision: number | null;
};
export const settings = (db: Db) =>
  SiteSettingsSchema.parse(
    JSON.parse(
      (
        db.prepare('SELECT value FROM settings WHERE id=1').get() as {
          value: string;
        }
      ).value,
    ),
  );
export function rowOf(db: Db, id: string): ContentRow {
  const row = db.prepare('SELECT * FROM contents WHERE id=?').get(id) as
    ContentRow | undefined;
  return row || fail(404, 'NOT_FOUND', '内容不存在');
}
export function revisionOf(db: Db, id: string, revision: number): ContentInput {
  const row = db
    .prepare('SELECT value FROM revisions WHERE content_id=? AND revision=?')
    .get(id, revision) as { value: string } | undefined;
  return row
    ? JSON.parse(row.value)
    : fail(404, 'REVISION_NOT_FOUND', '文章修订不存在');
}
export function getContent(db: Db, id: string): AdminContent {
  const row = rowOf(db, id);
  return {
    id,
    revision: row.revision,
    publishedRevision: row.selected_revision,
    withdrawn: !!row.withdrawn,
    updatedAt: row.updated_at,
    content: revisionOf(db, id, row.revision),
  };
}
export const CONTENT_STATUSES = [
  'all',
  'draft',
  'changed',
  'published',
  'withdrawn',
] as const;
export type ContentListQuery = {
  kind?: string;
  q?: string;
  status?: string;
  group?: string;
  page?: number | string;
  pageSize?: number | string;
  unpaged?: boolean;
};
export const CONTENT_PAGE_MAX = 200;
// The admin list is served from one JOIN over contents and their current
// revision: permission, kind, search, status and group all narrow the row set
// in SQL, so a long blog never turns into a per-content authorization sweep.
export function listContents(
  db: Db,
  actor: AccountActor,
  query: ContentListQuery = {},
) {
  const kind = (query.kind || '').slice(0, 32),
    search = (query.q || '').trim().slice(0, 200),
    status = CONTENT_STATUSES.includes(query.status as any)
      ? query.status!
      : 'all',
    group = (query.group || '').slice(0, 80),
    page = Math.max(1, Math.floor(Number(query.page) || 1)),
    pageSize = Math.min(
      CONTENT_PAGE_MAX,
      Math.max(1, Math.floor(Number(query.pageSize) || 24)),
    );
  const params: unknown[] = [];
  const where: string[] = [];
  if (kind) {
    where.push("json_extract(r.value,'$.kind')=?");
    params.push(kind);
  }
  if (!['owner', 'admin'].includes(actor.role)) {
    where.push(
      'EXISTS (SELECT 1 FROM content_ownership o WHERE o.content_id=c.id AND o.account_id=?)',
    );
    params.push(actor.accountId);
  }
  if (status === 'draft')
    where.push('c.selected_revision IS NULL AND c.withdrawn=0');
  else if (status === 'changed')
    where.push(
      'c.selected_revision IS NOT NULL AND c.selected_revision!=c.revision AND c.withdrawn=0',
    );
  else if (status === 'published')
    where.push('c.selected_revision IS NOT NULL AND c.withdrawn=0');
  else if (status === 'withdrawn') where.push('c.withdrawn=1');
  if (search) {
    where.push(
      "(instr(lower(json_extract(r.value,'$.title')),lower(?))>0 OR instr(lower(c.path),lower(?))>0 OR instr(lower(json_extract(r.value,'$.path')),lower(?))>0 OR EXISTS (SELECT 1 FROM json_each(r.value,'$.tags') t WHERE instr(lower(t.value),lower(?))>0))",
    );
    params.push(search, search, search, search);
  }
  if (group) {
    where.push("json_extract(r.value,'$.features.link.group')=?");
    params.push(group);
  }
  const filter = where.length ? ' WHERE ' + where.join(' AND ') : '';
  const join =
    ' FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.revision' +
    filter;
  const total = Number(
    (db.prepare('SELECT count(*) n' + join).get(...params) as any).n,
  );
  const rows = (
    query.unpaged
      ? db
          .prepare(
            'SELECT c.id,c.revision,c.selected_revision,c.withdrawn,c.updated_at,r.value' +
              join +
              ' ORDER BY c.updated_at DESC,c.rowid ASC',
          )
          .all(...params)
      : db
          .prepare(
            'SELECT c.id,c.revision,c.selected_revision,c.withdrawn,c.updated_at,r.value' +
              join +
              ' ORDER BY c.updated_at DESC,c.rowid ASC LIMIT ? OFFSET ?',
          )
          .all(...params, pageSize, (page - 1) * pageSize)
  ) as any[];
  return {
    items: rows.map((row) => ({
      id: row.id as string,
      revision: row.revision as number,
      publishedRevision: (row.selected_revision as number | null) ?? null,
      withdrawn: !!row.withdrawn,
      updatedAt: row.updated_at as string,
      content: JSON.parse(row.value as string) as ContentInput,
    })),
    total,
    page,
    pageSize,
    totalPages: Math.ceil(total / pageSize),
  };
}
function checkPath(db: Db, path: string, id?: string) {
  if (
    ['/', '/archives', '/tags', '/categories', '/search', '/404'].includes(
      path,
    ) ||
    /^\/(page|index)\//.test(path) ||
    /^\/(?:_themes|_media)(?:\/|$)/.test(path)
  )
    fail(409, 'RESERVED_PATH', '该地址已由站点导航使用');
  if (
    db
      .prepare('SELECT id FROM contents WHERE path=? AND id!=?')
      .get(path, id || '')
  )
    fail(409, 'PATH_CONFLICT', '该地址已被其他内容使用');
  if (
    db
      .prepare(
        "SELECT c.id FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.selected_revision WHERE json_extract(r.value,'$.path')=? AND c.id!=?",
      )
      .get(path, id || '')
  )
    fail(409, 'PATH_CONFLICT', '该地址已被其他内容的公开修订使用');
  const redirect = db
    .prepare('SELECT destination FROM redirects WHERE path=?')
    .get(path) as { destination: string } | undefined;
  if (redirect)
    fail(409, 'PATH_CONFLICT', '该地址已用于历史跳转，请选用其他地址');
}
export function saveContent(db: Db, raw: unknown, id?: string): AdminContent {
  const input = ContentInputSchema.parse(raw);
  const { baseRevision, ...clean } = input;
  return db.transaction(() => {
    const stamp = now();
    requireContentPlugin(db, input);
    if (id)
      requireContentPlugin(db, revisionOf(db, id, rowOf(db, id).revision));
    checkPath(db, input.path, id);
    if (id) {
      const row = rowOf(db, id);
      if (baseRevision !== row.revision)
        fail(
          409,
          'REVISION_CONFLICT',
          '文章已在其他窗口修改，请重新载入后合并',
        );
      // A route is an immutable public identifier until explicitly migrated, never move old selected content with a draft edit.
      if (row.selected_revision !== null && input.path !== row.path)
        fail(
          409,
          'PUBLISHED_PATH_LOCKED',
          '已发布内容需保留原地址；请新建页面并配置迁移跳转',
        );
      db.prepare(
        'UPDATE contents SET path=?,revision=revision+1,updated_at=? WHERE id=?',
      ).run(input.path, stamp, id);
      db.prepare('INSERT INTO revisions VALUES(?,?,?,?)').run(
        id,
        row.revision + 1,
        JSON.stringify(clean),
        stamp,
      );
    } else {
      id = uid();
      db.prepare(
        'INSERT INTO contents(id,path,revision,updated_at) VALUES(?,?,1,?)',
      ).run(id, input.path, stamp);
      db.prepare('INSERT INTO revisions VALUES(?,1,?,?)').run(
        id,
        JSON.stringify(clean),
        stamp,
      );
    }
    audit(db, 'content.save', id);
    return getContent(db, id);
  })();
}
export function publicComments(db: Db, id: string): PublicComment[] {
  const rows = db
    .prepare(
      `SELECT id,subject_id,parent_id,name,website,body,created_at,is_admin FROM comments WHERE subject_id=? AND status='approved' ORDER BY created_at,id`,
    )
    .all(id) as {
    id: string;
    subject_id: string;
    parent_id: string | null;
    name: string;
    website: string;
    body: string;
    created_at: string;
    is_admin: number;
  }[];
  const approved = new Set(rows.map((r) => r.id));
  return rows.map((r) => ({
    id: r.id,
    subjectId: r.subject_id,
    parentId: r.parent_id && approved.has(r.parent_id) ? r.parent_id : null,
    name: r.name,
    website: r.website,
    body: r.body,
    createdAt: r.created_at,
    isAdmin: !!r.is_admin,
  }));
}
export function snapshot(db: Db, id: string): Snapshot {
  // Legacy totals live in their own table so a rebuild never double counts and
  // the Go core computes the same numbers on the same database.
  const legacy = db
    .prepare('SELECT views,likes FROM legacy_stats WHERE subject_id=?')
    .get(id) as { views: number; likes: number } | undefined;
  return {
    comments: publicComments(db, id),
    likes: Number(
      (
        db
          .prepare(
            'SELECT count(*) n FROM reactions WHERE subject_id=? AND liked=1',
          )
          .get(id) as { n: number }
      ).n + (legacy?.likes || 0),
    ),
    views: Number(
      (
        db
          .prepare('SELECT count(*) n FROM views WHERE subject_id=?')
          .get(id) as { n: number }
      ).n + (legacy?.views || 0),
    ),
    generatedAt: now(),
  };
}
export function publicSubject(db: Db, id: string) {
  const row = rowOf(db, id);
  if (row.withdrawn || row.selected_revision === null)
    fail(404, 'NOT_FOUND', '内容暂不可访问');
  const content = revisionOf(db, id, row.selected_revision);
  if (!contentEnabled(db, content)) fail(404, 'NOT_FOUND', '内容暂不可访问');
  return content;
}
export type ContentSelection = { id: string; revision: number };
export function selectedContent(
  db: Db,
  selections: ContentSelection[] = [],
): PublicContent[] {
  if (new Set(selections.map((s) => s.id)).size !== selections.length)
    fail(400, 'DUPLICATE_SELECTION', '同一文章只能选择一个修订');
  const selected = new Map<string, number>();
  const rows = db
    .prepare(
      'SELECT * FROM contents WHERE withdrawn=0 AND selected_revision IS NOT NULL',
    )
    .all() as ContentRow[];
  for (const row of rows) selected.set(row.id, row.selected_revision!);
  for (const selection of selections) {
    const row = rowOf(db, selection.id);
    if (row.withdrawn)
      fail(409, 'WITHDRAWN', '撤回内容不能再次发布，请新建内容');
    requireContentPlugin(db, revisionOf(db, row.id, selection.revision));
    selected.set(row.id, selection.revision);
  }
  return [...selected]
    .filter(([id, revision]) =>
      contentEnabled(db, revisionOf(db, id, revision)),
    )
    .map(([id, revision]) => {
      const content = revisionOf(db, id, revision);
      if (content.publishedAt && Date.parse(content.publishedAt) > Date.now())
        fail(409, 'FUTURE_DATE', '发布时间尚未到达，请调整后再发布');
      checkPath(db, content.path, id);
      const created = (
        db
          .prepare(
            'SELECT created_at FROM revisions WHERE content_id=? AND revision=?',
          )
          .get(id, revision) as { created_at: string }
      ).created_at;
      return {
        ...content,
        id,
        revision,
        publishedAt: content.publishedAt || created,
        updatedAt: created,
        snapshot: snapshot(db, id),
      };
    });
}
export function makeContentBundle(
  db: Db,
  selections: ContentSelection[],
  theme: ThemeSnapshot,
  identity: { releaseId: string; generation: number; generatedAt: string },
  extensionSnapshot?: PublishedExtensions | null,
): ContentBundle {
  const bundle: ContentBundle = {
    schemaVersion: 2,
    analytics: publicAnalytics(db),
    ...identity,
    theme,
    settings: settings(db),
    contents: selectedContent(db, selections),
    ...(extensionSnapshot === null
      ? {}
      : { extensions: extensionSnapshot || freezeExtensions(db) }),
    redirects: db
      .prepare('SELECT path as "from",destination as "to" FROM redirects')
      .all() as { from: string; to: string }[],
  };
  freezeBundleMedia(db, bundle);
  assertPublishingCompatibility(db, bundle.theme!, bundle.extensions);
  try {
    validatePublicPaths(
      bundle.contents,
      bundle.redirects,
      bundle.settings.pageSize,
      bundle.extensions,
      bundle.settings.enhancements,
      bundle.settings.categoryDefinitions,
    );
  } catch {
    fail(
      409,
      'PATH_CONFLICT',
      '所选内容与站点导航、分类或标签地址冲突，请修改后重试',
    );
  }
  return bundle;
}
export function releaseIdentity(db: Db) {
  return {
    releaseId: uid(),
    generation: (
      db
        .prepare('SELECT coalesce(max(generation),0)+1 n FROM releases')
        .get() as { n: number }
    ).n,
    generatedAt: now(),
  };
}
export function persistRelease(
  db: Db,
  bundle: ContentBundle,
  targets: string[],
  select = true,
) {
  if (select)
    for (const content of bundle.contents)
      db.prepare('UPDATE contents SET selected_revision=? WHERE id=?').run(
        content.revision,
        content.id,
      );
  db.prepare(
    'INSERT INTO releases(id,generation,bundle,created_at,targets) VALUES(?,?,?,?,?)',
  ).run(
    bundle.releaseId,
    bundle.generation,
    JSON.stringify(bundle),
    bundle.generatedAt,
    JSON.stringify(targets),
  );
  // The list reads this small summary, and a withdrawal locates affected
  // releases through the reference index, instead of decoding whole bundles.
  db.prepare('INSERT OR REPLACE INTO release_summaries VALUES(?,?)').run(
    bundle.releaseId,
    JSON.stringify(bundle.theme ?? null),
  );
  for (const content of bundle.contents) {
    db.prepare(
      'INSERT OR IGNORE INTO release_content_refs VALUES(?,?)',
    ).run(bundle.releaseId, content.id);
    for (const comment of content.snapshot.comments)
      db.prepare(
        'INSERT OR IGNORE INTO release_comment_refs VALUES(?,?)',
      ).run(bundle.releaseId, comment.id);
  }
  db.prepare('INSERT INTO jobs(id,release_id) VALUES(?,?)').run(
    uid(),
    bundle.releaseId,
  );
  audit(db, 'release.queue', bundle.releaseId);
  return { releaseId: bundle.releaseId, generation: bundle.generation };
}
export function queueRelease(
  db: Db,
  selections: ContentSelection[],
  targets: string[],
): { releaseId: string; generation: number } {
  return db.transaction(() => {
    const bundle = makeContentBundle(
      db,
      selections,
      publishingTheme(db),
      releaseIdentity(db),
    );
    db.prepare('DELETE FROM snapshot_dirty').run();
    return persistRelease(db, bundle, targets);
  })();
}
export function invalidateReleases(
  db: Db,
  kind: 'content' | 'comment',
  entityId: string,
) {
  db.prepare('INSERT OR IGNORE INTO withdrawals VALUES(?,?,?)').run(
    kind,
    entityId,
    now(),
  );
  // The reference index narrows the scan to releases that actually froze this
  // entity. Releases predating the index keep the bundle scan, so historical
  // databases stay correct.
  const table = kind === 'content' ? 'release_content_refs' : 'release_comment_refs';
  const indexed = new Set(
    (
      db
        .prepare(
          `SELECT release_id FROM ${table} WHERE ${kind === 'content' ? 'content_id' : 'comment_id'}=?`,
        )
        .all(entityId) as { release_id: string }[]
    ).map((row) => row.release_id),
  );
  const rows = (
    db
      .prepare(
        'SELECT id,bundle FROM releases WHERE revoked=0 AND (id IN (SELECT release_id FROM release_content_refs) OR id IN (SELECT release_id FROM release_comment_refs))',
      )
      .all() as { id: string; bundle: string }[]
  ).filter((row) => indexed.has(row.id));
  const legacy = (
    db
      .prepare(
        'SELECT id,bundle FROM releases WHERE revoked=0 AND id NOT IN (SELECT release_id FROM release_content_refs) AND id NOT IN (SELECT release_id FROM release_comment_refs)',
      )
      .all() as { id: string; bundle: string }[]
  );
  for (const row of [...rows, ...legacy]) {
    const bundle = JSON.parse(row.bundle) as ContentBundle;
    const contains = bundle.contents.some((c) =>
      kind === 'content'
        ? c.id === entityId
        : c.snapshot.comments.some((x) => x.id === entityId),
    );
    if (contains) {
      db.prepare('UPDATE releases SET revoked=1 WHERE id=?').run(row.id);
      db.prepare(
        `INSERT OR IGNORE INTO cleanup_jobs(id,deployment_id,release_id,target,updated_at) SELECT lower(hex(randomblob(16))),id,release_id,target,? FROM deployments WHERE release_id=? AND state IN ('succeeded','uploading','verifying','unknown')`,
      ).run(now(), row.id);
      db.prepare(
        "UPDATE deployments SET state='blocked',error='内容已撤回，禁止继续部署' WHERE release_id=? AND state='queued'",
      ).run(row.id);
    }
  }
}
export function withdrawContent(db: Db, id: string, targets: string[]) {
  return db.transaction(() => {
    rowOf(db, id);
    db.prepare(
      'UPDATE contents SET withdrawn=1,selected_revision=NULL WHERE id=?',
    ).run(id);
    invalidateReleases(db, 'content', id);
    audit(db, 'content.withdraw', id);
    return queueRelease(db, [], targets);
  })();
}
export function rollback(db: Db, releaseId: string, targets: string[]) {
  return db.transaction(() => {
    const row = db
      .prepare('SELECT bundle,revoked FROM releases WHERE id=?')
      .get(releaseId) as { bundle: string; revoked: number } | undefined;
    if (!row) fail(404, 'NOT_FOUND', '发布记录不存在');
    if (row.revoked)
      fail(409, 'REVOKED_RELEASE', '此版本包含已撤回内容，不能回滚');
    const old = JSON.parse(row.bundle) as ContentBundle;
    for (const content of old.contents) {
      if (rowOf(db, content.id).withdrawn)
        fail(409, 'REVOKED_RELEASE', '此版本包含已撤回内容，不能回滚');
    }
    // New generation, same content revisions; refresh comments/settings so hidden data can never be resurrected.
    db.prepare('UPDATE contents SET selected_revision=NULL').run();
    const selections = old.contents.map((c) => ({
      id: c.id,
      revision: c.revision,
    }));
    if (old.extensions)
      for (const plugin of old.extensions.plugins)
        if (!freezeExtensions(db).plugins.some((p) => p.id === plugin.id))
          fail(
            409,
            'PLUGIN_DISABLED',
            '历史版本包含已停用功能，请启用后再恢复',
          );
    const bundle = makeContentBundle(
      db,
      selections,
      publishingTheme(db),
      releaseIdentity(db),
      old.extensions || null,
    );
    return persistRelease(db, bundle, targets);
  })();
}

import { assetRoot } from './assets.ts';
import { randomBytes } from 'node:crypto';
import { resolve, join } from 'node:path';
import {
  type ContentBundle,
  type ThemePreview,
  type ThemeSnapshot,
} from '@sedge/contracts';
import { buildRelease, DeploymentError } from '@sedge/publisher';
import { runtimeDigest } from '@sedge/theme-tools';
import { type Db, uid, now, audit } from './db.ts';
import { fail } from './errors.ts';
import { extensionsFingerprint, ensureExtensions } from './extensions.ts';
import { hash } from './auth.ts';
import {
  dataRoot,
  ensureThemes,
  freezeTheme,
  installedTheme,
  previewOrigin,
} from './themes.ts';
import {
  makeContentBundle,
  persistRelease,
  releaseIdentity,
  type ContentSelection,
} from './content.ts';

type PreviewRow = {
  id: string;
  state: ThemePreview['state'];
  bundle: string;
  base_fingerprint: string;
  selection_revision: number;
  package_digest: string;
  config_revision: number;
  created_at: string;
  expires_at: string;
  error: string | null;
  artifact_dir: string | null;
  published_release_id: string | null;
};
function rowOf(db: Db, id: string): PreviewRow {
  ensureExtensions(db);
  const row = db.prepare('SELECT * FROM theme_previews WHERE id=?').get(id) as
    PreviewRow | undefined;
  if (!row) fail(404, 'THEME_PREVIEW_NOT_FOUND', '预览不存在，请重新生成');
  return row;
}
export function previewFingerprint(db: Db) {
  ensureExtensions(db);
  return hash(
    JSON.stringify({
      extensions: extensionsFingerprint(db),
      settings: (
        db.prepare('SELECT value FROM settings WHERE id=1').get() as {
          value: string;
        }
      ).value,
      contents: db
        .prepare(
          'SELECT id,selected_revision FROM contents WHERE selected_revision IS NOT NULL AND withdrawn=0 ORDER BY id',
        )
        .all(),
      redirects: db
        .prepare('SELECT path,destination FROM redirects ORDER BY path')
        .all(),
    }),
  );
}
function containsWithdrawn(db: Db, bundle: ContentBundle): boolean {
  for (const content of bundle.contents) {
    const row = db
      .prepare('SELECT withdrawn FROM contents WHERE id=?')
      .get(content.id) as { withdrawn: number } | undefined;
    if (!row || row.withdrawn) return true;
    for (const comment of content.snapshot.comments) {
      const current = db
        .prepare('SELECT status FROM comments WHERE id=?')
        .get(comment.id) as { status: string } | undefined;
      if (!current || current.status !== 'approved') return true;
    }
  }
  return false;
}
function isStale(db: Db, row: PreviewRow, bundle: ContentBundle): boolean {
  const state = db
    .prepare(
      'SELECT selected_digest,selection_revision FROM theme_state WHERE id=1',
    )
    .get() as { selected_digest: string; selection_revision: number };
  const config = installedTheme(db, row.package_digest);
  return (
    !config.enabled ||
    state.selected_digest !== row.package_digest ||
    state.selection_revision !== row.selection_revision ||
    config.config.revision !== row.config_revision ||
    previewFingerprint(db) !== row.base_fingerprint ||
    bundle.theme?.runtimeDigest !== runtimeDigest() ||
    containsWithdrawn(db, bundle)
  );
}
export function getThemePreview(db: Db, id: string): ThemePreview {
  const row = rowOf(db, id),
    bundle = JSON.parse(row.bundle) as ContentBundle;
  const expired = row.expires_at <= now();
  return {
    id: row.id,
    state: expired ? 'expired' : row.state,
    createdAt: row.created_at,
    expiresAt: row.expires_at,
    theme: bundle.theme!,
    stale: isStale(db, row, bundle),
    contentCount: bundle.contents.length,
    ...(row.error ? { error: row.error } : {}),
    ...(row.published_release_id
      ? { publishedReleaseId: row.published_release_id }
      : {}),
  };
}
export function createThemePreview(
  db: Db,
  input: {
    packageDigest: string;
    configRevision: number;
    selectionRevision: number;
    selections?: ContentSelection[];
  },
  adminOrigin?: string,
): ThemePreview {
  if (!previewOrigin('example', adminOrigin))
    fail(
      503,
      'PREVIEW_UNCONFIGURED',
      '网站预览尚未配置，请为预览设置独立域名后重试',
    );
  return db.transaction(() => {
    ensureThemes(db);
    const state = db
      .prepare(
        'SELECT selected_digest,selection_revision FROM theme_state WHERE id=1',
      )
      .get() as { selected_digest: string; selection_revision: number };
    if (
      state.selection_revision !== input.selectionRevision ||
      state.selected_digest !== input.packageDigest
    )
      fail(409, 'THEME_SELECTION_CONFLICT', '主题选择已改变，请重新读取后预览');
    const theme = freezeTheme(db, input.packageDigest, input.configRevision);
    const id = uid(),
      stamp = now(),
      expiresAt = new Date(Date.now() + 2 * 3600_000).toISOString();
    const bundle = makeContentBundle(db, input.selections || [], theme, {
      releaseId: `preview-${id}`,
      generation: 0,
      generatedAt: stamp,
    });
    bundle.preview = true;
    db.prepare(
      'INSERT INTO theme_previews(id,bundle,base_fingerprint,selection_revision,package_digest,config_revision,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?)',
    ).run(
      id,
      JSON.stringify(bundle),
      previewFingerprint(db),
      input.selectionRevision,
      theme.packageDigest,
      theme.configRevision,
      stamp,
      expiresAt,
    );
    audit(db, 'theme.preview', id);
    return getThemePreview(db, id);
  })();
}
export async function runThemePreviewJob(
  db: Db,
  options: {
    build?: typeof buildRelease;
    dataDir?: string;
    owns?: () => boolean;
  } = {},
) {
  ensureExtensions(db);
  db.prepare(
    "UPDATE theme_previews SET state='expired' WHERE expires_at<=? AND state IN ('queued','building','ready')",
  ).run(now());
  const row = db
    .prepare(
      "SELECT * FROM theme_previews WHERE state='queued' ORDER BY created_at LIMIT 1",
    )
    .get() as PreviewRow | undefined;
  if (!row) return false;
  db.prepare(
    "UPDATE theme_previews SET state='building',error=NULL WHERE id=?",
  ).run(row.id);
  try {
    const bundle = JSON.parse(row.bundle) as ContentBundle;
    const artifact = await (options.build || buildRelease)(
      bundle,
      join(resolve(options.dataDir || dataRoot(db)), 'previews', row.id),
      { assetRoot: assetRoot(db, options.dataDir) },
    );
    if (options.owns && !options.owns()) return true;
    if (
      rowOf(db, row.id).state === 'expired' ||
      containsWithdrawn(db, bundle)
    ) {
      db.prepare(
        "UPDATE theme_previews SET state='expired',error='预览内容已撤回，请重新生成' WHERE id=?",
      ).run(row.id);
    } else if (row.expires_at <= now()) {
      db.prepare("UPDATE theme_previews SET state='expired' WHERE id=?").run(
        row.id,
      );
    } else {
      db.prepare(
        "UPDATE theme_previews SET state='ready',artifact_dir=? WHERE id=?",
      ).run(artifact.directory, row.id);
    }
  } catch (error) {
    if (!options.owns || options.owns()) {
      const message =
        error instanceof DeploymentError
          ? error.message
          : '预览构建未完成，请检查主题后重新生成';
      db.prepare(
        "UPDATE theme_previews SET state='failed',error=? WHERE id=?",
      ).run(message, row.id);
    }
  }
  return true;
}
export function publishThemePreview(db: Db, id: string, targets: string[]) {
  return db.transaction(() => {
    const row = rowOf(db, id);
    if (row.published_release_id) {
      const release = db
        .prepare('SELECT id,generation,targets FROM releases WHERE id=?')
        .get(row.published_release_id) as {
        id: string;
        generation: number;
        targets: string;
      };
      if (
        JSON.stringify([...targets].sort()) !==
        JSON.stringify((JSON.parse(release.targets) as string[]).sort())
      )
        fail(
          409,
          'THEME_PREVIEW_ALREADY_PUBLISHED',
          '此预览已用于发布，若需修改发布目标请重新预览',
        );
      return { releaseId: release.id, generation: release.generation };
    }
    if (row.expires_at <= now())
      fail(409, 'THEME_PREVIEW_EXPIRED', '预览已过期，请重新生成');
    if (row.state !== 'ready' || !row.artifact_dir)
      fail(409, 'THEME_PREVIEW_NOT_READY', '请等待预览成功后再发布');
    const frozen = JSON.parse(row.bundle) as ContentBundle;
    if (isStale(db, row, frozen))
      fail(409, 'THEME_PREVIEW_STALE', '内容或外观已改变，请重新预览后发布');
    // Revalidate immutable package and options before assigning the new release generation.
    const theme = freezeTheme(db, row.package_digest, row.config_revision);
    if (JSON.stringify(theme) !== JSON.stringify(frozen.theme))
      fail(409, 'THEME_PREVIEW_STALE', '主题构建环境已改变，请重新预览');
    const { preview: _preview, ...source } = frozen;
    const bundle: ContentBundle = { ...source, ...releaseIdentity(db) };
    const result = persistRelease(db, bundle, targets);
    db.prepare('UPDATE theme_state SET published_snapshot=? WHERE id=1').run(
      JSON.stringify(bundle.theme),
    );
    db.prepare(
      'UPDATE theme_previews SET published_release_id=? WHERE id=?',
    ).run(result.releaseId, id);
    // Keep snapshot_dirty: comments arriving after preview still need a later public snapshot refresh.
    audit(db, 'theme.publish', result.releaseId);
    return result;
  })();
}
export function previewAccess(db: Db, id: string, adminOrigin?: string) {
  const row = rowOf(db, id),
    origin = previewOrigin(id, adminOrigin);
  if (!origin) fail(503, 'PREVIEW_UNCONFIGURED', '请先配置独立的网站预览域名');
  if (row.state !== 'ready' || !row.artifact_dir || row.expires_at <= now())
    fail(409, 'THEME_PREVIEW_NOT_READY', '预览尚未可用或已过期，请重新生成');
  if (containsWithdrawn(db, JSON.parse(row.bundle)))
    fail(409, 'THEME_PREVIEW_STALE', '预览包含已撤回内容，请重新生成');
  const ticket = randomBytes(32).toString('base64url'),
    expiresAt = new Date(Date.now() + 60_000).toISOString();
  db.prepare('INSERT INTO theme_preview_tickets VALUES(?,?,?)').run(
    hash(ticket),
    id,
    expiresAt,
  );
  return {
    url: `${origin}/__preview/enter?ticket=${encodeURIComponent(ticket)}`,
    expiresAt,
  };
}
export function exchangePreviewTicket(db: Db, ticket: string, origin: string) {
  return db.transaction(() => {
    const record = db
      .prepare(
        'SELECT preview_id,expires_at FROM theme_preview_tickets WHERE token_hash=?',
      )
      .get(hash(ticket)) as
      { preview_id: string; expires_at: string } | undefined;
    if (
      !record ||
      record.expires_at <= now() ||
      previewOrigin(record.preview_id) !== origin
    )
      fail(401, 'PREVIEW_ACCESS_EXPIRED', '预览入口已过期，请从工作台重新打开');
    const row = rowOf(db, record.preview_id);
    if (row.state !== 'ready' || row.expires_at <= now())
      fail(401, 'PREVIEW_ACCESS_EXPIRED', '预览已结束，请重新生成');
    db.prepare('DELETE FROM theme_preview_tickets WHERE token_hash=?').run(
      hash(ticket),
    );
    const token = randomBytes(32).toString('base64url');
    const expiresAt = new Date(
      Math.min(Date.now() + 15 * 60_000, Date.parse(row.expires_at)),
    ).toISOString();
    db.prepare('INSERT INTO theme_preview_sessions VALUES(?,?,?)').run(
      hash(token),
      row.id,
      expiresAt,
    );
    return { token, expiresAt };
  })();
}
export function authenticatedPreview(
  db: Db,
  token: string | undefined,
  origin: string,
) {
  if (!token || token.length > 100) return null;
  const session = db
    .prepare(
      'SELECT preview_id,expires_at FROM theme_preview_sessions WHERE token_hash=?',
    )
    .get(hash(token)) as { preview_id: string; expires_at: string } | undefined;
  if (
    !session ||
    session.expires_at <= now() ||
    previewOrigin(session.preview_id) !== origin
  )
    return null;
  const row = rowOf(db, session.preview_id);
  if (
    row.state !== 'ready' ||
    row.expires_at <= now() ||
    !row.artifact_dir ||
    containsWithdrawn(db, JSON.parse(row.bundle))
  )
    return null;
  return { id: row.id, directory: row.artifact_dir };
}

import { dirname, resolve } from 'node:path';
import { readFileSync } from 'node:fs';
import {
  THEME_API_VERSION,
  ThemeDigestSchema,
  ThemeSnapshotSchema,
  type ThemePackage,
  type ThemeSnapshot,
  type ThemeOptions,
  type InstalledTheme,
  type ThemeState,
  type ContentBundle,
  type PublishedExtensions,
} from '@sedge/contracts';
import {
  ensureBuiltinThemes,
  readThemePackage,
  installThemeArchive,
  validateThemeOptions,
  runtimeDigest,
} from '@sedge/theme-tools';
import { type Db, now, audit } from './db.ts';
import { fail } from './errors.ts';

export const dataRoot = (db: Db) =>
  resolve(
    process.env.SEDGE_DATA_DIR ||
      (db.name && db.name !== ':memory:'
        ? dirname(resolve(db.name))
        : '.local/data'),
  );
export const themeRoot = (db: Db) => resolve(dataRoot(db), 'themes');
type ThemeRow = {
  package_digest: string;
  manifest: string;
  settings_schema: string;
  installed_at: string;
  builtin: number;
  enabled: number;
};
type ThemeStateRow = {
  selected_digest: string;
  selection_revision: number;
  published_snapshot: string | null;
};

function register(
  db: Db,
  pkg: ThemePackage,
  builtin: boolean,
  trustedBy: string,
) {
  const conflict = db
    .prepare('SELECT package_digest FROM themes WHERE theme_id=? AND version=?')
    .get(pkg.manifest.id, pkg.manifest.version) as
    { package_digest: string } | undefined;
  if (conflict && conflict.package_digest !== pkg.packageDigest)
    fail(
      409,
      'THEME_VERSION_CONFLICT',
      '这个主题版本已安装了不同内容，请使用新的版本号',
    );
  db.prepare(
    'INSERT OR IGNORE INTO themes(package_digest,theme_id,version,manifest,settings_schema,installed_at,builtin,trusted_by) VALUES(?,?,?,?,?,?,?,?)',
  ).run(
    pkg.packageDigest,
    pkg.manifest.id,
    pkg.manifest.version,
    JSON.stringify(pkg.manifest),
    JSON.stringify(pkg.settingsSchema),
    now(),
    Number(builtin),
    trustedBy,
  );
  if (
    !db
      .prepare(
        'SELECT revision FROM theme_configs WHERE package_digest=? LIMIT 1',
      )
      .get(pkg.packageDigest)
  ) {
    const options = validateThemeOptions(pkg.settingsSchema, {});
    if (
      builtin &&
      pkg.manifest.id === 'sedge.paper' &&
      'accent' in pkg.settingsSchema.properties
    ) {
      const legacy = JSON.parse(
        (
          db.prepare('SELECT value FROM settings WHERE id=1').get() as {
            value: string;
          }
        ).value,
      );
      if (legacy.accent) options.accent = legacy.accent;
    }
    db.prepare('INSERT INTO theme_configs VALUES(?,1,?,?)').run(
      pkg.packageDigest,
      JSON.stringify(validateThemeOptions(pkg.settingsSchema, options)),
      now(),
    );
  }
}
const refreshedBuiltinDbs = new WeakSet<Db>();
export function ensureThemes(db: Db) {
  const current = db
    .prepare('SELECT published_snapshot FROM theme_state WHERE id=1')
    .get() as { published_snapshot: string | null } | undefined;
  if (current) {
    if (!refreshedBuiltinDbs.has(db)) {
      const packages = ensureBuiltinThemes(themeRoot(db));
      db.transaction(() => {
        for (const pkg of packages) register(db, pkg, true, 'bundled');
      })();
      refreshedBuiltinDbs.add(db);
    }
    if (!current.published_snapshot) setInitialPublishingTheme(db);
    return;
  }
  const legacyCollision = db
    .prepare(
      "SELECT c.id FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.selected_revision WHERE c.withdrawn=0 AND (json_extract(r.value,'$.path')='/_themes' OR json_extract(r.value,'$.path') GLOB '/_themes/*') UNION SELECT path FROM redirects WHERE path='/_themes' OR path GLOB '/_themes/*' LIMIT 1",
    )
    .get();
  if (legacyCollision)
    fail(
      409,
      'THEME_ROUTE_CONFLICT',
      '已有公开内容使用了主题资源地址 /_themes，请先处理地址冲突再启用主题系统',
    );
  const packages = ensureBuiltinThemes(themeRoot(db));
  const paper = packages.find((p) => p.manifest.id === 'sedge.paper');
  if (!paper)
    fail(503, 'BUILTIN_THEME_MISSING', '内置主题缺失，请恢复安装文件');
  db.transaction(() => {
    for (const pkg of packages) register(db, pkg, true, 'bundled');
    db.prepare(
      'INSERT OR IGNORE INTO theme_state(id,selected_digest) VALUES(1,?)',
    ).run(paper.packageDigest);
    setInitialPublishingTheme(db);
  })();
  refreshedBuiltinDbs.add(db);
}
function setInitialPublishingTheme(db: Db) {
  const paper = db
    .prepare(
      "SELECT package_digest FROM themes WHERE theme_id='sedge.paper' AND builtin=1 ORDER BY installed_at LIMIT 1",
    )
    .get() as { package_digest: string };
  const pkg = readThemePackage(paper.package_digest, themeRoot(db));
  const initial = db
    .prepare(
      'SELECT revision,options FROM theme_configs WHERE package_digest=? ORDER BY revision LIMIT 1',
    )
    .get(paper.package_digest) as { revision: number; options: string };
  const baseline = ThemeSnapshotSchema.parse({
    id: pkg.manifest.id,
    version: pkg.manifest.version,
    packageDigest: pkg.packageDigest,
    themeApiVersion: THEME_API_VERSION,
    settingsSchemaVersion: pkg.manifest.settingsSchemaVersion,
    configRevision: initial.revision,
    options: validateThemeOptions(
      pkg.settingsSchema,
      JSON.parse(initial.options),
    ),
    runtimeDigest: runtimeDigest(),
  });
  db.prepare(
    'UPDATE theme_state SET published_snapshot=? WHERE id=1 AND published_snapshot IS NULL',
  ).run(JSON.stringify(baseline));
}
function stateRow(db: Db): ThemeStateRow {
  ensureThemes(db);
  return db
    .prepare('SELECT * FROM theme_state WHERE id=1')
    .get() as ThemeStateRow;
}
export function installedTheme(db: Db, digest: string): InstalledTheme {
  ThemeDigestSchema.parse(digest);
  const row = db
    .prepare('SELECT * FROM themes WHERE package_digest=?')
    .get(digest) as ThemeRow | undefined;
  if (!row) fail(404, 'THEME_NOT_FOUND', '主题不存在，请重新选择');
  const config = db
    .prepare(
      'SELECT revision,options FROM theme_configs WHERE package_digest=? ORDER BY revision DESC LIMIT 1',
    )
    .get(digest) as { revision: number; options: string };
  const manifest = JSON.parse(row.manifest);
  return {
    packageDigest: digest,
    manifest,
    settingsSchema: JSON.parse(row.settings_schema),
    installedAt: row.installed_at,
    builtin: !!row.builtin,
    enabled: !!row.enabled,
    config: { revision: config.revision, options: JSON.parse(config.options) },
    ...(manifest.screenshot
      ? { screenshotUrl: `/api/admin/themes/${digest}/screenshot` }
      : {}),
  };
}
export function freezeTheme(
  db: Db,
  digest: string,
  revision?: number,
): ThemeSnapshot {
  const theme = installedTheme(db, digest);
  if (!theme.enabled)
    fail(409, 'THEME_DISABLED', '这个主题已卸载，请重新安装后使用');
  const pkg = readThemePackage(digest, themeRoot(db));
  if (revision !== undefined && revision !== theme.config.revision)
    fail(
      409,
      'THEME_CONFIG_CONFLICT',
      '主题配置已在其他窗口修改，请读取最新配置后重试',
    );
  return ThemeSnapshotSchema.parse({
    id: pkg.manifest.id,
    version: pkg.manifest.version,
    packageDigest: digest,
    themeApiVersion: THEME_API_VERSION,
    settingsSchemaVersion: pkg.manifest.settingsSchemaVersion,
    configRevision: theme.config.revision,
    options: validateThemeOptions(pkg.settingsSchema, theme.config.options),
    runtimeDigest: runtimeDigest(),
  });
}
/** New releases use an explicitly previewed runtime; saved releases keep their original runtime. */
export function assertPublishingCompatibility(
  db: Db,
  theme: ThemeSnapshot,
  extensions?: PublishedExtensions,
) {
  if (theme.runtimeDigest !== runtimeDigest())
    fail(
      409,
      'THEME_RUNTIME_UPGRADE_REQUIRED',
      '构建环境已升级，请在外观中重新生成预览并发布，再发布内容',
    );
  const pkg = readThemePackage(theme.packageDigest, themeRoot(db));
  const required =
    extensions?.capabilities.filter((value) =>
      value.startsWith('collection:'),
    ) || [];
  if (
    required.some(
      (capability) => !pkg.manifest.capabilities?.includes(capability),
    )
  )
    fail(
      409,
      'THEME_CAPABILITY_REQUIRED',
      '当前主题不支持已启用的内容集合，请选择新版主题并预览后发布',
    );
}
export function publishingTheme(db: Db): ThemeSnapshot {
  const state = stateRow(db);
  if (state.published_snapshot) {
    const snapshot = ThemeSnapshotSchema.parse(
      JSON.parse(state.published_snapshot),
    );
    // Only resolve the frozen package. Saved appearance drafts must not leak into content publishing.
    const pkg = readThemePackage(snapshot.packageDigest, themeRoot(db));
    validateThemeOptions(pkg.settingsSchema, snapshot.options);
    return snapshot;
  }
  const paper = db
    .prepare(
      "SELECT package_digest FROM themes WHERE theme_id='sedge.paper' AND builtin=1 ORDER BY installed_at LIMIT 1",
    )
    .get() as { package_digest: string };
  const snapshot = freezeTheme(db, paper.package_digest);
  db.prepare('UPDATE theme_state SET published_snapshot=? WHERE id=1').run(
    JSON.stringify(snapshot),
  );
  return snapshot;
}
export function previewOrigin(
  id = 'example',
  adminOrigin?: string,
): string | null {
  const pattern = process.env.SEDGE_PREVIEW_ORIGIN;
  if (!pattern || !pattern.includes('{id}') || !/^[a-z0-9-]{1,100}$/.test(id))
    return null;
  try {
    const url = new URL(pattern.replace('{id}', id));
    const admin = new URL(
      adminOrigin || process.env.SEDGE_ADMIN_ORIGIN || 'http://localhost:3000',
    );
    const patternHost = new URL(pattern.replace('{id}', 'example')).hostname;
    if (
      !['http:', 'https:'].includes(url.protocol) ||
      url.username ||
      url.password ||
      url.pathname !== '/' ||
      url.search ||
      url.hash ||
      !patternHost.startsWith('example.') ||
      url.hostname === admin.hostname
    )
      return null;
    // HTTP is allowed only for local development; production preview cookies require HTTPS.
    if (url.protocol === 'http:' && !url.hostname.endsWith('.localhost'))
      return null;
    return url.origin;
  } catch {
    return null;
  }
}
export function isThemePreviewOrigin(origin: string): boolean {
  try {
    const url = new URL(origin),
      id = url.hostname.split('.')[0];
    return previewOrigin(id) === url.origin;
  } catch {
    return false;
  }
}
export function getThemeState(db: Db, adminOrigin?: string): ThemeState {
  const state = stateRow(db);
  const themes = (
    db
      .prepare(
        'SELECT package_digest FROM themes ORDER BY builtin DESC,installed_at,theme_id,version',
      )
      .all() as { package_digest: string }[]
  ).map((r) => installedTheme(db, r.package_digest));
  const current = (
    db
      .prepare(
        "SELECT d.target,d.release_id,d.state,r.bundle FROM deployments d JOIN releases r ON r.id=d.release_id WHERE d.state='succeeded' AND d.generation=(SELECT max(d2.generation) FROM deployments d2 WHERE d2.target=d.target AND d2.state='succeeded') ORDER BY d.target",
      )
      .all() as {
      target: string;
      release_id: string;
      state: string;
      bundle: string;
    }[]
  ).map((r) => ({
    target: r.target,
    releaseId: r.release_id,
    state: r.state,
    theme: (JSON.parse(r.bundle) as ContentBundle).theme || null,
  }));
  const history = (
    db
      .prepare(
        'SELECT id,created_at,bundle FROM releases ORDER BY generation DESC LIMIT 100',
      )
      .all() as { id: string; created_at: string; bundle: string }[]
  ).flatMap((r) => {
    const theme = (JSON.parse(r.bundle) as ContentBundle).theme;
    return theme ? [{ releaseId: r.id, createdAt: r.created_at, theme }] : [];
  });
  return {
    themes,
    selectedDigest: state.selected_digest,
    selectionRevision: state.selection_revision,
    current,
    history,
    previewAvailable: !!previewOrigin('example', adminOrigin),
  };
}
export function selectTheme(
  db: Db,
  digest: string,
  baseRevision: number,
): ThemeState {
  return db.transaction(() => {
    const state = stateRow(db);
    if (state.selection_revision !== baseRevision)
      fail(
        409,
        'THEME_SELECTION_CONFLICT',
        '外观选择已在其他窗口改变，请重新读取后选择',
      );
    freezeTheme(db, digest);
    db.prepare(
      'UPDATE theme_state SET selected_digest=?,selection_revision=selection_revision+1 WHERE id=1',
    ).run(digest);
    audit(db, 'theme.select', digest);
    return getThemeState(db);
  })();
}
export function saveThemeConfig(
  db: Db,
  digest: string,
  baseRevision: number,
  input: unknown,
): InstalledTheme {
  return db.transaction(() => {
    const theme = installedTheme(db, digest);
    if (!theme.enabled)
      fail(409, 'THEME_DISABLED', '这个主题已卸载，请重新安装后使用');
    if (theme.config.revision !== baseRevision)
      fail(
        409,
        'THEME_CONFIG_CONFLICT',
        '主题配置已在其他窗口修改，请读取最新配置后合并',
      );
    const options = validateThemeOptions(theme.settingsSchema, input);
    db.prepare('INSERT INTO theme_configs VALUES(?,?,?,?)').run(
      digest,
      baseRevision + 1,
      JSON.stringify(options),
      now(),
    );
    audit(db, 'theme.configure', digest);
    return installedTheme(db, digest);
  })();
}
export async function installTheme(
  db: Db,
  bytes: Uint8Array,
  trustedBy: string,
): Promise<InstalledTheme> {
  ensureThemes(db);
  const pkg = await installThemeArchive(bytes, themeRoot(db));
  return db.transaction(() => {
    register(db, pkg, false, trustedBy);
    db.prepare(
      'UPDATE themes SET enabled=1,trusted_by=? WHERE package_digest=?',
    ).run(trustedBy, pkg.packageDigest);
    audit(db, 'theme.install', pkg.packageDigest);
    return installedTheme(db, pkg.packageDigest);
  })();
}
export function copyThemeConfig(
  db: Db,
  digest: string,
  fromDigest: string,
  baseRevision: number,
) {
  return db.transaction(() => {
    const from = installedTheme(db, fromDigest),
      to = installedTheme(db, digest);
    const options = validateThemeOptions(to.settingsSchema, {}),
      resetFields: string[] = [];
    for (const key of Object.keys(to.settingsSchema.properties)) {
      if (!(key in from.config.options)) {
        resetFields.push(key);
        continue;
      }
      try {
        options[key] = validateThemeOptions(to.settingsSchema, {
          ...options,
          [key]: from.config.options[key],
        })[key];
      } catch {
        resetFields.push(key);
      }
    }
    for (const key of Object.keys(from.config.options))
      if (!(key in options)) resetFields.push(key);
    return {
      theme: saveThemeConfig(db, digest, baseRevision, options),
      resetFields,
    };
  })();
}
export function disableTheme(db: Db, digest: string) {
  return db.transaction(() => {
    const state = stateRow(db);
    installedTheme(db, digest);
    if (digest === state.selected_digest)
      fail(409, 'THEME_SELECTED', '请先选择另一个主题，再卸载此主题');
    db.prepare('UPDATE themes SET enabled=0 WHERE package_digest=?').run(
      digest,
    );
    // Immutable files/config revisions remain available to releases, backups and in-flight jobs.
    audit(db, 'theme.disable', digest);
    return { disabled: true };
  })();
}
export function restoreTheme(
  db: Db,
  releaseId: string,
  baseRevision: number,
): ThemeState {
  return db.transaction(() => {
    const state = stateRow(db);
    if (state.selection_revision !== baseRevision)
      fail(
        409,
        'THEME_SELECTION_CONFLICT',
        '外观选择已在其他窗口改变，请重新读取后恢复',
      );
    const row = db
      .prepare('SELECT bundle FROM releases WHERE id=?')
      .get(releaseId) as { bundle: string } | undefined;
    if (!row) fail(404, 'NOT_FOUND', '发布记录不存在');
    const snapshot = (JSON.parse(row.bundle) as ContentBundle).theme;
    if (!snapshot)
      fail(
        409,
        'LEGACY_THEME_UNAVAILABLE',
        '此历史发布未记录主题包，请手动选择内置主题',
      );
    readThemePackage(snapshot.packageDigest, themeRoot(db));
    const theme = installedTheme(db, snapshot.packageDigest);
    db.prepare('UPDATE themes SET enabled=1 WHERE package_digest=?').run(
      snapshot.packageDigest,
    );
    saveThemeConfig(
      db,
      snapshot.packageDigest,
      theme.config.revision,
      snapshot.options,
    );
    db.prepare(
      'UPDATE theme_state SET selected_digest=?,selection_revision=selection_revision+1 WHERE id=1',
    ).run(snapshot.packageDigest);
    audit(db, 'theme.restore-draft', releaseId);
    return getThemeState(db);
  })();
}
export function themeScreenshot(
  db: Db,
  digest: string,
): { bytes: Buffer; type: string } {
  installedTheme(db, digest);
  const pkg = readThemePackage(ThemeDigestSchema.parse(digest), themeRoot(db));
  if (!pkg.manifest.screenshot) fail(404, 'NOT_FOUND', '主题未提供截图');
  const bytes = readFileSync(resolve(pkg.directory, pkg.manifest.screenshot));
  // The archive validator also checks this; never serve SVG/HTML in the admin origin.
  const png = bytes
    .subarray(0, 8)
    .equals(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]));
  const jpeg = bytes[0] === 255 && bytes[1] === 216 && bytes[2] === 255;
  const webp =
    bytes.length >= 30 &&
    bytes.toString('ascii', 0, 4) === 'RIFF' &&
    bytes.toString('ascii', 8, 12) === 'WEBP';
  if (!png && !jpeg && !webp)
    fail(
      400,
      'THEME_SCREENSHOT_INVALID',
      '主题截图必须是 PNG、JPEG 或 WebP 图片',
    );
  return {
    bytes,
    type: png ? 'image/png' : jpeg ? 'image/jpeg' : 'image/webp',
  };
}

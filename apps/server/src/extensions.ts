import {
  PluginIdSchema,
  PublishedExtensionsSchema,
  PluginSettingsSchema,
  type PluginId,
  type PluginSettings,
  type PluginState,
  type ContentInput,
  type PublishedExtensions,
} from '@sedge/contracts';
import { z } from 'zod';
import { type Db, now, audit } from './db.ts';
import { fail } from './errors.ts';

export const pluginRegistry: Record<
  PluginId,
  { name: string; description: string; version: string; capabilities: string[] }
> = {
  links: {
    name: '友链',
    description: '整理朋友的网站并发布友链目录',
    version: '1.0.0',
    capabilities: ['content:link', 'collection:links'],
  },
  moments: {
    name: '瞬间',
    description: '记录短篇动态',
    version: '1.0.0',
    capabilities: ['content:moment', 'collection:moments'],
  },
  photos: {
    name: '相册',
    description: '整理照片与相册',
    version: '1.0.0',
    capabilities: ['content:album', 'collection:photos'],
  },
  feeds: {
    name: '订阅源',
    description: '收集朋友网站的公开更新',
    version: '1.0.0',
    capabilities: ['collection:feeds', 'task:feed.refresh'],
  },
  ai: {
    name: '文章摘要',
    description: '基于选定修订生成摘要草稿',
    version: '1.0.0',
    capabilities: ['task:ai.summarize'],
  },
  mail: {
    name: '邮件订阅',
    description: '确认订阅后接收新文章通知',
    version: '1.0.0',
    capabilities: ['subscription', 'task:mail.send'],
  },
  music: {
    name: '音乐',
    description: '配置读者可以主动播放的曲目',
    version: '1.0.0',
    capabilities: ['music'],
  },
};
export function ensureExtensions(db: Db) {
  for (const [id, entry] of Object.entries(pluginRegistry)) {
    db.prepare(
      'INSERT OR IGNORE INTO plugins(id,version,enabled,revision,settings,updated_at) VALUES(?,?,0,1,?,?)',
    ).run(
      id,
      entry.version,
      JSON.stringify(PluginSettingsSchema.parse({})),
      now(),
    );
    const row = db
      .prepare(
        'SELECT version,revision,settings,enabled FROM plugins WHERE id=?',
      )
      .get(id) as any;
    // Registry upgrades use schema-validated data, never uploaded migration code.
    if (row.version !== entry.version) {
      const parts = (v: string) => v.split('.').map(Number);
      const previous = parts(row.version),
        next = parts(entry.version);
      const direction = previous.findIndex(
        (value: number, index: number) => value !== next[index],
      );
      if (
        previous.length !== 3 ||
        previous.some((value: number) => !Number.isInteger(value)) ||
        direction < 0 ||
        previous[direction] > next[direction]
      )
        fail(
          503,
          'PLUGIN_VERSION_UNSUPPORTED',
          '扩展数据版本较新，请恢复对应核心版本',
        );
      db.transaction(() => {
        db.prepare(
          'INSERT OR IGNORE INTO plugin_revisions VALUES(?,?,?,?,?,?)',
        ).run(id, row.revision, row.version, row.enabled, row.settings, now());
        db.prepare(
          'UPDATE plugins SET version=?,revision=revision+1,settings=?,updated_at=? WHERE id=?',
        ).run(
          entry.version,
          JSON.stringify(PluginSettingsSchema.parse(JSON.parse(row.settings))),
          now(),
          id,
        );
        invalidateExtensionPreviews(db);
      })();
    }
  }
}
export function configuredPlugin(
  id: PluginId,
  settings: PluginSettings,
): boolean {
  if (id === 'ai')
    return !!(
      process.env.SEDGE_AI_API_KEY &&
      settings.endpoint &&
      settings.model
    );
  if (id === 'mail')
    return !!(
      process.env.SEDGE_SMTP_HOST &&
      process.env.SEDGE_SMTP_PORT &&
      settings.from &&
      (!process.env.SEDGE_SMTP_USER || process.env.SEDGE_SMTP_PASSWORD)
    );
  return true;
}
export function assertSecureAiEndpoint(endpoint: string) {
  if (new URL(endpoint).protocol !== 'https:')
    fail(
      400,
      'AI_HTTPS_REQUIRED',
      '摘要服务地址必须使用 HTTPS，以保护凭据和文章内容',
    );
}
export function listPlugins(db: Db): PluginState[] {
  ensureExtensions(db);
  return (db.prepare('SELECT * FROM plugins ORDER BY id').all() as any[]).map(
    (row) => ({
      id: row.id,
      ...pluginRegistry[row.id as PluginId],
      version: row.version,
      enabled: !!row.enabled,
      revision: row.revision,
      settings: PluginSettingsSchema.parse(JSON.parse(row.settings)),
      configured: configuredPlugin(row.id, JSON.parse(row.settings)),
    }),
  );
}
export function pluginState(db: Db, id: PluginId) {
  return listPlugins(db).find((p) => p.id === id)!;
}
export function requirePlugin(db: Db, id: PluginId, configured = false) {
  const state = pluginState(db, id);
  if (!state.enabled)
    fail(409, 'PLUGIN_DISABLED', '请先在扩展功能中启用此功能');
  if (configured && !state.configured)
    fail(503, 'PLUGIN_UNCONFIGURED', '请先完成此功能的服务配置');
  return state;
}
export function invalidateExtensionPreviews(db: Db) {
  db.prepare(
    "UPDATE theme_previews SET state='expired',expires_at=?,error='扩展内容或配置已改变，请重新预览' WHERE state IN ('queued','building','ready')",
  ).run(now());
  db.prepare('DELETE FROM theme_preview_tickets').run();
  db.prepare('DELETE FROM theme_preview_sessions').run();
}
export function updatePlugin(
  db: Db,
  idInput: string,
  raw: unknown,
): PluginState {
  const id = PluginIdSchema.parse(idInput),
    input = z
      .object({
        baseRevision: z.number().int().positive(),
        enabled: z.boolean(),
        settings: PluginSettingsSchema,
      })
      .parse(raw);
  return db.transaction(() => {
    const before = pluginState(db, id);
    if (before.revision !== input.baseRevision)
      fail(409, 'REVISION_CONFLICT', '配置已改变，请重新读取后保存');
    if (id === 'ai' && input.settings.endpoint)
      assertSecureAiEndpoint(input.settings.endpoint);
    if (
      id === 'mail' &&
      input.settings.from &&
      !z.email().safeParse(input.settings.from).success
    )
      fail(400, 'INVALID_FROM', '请输入有效的发件邮箱');
    db.prepare(
      'INSERT OR IGNORE INTO plugin_revisions VALUES(?,?,?,?,?,?)',
    ).run(
      id,
      before.revision,
      before.version,
      Number(before.enabled),
      JSON.stringify(before.settings),
      now(),
    );
    db.prepare(
      'UPDATE plugins SET enabled=?,revision=revision+1,settings=?,updated_at=? WHERE id=?',
    ).run(Number(input.enabled), JSON.stringify(input.settings), now(), id);
    if (!input.enabled)
      db.prepare(
        "UPDATE extension_jobs SET state='failed',error='功能已停用',lease_owner=NULL,lease_until=NULL WHERE plugin_id=? AND state='queued'",
      ).run(id);
    if (id === 'mail' && input.enabled && !before.enabled) {
      const published = db
        .prepare(
          "SELECT r.id,r.bundle FROM releases r WHERE r.revoked=0 AND EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state='succeeded') AND NOT EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state!='succeeded')",
        )
        .all() as { id: string; bundle: string }[];
      for (const release of published) {
        db.prepare(
          'INSERT OR IGNORE INTO mail_release_receipts VALUES(?,?)',
        ).run(release.id, now());
        for (const content of JSON.parse(release.bundle).contents)
          if (content.kind === 'post')
            db.prepare(
              'INSERT OR IGNORE INTO mail_notified_contents VALUES(?,?,?)',
            ).run(content.id, release.id, now());
      }
    }
    invalidateExtensionPreviews(db);
    audit(db, 'plugin.update', id);
    return pluginState(db, id);
  })();
}
export const contentPlugin = (kind: string): PluginId | undefined =>
  ({ link: 'links', moment: 'moments', album: 'photos' })[kind] as
    PluginId | undefined;
export const templatePlugin = (template?: string): PluginId | undefined =>
  ({ links: 'links', moments: 'moments', photos: 'photos', feeds: 'feeds' })[
    template || ''
  ] as PluginId | undefined;
export function contentEnabled(db: Db, content: ContentInput): boolean {
  const id =
    contentPlugin(content.kind) || templatePlugin(content.features?.template);
  return !id || pluginState(db, id).enabled;
}
export function requireContentPlugin(db: Db, content: ContentInput) {
  const id =
    contentPlugin(content.kind) || templatePlugin(content.features?.template);
  if (id) requirePlugin(db, id);
  if (content.kind === 'link' && !content.features?.link?.url)
    fail(400, 'LINK_REQUIRED', '请填写友链地址');
  if (content.kind === 'album' && !content.features?.photos?.length)
    fail(400, 'PHOTOS_REQUIRED', '请至少添加一张照片');
}
export function freezeExtensions(db: Db): PublishedExtensions {
  const enabled = listPlugins(db).filter((p) => p.enabled);
  return PublishedExtensionsSchema.parse({
    schemaVersion: 1,
    collections: Object.fromEntries(
      enabled
        .filter((p) => ['links', 'moments', 'photos', 'feeds'].includes(p.id))
        .map((p) => [
          p.id,
          { title: p.settings.title, pageSize: p.settings.pageSize },
        ]),
    ),
    plugins: enabled.map((p) => ({
      id: p.id,
      version: p.version,
      revision: p.revision,
    })),
    capabilities: enabled.flatMap((p) => p.capabilities),
    feeds: enabled.some((p) => p.id === 'feeds')
      ? (db
          .prepare(
            'SELECT e.id,e.source_id sourceId,s.title sourceTitle,e.title,e.url,e.excerpt,e.published_at publishedAt FROM feed_entries e JOIN feed_sources s ON s.id=e.source_id WHERE s.enabled=1 ORDER BY e.published_at DESC,e.id LIMIT 1000',
          )
          .all() as any[])
      : [],
    music: enabled.find((p) => p.id === 'music')?.settings.tracks || [],
  });
}
export function extensionsFingerprint(db: Db) {
  return {
    plugins: db
      .prepare('SELECT id,version,revision,enabled FROM plugins ORDER BY id')
      .all(),
    feeds: db
      .prepare(
        'SELECT id,revision,enabled,last_fetched_at FROM feed_sources ORDER BY id',
      )
      .all(),
  };
}
export function resetExtensionsAfterRestore(db: Db) {
  db.transaction(() => {
    db.prepare('DELETE FROM subscription_tokens').run();
    db.prepare(
      "UPDATE extension_jobs SET state=CASE WHEN plugin_id='mail' THEN 'unknown' ELSE 'failed' END,error='从备份恢复，需人工核对后处理',lease_owner=NULL,lease_until=NULL WHERE state IN ('queued','running')",
    ).run();
    // The backup may precede a send on the original database. Treat every restored
    // release as a notification baseline, including releases not yet deployed.
    for (const release of db
      .prepare('SELECT id,bundle FROM releases')
      .all() as { id: string; bundle: string }[]) {
      db.prepare('INSERT OR IGNORE INTO mail_release_receipts VALUES(?,?)').run(
        release.id,
        now(),
      );
      for (const content of JSON.parse(release.bundle).contents)
        if (content.kind === 'post')
          db.prepare(
            'INSERT OR IGNORE INTO mail_notified_contents VALUES(?,?,?)',
          ).run(content.id, release.id, now());
    }
  })();
}

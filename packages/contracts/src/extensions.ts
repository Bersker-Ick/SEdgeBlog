import { MediaUrlSchema } from './storage.ts';
import { z } from 'zod';
import { isPublicHttpUrl } from './urls.ts';

export const ContentKindSchema = z.enum([
  'post',
  'page',
  'link',
  'moment',
  'album',
]);
export const PluginIdSchema = z.enum([
  'links',
  'moments',
  'photos',
  'feeds',
  'ai',
  'mail',
  'music',
]);
export type PluginId = z.infer<typeof PluginIdSchema>;
export const PublicUrlSchema = z
  .string()
  .max(2000)
  .refine(
    (value) => !value || isPublicHttpUrl(value),
    '请输入不含账号密码的 HTTP(S) 地址',
  );
export const AuthorSchema = z.object({
  id: z.string().min(1).max(80),
  name: z.string().min(1).max(100),
  avatar: MediaUrlSchema.or(z.literal('')).default(''),
  bio: z.string().max(500).default(''),
  website: PublicUrlSchema.default(''),
});
export const ContentFeaturesSchema = z.object({
  seo: z
    .object({
      title: z.string().max(240).default(''),
      description: z.string().max(1000).default(''),
      canonical: PublicUrlSchema.default(''),
      noindex: z.boolean().default(false),
    })
    .optional(),
  pinned: z.boolean().default(false),
  authorId: z.string().max(80).default(''),
  locale: z.enum(['zh-CN', 'en']).default('zh-CN'),
  translationKey: z.string().max(100).default(''),
  template: z
    .enum([
      'default',
      'guestbook',
      'links',
      'moments',
      'photos',
      'feeds',
      'safe-link',
    ])
    .default('default'),
  sourceName: z.string().max(200).default(''),
  sourceUrl: PublicUrlSchema.default(''),
  notice: z.string().max(500).default(''),
  thumbnail: z
    .enum(['default', 'left', 'right', 'background', 'none'])
    .default('default'),
  share: z.boolean().default(true),
  donate: z.boolean().default(false),
  summary: z.string().max(2000).default(''),
  link: z
    .object({
      url: PublicUrlSchema.refine(Boolean),
      group: z.string().max(80).default('朋友'),
      logo: MediaUrlSchema.or(z.literal('')).default(''),
    })
    .optional(),
  photos: z
    .array(
      z.object({
        url: MediaUrlSchema,
        alt: z.string().max(300).default(''),
        caption: z.string().max(500).default(''),
      }),
    )
    .max(300)
    .default([]),
});
export type ContentFeatures = z.infer<typeof ContentFeaturesSchema>;
export interface NavigationItem {
  label: string;
  href: string;
  icon?: string;
  newTab?: boolean;
  children?: NavigationItem[];
}
export interface TaxonomyDefinition {
  name: string;
  parent?: string;
  description?: string;
  color?: string;
}
export const PluginSettingsSchema = z
  .object({
    title: z.string().max(100).default(''),
    pageSize: z.number().int().min(5).max(100).default(20),
    intervalMinutes: z.number().int().min(15).max(10080).default(60),
    endpoint: PublicUrlSchema.default(''),
    model: z.string().max(100).default(''),
    from: z.string().max(254).default(''),
    tracks: z
      .array(
        z.object({
          title: z.string().min(1).max(200),
          artist: z.string().max(100).default(''),
          url: PublicUrlSchema.refine(Boolean),
          cover: MediaUrlSchema.or(z.literal('')).default(''),
        }),
      )
      .max(100)
      .default([]),
  })
  .strict();
export type PluginSettings = z.infer<typeof PluginSettingsSchema>;
export interface PluginState {
  id: PluginId;
  name: string;
  description: string;
  version: string;
  enabled: boolean;
  revision: number;
  settings: PluginSettings;
  capabilities: string[];
  configured: boolean;
}
export interface FeedEntry {
  id: string;
  sourceId: string;
  sourceTitle: string;
  title: string;
  url: string;
  excerpt: string;
  publishedAt: string;
}
export interface FeedSource {
  id: string;
  title: string;
  url: string;
  enabled: boolean;
  revision: number;
  lastFetchedAt: string | null;
  nextFetchAt: string | null;
  error: string | null;
  entryCount: number;
}
export interface ExtensionJob {
  id: string;
  pluginId: PluginId;
  kind: string;
  state: 'queued' | 'running' | 'succeeded' | 'failed' | 'unknown';
  attempts: number;
  createdAt: string;
  error: string | null;
  contentId?: string;
}
export interface PublishedExtensions {
  schemaVersion: 1;
  collections?: Partial<
    Record<
      'links' | 'moments' | 'photos' | 'feeds',
      { title: string; pageSize: number }
    >
  >;
  plugins: { id: PluginId; version: string; revision: number }[];
  capabilities: string[];
  feeds: FeedEntry[];
  music: PluginSettings['tracks'];
}

const collectionSettings = z
  .object({
    title: z.string().max(100),
    pageSize: z.number().int().min(5).max(100),
  })
  .strict();
export const PublishedExtensionsSchema: z.ZodType<PublishedExtensions> = z
  .object({
    schemaVersion: z.literal(1),
    plugins: z
      .array(
        z
          .object({
            id: PluginIdSchema,
            version: z.string().regex(/^\d+\.\d+\.\d+$/),
            revision: z.number().int().positive(),
          })
          .strict(),
      )
      .max(7),
    capabilities: z.array(z.string().max(100)).max(100),
    collections: z
      .object({
        links: collectionSettings.optional(),
        moments: collectionSettings.optional(),
        photos: collectionSettings.optional(),
        feeds: collectionSettings.optional(),
      })
      .strict()
      .optional(),
    feeds: z
      .array(
        z
          .object({
            id: z.string().max(100),
            sourceId: z.string().max(100),
            sourceTitle: z.string().max(200),
            title: z.string().max(500),
            url: PublicUrlSchema.refine(Boolean),
            excerpt: z.string().max(2000),
            publishedAt: z.string().datetime(),
          })
          .strict(),
      )
      .max(10000),
    music: PluginSettingsSchema.shape.tracks,
  })
  .strict()
  .superRefine((value, ctx) => {
    const ids = new Set(value.plugins.map((p) => p.id));
    if (ids.size !== value.plugins.length)
      ctx.addIssue({ code: 'custom', message: '重复插件快照' });
    if (value.feeds.length && !ids.has('feeds'))
      ctx.addIssue({
        code: 'custom',
        message: '订阅功能停用时不能发布订阅内容',
      });
    if (value.music.length && !ids.has('music'))
      ctx.addIssue({ code: 'custom', message: '音乐功能停用时不能发布曲目' });
    if (
      Object.keys(value.collections ?? {}).some(
        (id) => !ids.has(id as PluginId),
      )
    )
      ctx.addIssue({ code: 'custom', message: '集合未声明对应插件' });
  });

export const PluginUpdateInputSchema = z.object({
  baseRevision: z.number().int().positive(),
  enabled: z.boolean(),
  settings: PluginSettingsSchema,
});
export const FeedSourceInputSchema = z.object({
  baseRevision: z.number().int().positive().optional(),
  title: z.string().trim().min(1).max(200),
  url: PublicUrlSchema.refine(Boolean),
  enabled: z.boolean(),
});
export const SummaryInputSchema = z.object({ revision: z.number().int().positive() });
export const SubscriptionInputSchema = z.object({
  attribution: z.unknown().optional(),
  email: z.email().max(254),
  operationId: z.uuid(),
  honeypot: z.string().max(200).default(''),
});

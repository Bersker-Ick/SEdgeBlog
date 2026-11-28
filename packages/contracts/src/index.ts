import { isBundledMediaReference } from './storage.ts';
import { isPublicHttpUrl } from './urls.ts';
export * from './storage.ts';
import type { BundledAssetFile } from './storage.ts';
export * from './assets.ts';
import type { AssetMediaManifest } from './assets.ts';
export * from './editor.ts';
export * from './security.ts';
export * from './installation.ts';
export * from './analytics.ts';
import type { PublicAnalytics } from './analytics.ts';
import { z } from 'zod';
import type { ThemeSnapshot } from './themes.ts';
import {
  ContentKindSchema,
  ContentFeaturesSchema,
  AuthorSchema,
  type NavigationItem,
  type PublishedExtensions,
  type TaxonomyDefinition,
} from './extensions.ts';
export * from './extensions.ts';
export * from './themes.ts';
export * from './moderation.ts';
export * from './writing.ts';
export * from './operations.ts';
export * from './capacity-requests.ts';
export * from './media.ts';
export const SCHEMA_VERSION = 2 as const;
export const normalizePath = (path: string) =>
  path === '/' ? '/' : path.replace(/\/+$/, '');
export const taxonomyPath = (type: 'tags' | 'categories', name: string) =>
  `/${type}/${encodeURIComponent(
    Array.from(name)
      .map((char) =>
        /[\p{L}\p{N}_-]/u.test(char)
          ? char
          : `~${char.codePointAt(0)!.toString(16)}~`,
      )
      .join(''),
  )}`;
export const PathSchema = z
  .string()
  .max(400)
  .regex(/^\/(?:[\p{L}\p{N}_~-]+\/?)*$/u)
  .refine(
    (p) =>
      !/^\/(api|admin|_media|_astro|_themes|pagefind|release\.json)(\/|$)/.test(
        p,
      ),
    '路径为系统保留',
  )
  .transform(normalizePath);
export const SafeUrl = z
  .string()
  .max(2000)
  .refine(
    (v) => !v || isBundledMediaReference(v) || isPublicHttpUrl(v),
    '仅支持 HTTP(S) 地址',
  );
export const ContentInputSchema = z
  .object({
    title: z.string().trim().min(1).max(240),
    path: PathSchema,
    kind: ContentKindSchema.default('post'),
    features: ContentFeaturesSchema.optional(),
    format: z.enum(['markdown', 'html']).default('markdown'),
    body: z.string().max(2_000_000),
    excerpt: z.string().max(1000).default(''),
    tags: z.array(z.string().trim().min(1).max(60)).max(30).default([]),
    categories: z.array(z.string().trim().min(1).max(60)).max(10).default([]),
    cover: SafeUrl.default(''),
    publishedAt: z.string().datetime().nullable().default(null),
    commentEnabled: z.boolean().default(true),
    license: z.string().max(200).default('CC BY-NC-SA 4.0'),
    baseRevision: z.number().int().nonnegative().optional(),
  })
  .superRefine((content, ctx) => {
    if (content.kind === 'link' && !content.features?.link?.url)
      ctx.addIssue({
        code: 'custom',
        path: ['features', 'link', 'url'],
        message: '友链需要有效网址',
      });
    if (content.features?.sourceName && !content.features.sourceUrl)
      ctx.addIssue({
        code: 'custom',
        path: ['features', 'sourceUrl'],
        message: '转载来源需要原文链接',
      });
  });
export type ContentInput = z.infer<typeof ContentInputSchema>;
const navigationSchema: z.ZodType<NavigationItem> = z.lazy(() =>
  z.object({
    label: z.string().min(1).max(30),
    href: z
      .string()
      .max(500)
      .refine(
        (v) =>
          (/^\/(?!\/)/.test(v) && !/[\u0000-\u0020\u007f\\]/.test(v)) ||
          isPublicHttpUrl(v),
      ),
    icon: z
      .string()
      .max(60)
      .regex(/^[a-zA-Z0-9_-]*$/)
      .optional(),
    newTab: z.boolean().optional(),
    children: z.array(navigationSchema).max(20).optional(),
  }),
);
const siteSettingsObject = z.object({
  locale: z.enum(['zh-CN', 'en']).optional(),
  authors: z.array(AuthorSchema).max(50).optional(),
  categoryDefinitions: z
    .array(
      z.object({
        name: z.string().min(1).max(60),
        parent: z.string().max(60).optional(),
        description: z.string().max(500).optional(),
        color: z
          .string()
          .regex(/^#[a-fA-F0-9]{6}$/)
          .optional(),
      }),
    )
    .max(200)
    .optional(),
  enhancements: z
    .object({
      navigation: z.boolean().default(false),
      pwa: z.boolean().default(false),
      codeFold: z.boolean().default(false),
      imageFold: z.boolean().default(false),
      safeLinks: z.boolean().default(false),
      safeLinkDomains: z.array(z.string().max(253)).max(100).default([]),
      donateImages: z.array(SafeUrl).max(4).default([]),
    })
    .optional(),
  build: z
    .object({
      placement: z.enum(['local', 'builder']).default('local'),
      allowLocalFallback: z.boolean().default(false),
    })
    .strict()
    .optional(),
  title: z.string().min(1).max(100).default('Sorkai'),
  description: z.string().max(400).default('记录技术，分享探索。'),
  author: z.string().max(100).default('Sorkai'),
  siteUrl: z
    .string()
    .max(2000)
    .refine(isPublicHttpUrl, '请输入不含账号密码的 HTTP(S) 地址')
    .default('http://localhost:4321'),
  apiUrl: z
    .string()
    .max(2000)
    .refine((v) => {
      if (!v) return true;
      if (!isPublicHttpUrl(v)) return false;
      const url = new URL(v);
      return !url.search && !url.hash;
    }, '请输入不含账号密码、查询参数或片段的 HTTP(S) API 地址')
    .default('http://localhost:3000'),
  adminUrl: z
    .string()
    .max(2000)
    .refine((v) => {
      if (!v) return true;
      if (!isPublicHttpUrl(v)) return false;
      const url = new URL(v);
      return !url.search && !url.hash;
    }, '请输入不含账号密码、查询参数或片段的 HTTP(S) 管理后台地址')
    .default(''),
  accent: z
    .string()
    .regex(/^#[0-9a-fA-F]{6}$/)
    .default('#236957'),
  avatar: SafeUrl.default(''),
  navigation: z
    .array(navigationSchema)
    .max(30)
    .default([
      { label: '文章', href: '/' },
      { label: '归档', href: '/archives' },
      { label: '留言', href: '/ly' },
    ]),
  footer: z.string().max(500).default('记录与分享'),
  pageSize: z.number().int().min(5).max(30).default(10),
});
export const SiteSettingsSchema = z
  .preprocess((input, ctx) => {
    if (!input || typeof input !== 'object') return input;
    const navigation = (input as Record<string, unknown>).navigation;
    let count = 0;
    const visit = (items: unknown, depth: number): boolean => {
      if (!Array.isArray(items)) return true;
      if (depth > 3 || (count += items.length) > 100) return false;
      return items.every(
        (item) =>
          !item ||
          typeof item !== 'object' ||
          visit((item as Record<string, unknown>).children, depth + 1),
      );
    };
    if (!visit(navigation, 1)) {
      ctx.addIssue({
        code: 'custom',
        path: ['navigation'],
        message: '菜单最多三层、共100项',
      });
      return z.NEVER;
    }
    return input;
  }, siteSettingsObject)
  .superRefine((settings, ctx) => {
    const authors = settings.authors ?? [];
    if (new Set(authors.map((a) => a.id)).size !== authors.length)
      ctx.addIssue({
        code: 'custom',
        path: ['authors'],
        message: '作者标识不能重复',
      });
    const categories = settings.categoryDefinitions ?? [];
    const byName = new Map(categories.map((c) => [c.name, c]));
    if (byName.size !== categories.length)
      ctx.addIssue({
        code: 'custom',
        path: ['categoryDefinitions'],
        message: '分类名称不能重复',
      });
    for (const category of categories) {
      const seen = new Set<string>([category.name]);
      let parent = category.parent;
      while (parent) {
        if (seen.has(parent) || !byName.has(parent)) {
          ctx.addIssue({
            code: 'custom',
            path: ['categoryDefinitions'],
            message: '分类父级不存在或形成循环',
          });
          break;
        }
        seen.add(parent);
        parent = byName.get(parent)?.parent;
      }
    }
  });
export type SiteSettings = z.infer<typeof SiteSettingsSchema>;
/** Keep Halo's first pagination link, without replacing an explicit migrated URL. */
export function legacyHomeRedirects(
  contents: readonly { path: string }[],
  redirects: readonly { from: string }[],
): { from: string; to: string }[] {
  const alias = '/index/page/1';
  const isAlias = (path: string) =>
    decodeURIComponent(normalizePath(path)).toLowerCase() === alias;
  return contents.some((content) => isAlias(content.path)) ||
    redirects.some((redirect) => isAlias(redirect.from))
    ? []
    : [{ from: alias, to: '/' }];
}

export interface PublicComment {
  id: string;
  subjectId: string;
  parentId: string | null;
  name: string;
  website: string;
  body: string;
  createdAt: string;
  isAdmin: boolean;
  // 预留给第三方登录：服务端在完成 OAuth 后写入 (provider, subject)，
  // 匿名评论不带这两个键。客户端提交评论时无法设置，见 docs/api-contract.md。
  provider?: string;
  subject?: string;
}
export interface Snapshot {
  comments: PublicComment[];
  likes: number;
  views: number;
  generatedAt: string;
}
export interface PublicContent extends Omit<ContentInput, 'baseRevision'> {
  id: string;
  revision: number;
  publishedAt: string;
  updatedAt: string;
  snapshot: Snapshot;
}
interface ContentBundleBase {
  localAssets?: BundledAssetFile[];
  analytics?: PublicAnalytics;
  mediaManifest?: AssetMediaManifest;
  extensions?: PublishedExtensions;
  releaseId: string;
  generation: number;
  generatedAt: string;
  settings: SiteSettings;
  contents: PublicContent[];
  redirects: { from: string; to: string }[];
  preview?: boolean;
}
export type ContentBundle = ContentBundleBase &
  (
    | { schemaVersion: 1; theme?: never }
    | { schemaVersion: 2; theme: ThemeSnapshot }
  );
export const CommentInputSchema = z.object({
  operationId: z.string().uuid(),
  name: z.string().trim().min(1).max(80),
  email: z.string().email().max(254),
  website: SafeUrl.default(''),
  body: z.string().trim().min(1).max(5000),
  parentId: z.string().nullable().default(null),
  honeypot: z.string().max(100).default(''),
  notifyReplies: z.boolean().default(false),
});
export const LikeInputSchema = z.object({
  operationId: z.string().uuid(),
  liked: z.boolean(),
  sequence: z.number().int().nonnegative(),
});
export interface OperationReceipt {
  operationId: string;
  commentId?: string;
  status: 'pending' | 'approved' | 'hidden';
  createdAt: string;
}
export interface AdminContent {
  id: string;
  revision: number;
  publishedRevision: number | null;
  withdrawn: boolean;
  updatedAt: string;
  content: ContentInput;
}
export type DeploymentState =
  | 'queued'
  | 'uploading'
  | 'verifying'
  | 'succeeded'
  | 'failed'
  | 'unknown'
  | 'superseded'
  | 'blocked';
export type ReleaseState =
  | 'queued'
  | 'awaiting_builder'
  | 'building'
  | 'built'
  | 'failed';
export interface ReleaseSummary {
  id: string;
  generation: number;
  createdAt: string;
  state: ReleaseState;
  error: string | null;
  revoked: boolean;
  builtBy?: {
    type: 'builder' | 'executor';
    deviceId?: string;
    name?: string;
    platform?: string;
    nodeVersion?: string;
    arch?: string;
  } | null;
  cleanup?: {
    id: string;
    target: string;
    state: 'waiting' | 'blocked' | 'unknown' | 'deleted';
    error: string | null;
  }[];
  deployments: {
    id: string;
    target: string;
    state: DeploymentState;
    url: string | null;
    error: string | null;
  }[];
}
export interface ApiError {
  error: { code: string; message: string; details?: unknown };
}

export function validatePublicPaths(
  contents: ContentInput[],
  redirects: { from: string; to: string }[],
  pageSize: number,
  extensions?: PublishedExtensions,
  enhancements?: { safeLinks?: boolean; pwa?: boolean },
  categoryDefinitions?: TaxonomyDefinition[],
) {
  const seen = new Set<string>();
  const key = (path: string) =>
    decodeURIComponent(normalizePath(path)).normalize('NFC').toLowerCase();
  const add = (path: string) => {
    const canonical = key(path);
    if (seen.has(canonical)) throw new Error('公开路径冲突：' + path);
    seen.add(canonical);
  };
  const posts = contents.filter((c) => c.kind === 'post');
  for (const path of [
    '/',
    '/archives',
    '/tags',
    '/categories',
    '/search',
    '/404',
    '/rss.xml',
    '/sitemap.xml',
    '/robots.txt',
    '/release.json',
    '/release-version.json',
  ])
    add(path);
  if (enhancements?.safeLinks) add('/out');
  if (enhancements?.pwa) {
    add('/manifest.webmanifest');
    add('/sw.js');
  }
  for (let n = 2; n <= Math.ceil(posts.length / pageSize); n++) {
    add('/page/' + n);
    add('/index/page/' + n);
  }
  for (const tag of new Set(posts.flatMap((c) => c.tags)))
    add(taxonomyPath('tags', tag));
  for (const category of categoryEntries(contents, categoryDefinitions))
    add(category.href);
  const collectionContainers = new Set<string>();
  for (const collection of collectionDefinitions(
    contents,
    extensions,
    pageSize,
  )) {
    add(collection.path);
    if (collection.containerPath)
      collectionContainers.add(collection.containerPath);
    const count =
      collection.kind === 'feeds'
        ? (extensions?.feeds.length ?? 0)
        : contents.filter((c) => c.kind === collection.contentKind).length;
    for (let page = 2; page <= Math.ceil(count / collection.pageSize); page++)
      add(`${collection.path}/page/${page}`);
  }
  for (const content of contents)
    if (!collectionContainers.has(content.path)) add(content.path);
  if (!seen.has('/ly')) add('/ly');
  for (const redirect of redirects) {
    if (key(redirect.from) === key(redirect.to) || !seen.has(key(redirect.to)))
      throw new Error('跳转目标不存在：' + redirect.from);
    add(redirect.from);
  }
}

export function categoryEntries(
  contents: ContentInput[],
  definitions: TaxonomyDefinition[] = [],
) {
  const posts = contents.filter((c) => c.kind === 'post');
  const byName = new Map(definitions.map((d) => [d.name, d]));
  const names = [
    ...new Set([
      ...definitions.map((d) => d.name),
      ...posts.flatMap((c) => c.categories),
    ]),
  ].sort((a, b) => a.localeCompare(b, 'zh-CN'));
  return names.map((name) => {
    const contentPaths = posts
      .filter((post) =>
        post.categories.some((leaf) => {
          const visited = new Set<string>();
          let next: string | undefined = leaf;
          while (next && !visited.has(next)) {
            if (next === name) return true;
            visited.add(next);
            next = byName.get(next)?.parent;
          }
          return false;
        }),
      )
      .map((post) => post.path);
    return {
      ...byName.get(name),
      name,
      href: taxonomyPath('categories', name),
      count: contentPaths.length,
      contentPaths,
    };
  });
}

/** Shared route declarations keep API path checks and static route generation aligned. */
export function collectionDefinitions(
  contents: ContentInput[],
  extensions: PublishedExtensions | undefined,
  pageSize: number,
) {
  const configs = [
    {
      kind: 'links' as const,
      path: '/links',
      contentKind: 'link',
      title: '友链',
    },
    {
      kind: 'moments' as const,
      path: '/moments',
      contentKind: 'moment',
      title: '瞬间',
    },
    {
      kind: 'photos' as const,
      path: '/photos',
      contentKind: 'album',
      title: '相册',
    },
    {
      kind: 'feeds' as const,
      path: '/friends',
      contentKind: '',
      title: '订阅动态',
    },
  ];
  return configs
    .filter((c) => extensions?.plugins.some((p) => p.id === c.kind))
    .flatMap((c) => {
      const containers = contents.filter(
        (p) => p.kind === 'page' && p.features?.template === c.kind,
      );
      const paths = [...new Set([c.path, ...containers.map((p) => p.path)])];
      return paths.map((path) => {
        const container = containers.find((p) => p.path === path);
        return {
          ...c,
          path,
          containerPath: container?.path,
          title:
            container?.title ||
            extensions?.collections?.[c.kind]?.title ||
            c.title,
          pageSize: extensions?.collections?.[c.kind]?.pageSize ?? pageSize,
        };
      });
    });
}
export type {
  ExecutionRequest,
  ExecutionState,
  ExecutorOutputHeader,
  ExecutorInputManifest,
} from './execution.ts';
export const PreviewInputSchema = z.object({
  format: z.enum(['markdown', 'html']),
  body: z.string().max(2_000_000),
});

export const ReviewSubmitInputSchema = z
  .object({ operationId: z.uuid(), revision: z.number().int().positive() })
  .strict();
export const ReviewCancelInputSchema = z
  .object({ operationId: z.uuid(), baseVersion: z.number().int().positive() })
  .strict();
export const ReviewDecisionInputSchema = ReviewCancelInputSchema.extend({
  decision: z.enum(['approved', 'changes_requested']),
  note: z.string().trim().max(5000),
}).strict();
export const ReviewCommentInputSchema = ReviewCancelInputSchema.extend({
  body: z.string().trim().min(1).max(5000),
}).strict();

export * from './theme-requests.ts';

export * from './publication-requests.ts';

export * from './moderation-requests.ts';

export * from './agent-operations.ts';

export * from './updates.ts';

export * from './builder.ts';

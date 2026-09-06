import { z } from 'zod';
import type { ThemeSnapshot } from './themes.ts';
export * from './themes.ts';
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
      !/^\/(api|admin|_astro|_themes|pagefind|release\.json)(\/|$)/.test(p),
    '路径为系统保留',
  )
  .transform(normalizePath);
export const SafeUrl = z
  .string()
  .max(2000)
  .refine((v) => !v || /^https?:\/\//.test(v), '仅支持 HTTP(S) 地址');
export const ContentInputSchema = z.object({
  title: z.string().trim().min(1).max(240),
  path: PathSchema,
  kind: z.enum(['post', 'page']).default('post'),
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
});
export type ContentInput = z.infer<typeof ContentInputSchema>;
export const SiteSettingsSchema = z.object({
  title: z.string().min(1).max(100).default('Sorkai'),
  description: z.string().max(400).default('记录技术，分享探索。'),
  author: z.string().max(100).default('Sorkai'),
  siteUrl: z.string().url().default('http://localhost:4321'),
  apiUrl: z
    .string()
    .refine((v) => !v || /^https?:\/\//.test(v))
    .default('http://localhost:3000'),
  accent: z
    .string()
    .regex(/^#[0-9a-fA-F]{6}$/)
    .default('#236957'),
  avatar: SafeUrl.default(''),
  navigation: z
    .array(
      z.object({
        label: z.string().min(1).max(30),
        href: z
          .string()
          .max(500)
          .refine((v) => /^\/(?!\/)/.test(v) || /^https?:\/\//.test(v)),
      }),
    )
    .max(12)
    .default([
      { label: '文章', href: '/' },
      { label: '归档', href: '/archives' },
      { label: '留言', href: '/ly' },
    ]),
  footer: z.string().max(500).default('记录与分享'),
  pageSize: z.number().int().min(5).max(30).default(10),
});
export type SiteSettings = z.infer<typeof SiteSettingsSchema>;
export interface PublicComment {
  id: string;
  subjectId: string;
  parentId: string | null;
  name: string;
  website: string;
  body: string;
  createdAt: string;
  isAdmin: boolean;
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
export type ReleaseState = 'queued' | 'building' | 'built' | 'failed';
export interface ReleaseSummary {
  id: string;
  generation: number;
  createdAt: string;
  state: ReleaseState;
  error: string | null;
  revoked: boolean;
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
  ])
    add(path);
  for (let n = 2; n <= Math.ceil(posts.length / pageSize); n++) {
    add('/page/' + n);
    add('/index/page/' + n);
  }
  for (const tag of new Set(posts.flatMap((c) => c.tags)))
    add(taxonomyPath('tags', tag));
  for (const category of new Set(posts.flatMap((c) => c.categories)))
    add(taxonomyPath('categories', category));
  for (const content of contents) add(content.path);
  if (!seen.has('/ly')) add('/ly');
  for (const redirect of redirects) {
    if (key(redirect.from) === key(redirect.to) || !seen.has(key(redirect.to)))
      throw new Error('跳转目标不存在：' + redirect.from);
    add(redirect.from);
  }
}

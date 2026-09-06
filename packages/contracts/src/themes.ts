import { z } from 'zod';
import type { AssetMediaManifest } from './assets.ts';
import type { PublicContent, SiteSettings } from './index.ts';
import type { PublishedExtensions } from './extensions.ts';

export const THEME_API_VERSION = '1.0.0' as const;
export const THEME_RUNTIME_PROFILE = 'astro-static-v1' as const;
export const ThemeDigestSchema = z.string().regex(/^[a-f0-9]{64}$/);
const packagePath = z
  .string()
  .max(240)
  .regex(/^\.\/[A-Za-z0-9_./-]+$/)
  .refine(
    (p) =>
      !p
        .slice(2)
        .split('/')
        .some((s) => !s || s === '.' || s === '..'),
    '主题路径无效',
  );
export const ThemeManifestSchema = z
  .object({
    schemaVersion: z.literal(1),
    id: z
      .string()
      .max(100)
      .regex(/^[a-z0-9][a-z0-9-]*\.[a-z0-9][a-z0-9.-]*$/),
    name: z.string().trim().min(1).max(80),
    version: z.string().regex(/^\d+\.\d+\.\d+$/),
    themeApi: z.string().min(1).max(40),
    runtimeProfile: z.literal(THEME_RUNTIME_PROFILE),
    entry: packagePath,
    settings: packagePath,
    settingsSchemaVersion: z.number().int().positive(),
    screenshot: packagePath.optional(),
    license: z.string().min(1).max(120),
    description: z.string().max(300).optional(),
    author: z.string().max(100).optional(),
    capabilities: z
      .array(z.string().regex(/^[a-z][a-z0-9:-]{0,79}$/))
      .max(50)
      .optional(),
  })
  .strict();
export type ThemeManifest = z.infer<typeof ThemeManifestSchema>;
export type ThemeOption =
  string | number | boolean | ThemeOption[] | { [key: string]: ThemeOption };
export type ThemeOptions = Record<string, ThemeOption>;
export interface ThemeSetting {
  type: 'string' | 'number' | 'boolean' | 'array' | 'object';
  properties?: Record<string, ThemeSetting>;
  items?: ThemeSetting;
  additionalProperties?: false;
  required?: string[];
  minItems?: number;
  maxItems?: number;
  'x-visibleWhen'?: { field: string; equals: string | number | boolean };
  title: string;
  description?: string;
  default: ThemeOption;
  enum?: ThemeOption[];
  'x-enumLabels'?: string[];
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  pattern?: string;
  'x-ui'?:
    'color' | 'text' | 'select' | 'range' | 'media' | 'textarea' | 'content';
  'x-group'?: string;
}
export interface ThemeSettingsSchema {
  type: 'object';
  additionalProperties: false;
  properties: Record<string, ThemeSetting>;
  required?: string[];
}
const optionSchema: z.ZodType<ThemeOption> = z.lazy(() =>
  z.union([
    z.string().max(2000),
    z.number().finite(),
    z.boolean(),
    z.array(optionSchema).max(100),
    z.record(
      z
        .string()
        .regex(/^[a-zA-Z][a-zA-Z0-9_]{0,59}$/)
        .refine((k) => !['__proto__', 'constructor', 'prototype'].includes(k)),
      optionSchema,
    ),
  ]),
);
export function boundedThemeOptions(input: unknown): boolean {
  let nodes = 0;
  const walk = (value: unknown, depth: number): boolean => {
    if (depth > 6 || ++nodes > 20000) return false;
    if (typeof value === 'string') return value.length <= 2000;
    if (typeof value === 'number') return Number.isFinite(value);
    if (typeof value === 'boolean') return true;
    if (Array.isArray(value))
      return (
        value.length <= 100 && value.every((item) => walk(item, depth + 1))
      );
    if (
      !value ||
      typeof value !== 'object' ||
      ![Object.prototype, null].includes(Object.getPrototypeOf(value))
    )
      return false;
    return Object.entries(value).every(
      ([key, item]) =>
        /^[a-zA-Z][a-zA-Z0-9_]{0,59}$/.test(key) &&
        !['constructor', 'prototype', '__proto__'].includes(key) &&
        walk(item, depth + 1),
    );
  };
  if (
    !input ||
    Array.isArray(input) ||
    typeof input !== 'object' ||
    !walk(input, 0)
  )
    return false;
  return new TextEncoder().encode(JSON.stringify(input)).length <= 128 * 1024;
}
export const ThemeSnapshotSchema = z
  .object({
    id: z.string().min(1).max(100),
    version: z.string().regex(/^\d+\.\d+\.\d+$/),
    packageDigest: ThemeDigestSchema,
    themeApiVersion: z.literal(THEME_API_VERSION),
    settingsSchemaVersion: z.number().int().positive(),
    configRevision: z.number().int().nonnegative(),
    options: z.preprocess(
      (value, ctx) => {
        if (!boundedThemeOptions(value)) {
          ctx.addIssue({
            code: 'custom',
            message: '主题配置超出限制或含有非法字段',
          });
          return z.NEVER;
        }
        return value;
      },
      z.record(z.string(), optionSchema),
    ),
    runtimeDigest: ThemeDigestSchema,
  })
  .strict();
export type ThemeSnapshot = z.infer<typeof ThemeSnapshotSchema>;
export interface ThemePackage {
  packageDigest: string;
  directory: string;
  manifest: ThemeManifest;
  settingsSchema: ThemeSettingsSchema;
}
export interface InstalledTheme {
  packageDigest: string;
  manifest: ThemeManifest;
  settingsSchema: ThemeSettingsSchema;
  installedAt: string;
  builtin: boolean;
  enabled: boolean;
  config: { revision: number; options: ThemeOptions };
  screenshotUrl?: string;
}
export interface ThemeState {
  themes: InstalledTheme[];
  selectedDigest: string;
  selectionRevision: number;
  current: {
    target: string;
    releaseId: string;
    state: string;
    theme: ThemeSnapshot | null;
  }[];
  history: { releaseId: string; createdAt: string; theme: ThemeSnapshot }[];
  previewAvailable: boolean;
}
export interface ThemePreview {
  id: string;
  state: 'queued' | 'building' | 'ready' | 'failed' | 'expired';
  createdAt: string;
  expiresAt: string;
  theme: ThemeSnapshot;
  stale: boolean;
  error?: string;
  contentCount: number;
  publishedReleaseId?: string;
}
export type ThemePageKind =
  | 'home'
  | 'article'
  | 'page'
  | 'listing'
  | 'archive'
  | 'taxonomy'
  | 'search'
  | 'guestbook'
  | 'notFound';
export interface ThemeInteractionSubject {
  content: PublicContent;
  apiUrl: string;
  readOnly: boolean;
}
export interface ThemePageModel {
  /** Related public posts ranked by shared tags/categories; never private drafts. */
  relatedPosts?: PublicContent[];
  mediaManifest?: AssetMediaManifest;
  contentReferences?: PublicContent[];
  translations?: { locale: string; title: string; href: string }[];
  extensions?: PublishedExtensions;
  collection?: 'links' | 'moments' | 'photos' | 'feeds';
  aggregates?: {
    recentPosts: PublicContent[];
    randomPosts: PublicContent[];
    popularPosts: PublicContent[];
    recentComments: (PublicContent['snapshot']['comments'][number] & {
      href: string;
      title: string;
    })[];
    stats: { posts: number; comments: number; views: number; likes: number };
    categories: {
      name: string;
      href: string;
      count: number;
      parent?: string;
      color?: string;
    }[];
  };
  kind: ThemePageKind;
  site: SiteSettings;
  title: string;
  path: string;
  canonical: string;
  theme: ThemeSnapshot | null;
  options: ThemeOptions;
  assetBase: string;
  preview: boolean;
  items: PublicContent[];
  tags: { name: string; href: string }[];
  categories: { name: string; href: string }[];
  taxonomy?: 'tags' | 'categories';
  pagination: {
    current: number;
    total: number;
    previous: string | null;
    next: string | null;
  };
  content?: PublicContent;
  bodyHtml: string;
  toc: { id: string; text: string; depth: number }[];
  readingMinutes: number;
  interactions?: ThemeInteractionSubject;
  previous: { title: string; href: string } | null;
  next: { title: string; href: string } | null;
}
export interface ArticlePageModel extends ThemePageModel {
  kind: 'article' | 'page';
  content: PublicContent;
  interactions: ThemeInteractionSubject;
}

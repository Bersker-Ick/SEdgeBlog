import { z } from 'zod';
import type { PublicContent, SiteSettings } from './index.ts';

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
  })
  .strict();
export type ThemeManifest = z.infer<typeof ThemeManifestSchema>;
export type ThemeOption = string | number | boolean;
export type ThemeOptions = Record<string, ThemeOption>;
export interface ThemeSetting {
  type: 'string' | 'number' | 'boolean';
  title: string;
  description?: string;
  default: ThemeOption;
  enum?: ThemeOption[];
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  pattern?: string;
  'x-ui'?: 'color' | 'text' | 'select' | 'range' | 'media';
  'x-group'?: string;
}
export interface ThemeSettingsSchema {
  type: 'object';
  additionalProperties: false;
  properties: Record<string, ThemeSetting>;
  required?: string[];
}
export const ThemeSnapshotSchema = z
  .object({
    id: z.string().min(1).max(100),
    version: z.string().regex(/^\d+\.\d+\.\d+$/),
    packageDigest: ThemeDigestSchema,
    themeApiVersion: z.literal(THEME_API_VERSION),
    settingsSchemaVersion: z.number().int().positive(),
    configRevision: z.number().int().nonnegative(),
    options: z.record(
      z.string(),
      z.union([z.string().max(2000), z.number().finite(), z.boolean()]),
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

import { MediaUrlSchema } from './storage.ts';
import { z } from 'zod';

export const MEDIA_MAX_BYTES = 15 * 1024 * 1024;
export const MediaMimeSchema = z.enum([
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
]);
export const MediaItemSchema = z.object({
  storagePolicyId: z.string().optional(),
  storageName: z.string().optional(),
  deliveryMode: z.enum(['external', 'bundled']).optional(),
  id: z.string().uuid(),
  url: MediaUrlSchema,
  originalUrl: MediaUrlSchema,
  name: z.string().min(1).max(240),
  mime: MediaMimeSchema,
  size: z.number().int().nonnegative(),
  createdAt: z.string().datetime(),
  alt: z.string().max(1000),
  group: z.string().max(80),
  archivedAt: z.string().datetime().nullable(),
  revision: z.number().int().positive(),
  updatedAt: z.string().datetime(),
});
export type MediaItem = z.infer<typeof MediaItemSchema>;
export const MediaUploadInputSchema = z
  .object({
    operationId: z.string().uuid().optional(),
    alt: z.string().max(1000).default(''),
    group: z.string().trim().max(80).default(''),
  })
  .strict();
export type MediaUploadInput = z.input<typeof MediaUploadInputSchema>;
export const MediaUpdateSchema = z
  .object({
    baseRevision: z.number().int().positive(),
    name: z.string().trim().min(1).max(240).optional(),
    alt: z.string().max(1000).optional(),
    group: z.string().trim().max(80).optional(),
  })
  .strict()
  .refine(
    (value) =>
      value.name !== undefined ||
      value.alt !== undefined ||
      value.group !== undefined,
    '请选择要修改的内容',
  );
export const MediaQuerySchema = z
  .object({
    q: z.string().trim().max(200).default(''),
    group: z.string().max(80).optional(),
    state: z.enum(['active', 'archived', 'all']).default('active'),
    mime: MediaMimeSchema.optional(),
    page: z.coerce.number().int().min(1).default(1),
    pageSize: z.coerce.number().int().min(1).max(100).default(24),
  })
  .strict();
export type MediaQuery = z.infer<typeof MediaQuerySchema>;
export interface MediaPage {
  items: MediaItem[];
  page: number;
  pageSize: number;
  total: number;
  totalPages: number;
}
export interface MediaGroup {
  name: string;
  count: number;
}
export const MediaBatchSchema = z
  .object({
    action: z.enum(['archive', 'restore', 'group']),
    selections: z
      .array(
        z
          .object({
            id: z.string().uuid(),
            revision: z.number().int().positive(),
          })
          .strict(),
      )
      .min(1)
      .max(100)
      .refine(
        (items) => new Set(items.map((item) => item.id)).size === items.length,
        '不能重复选择图片',
      ),
    group: z.string().trim().max(80).optional(),
  })
  .strict()
  .refine(
    (value) => value.action !== 'group' || value.group !== undefined,
    '请选择分组',
  );
export type MediaBatch = z.infer<typeof MediaBatchSchema>;
export interface MediaReference {
  kind:
    | 'revision'
    | 'release'
    | 'theme'
    | 'preview'
    | 'settings'
    | 'plugin'
    | 'task';
  label: string;
  id: string;
  revision?: number;
  href?: string;
  createdAt?: string;
}
export interface MediaUploadReceipt {
  operationId: string;
  state: 'pending' | 'uploading' | 'unknown' | 'succeeded';
  media?: MediaItem;
  error?: string;
  updatedAt: string;
}

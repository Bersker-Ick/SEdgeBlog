import { z } from 'zod';
export const ASSET_PART_BYTES = 5 * 1024 * 1024;
export const ASSET_LIMITS = {
  image: 15 * 1024 * 1024,
  audio: 50 * 1024 * 1024,
  video: 200 * 1024 * 1024,
  pdf: 30 * 1024 * 1024,
  pixels: 40_000_000,
  dimension: 16384,
  outputBytes: 80 * 1024 * 1024,
  temporaryBytes: 2 * 1024 ** 3,
  activeUploads: 2,
  expiresHours: 24,
} as const;
export const AssetKindSchema = z.enum(['image', 'audio', 'video', 'pdf']);
export type AssetKind = z.infer<typeof AssetKindSchema>;
export const AssetStateSchema = z.enum([
  'receiving',
  'validating',
  'processing',
  'scanning',
  'uploading',
  'ready',
  'failed',
  'unknown',
  'cancelled',
]);
export type AssetState = z.infer<typeof AssetStateSchema>;
export const ImageRecipeSchema = z
  .object({
    rotation: z
      .union([z.literal(0), z.literal(90), z.literal(180), z.literal(270)])
      .default(0),
    crop: z
      .object({
        left: z.number().int().min(0),
        top: z.number().int().min(0),
        width: z.number().int().min(1).max(16384),
        height: z.number().int().min(1).max(16384),
      })
      .strict()
      .nullable()
      .default(null),
    widths: z
      .array(z.number().int().min(64).max(16384))
      .min(1)
      .max(6)
      .default([480, 960, 1600]),
    format: z.enum(['webp', 'avif']).default('webp'),
    quality: z.number().int().min(40).max(100).default(82),
    colourSpace: z.literal('srgb').default('srgb'),
    metadata: z.literal('strip').default('strip'),
  })
  .strict();
export type ImageRecipe = z.infer<typeof ImageRecipeSchema>;
export const AssetUploadSchema = z
  .object({
    operationId: z.uuid(),
    storagePolicyId: z.string().min(1).max(100).optional(),
    name: z.string().trim().min(1).max(240),
    mime: z.string().min(1).max(100),
    size: z.number().int().positive().max(ASSET_LIMITS.video),
    sha256: z.string().regex(/^[a-f0-9]{64}$/),
    alt: z.string().max(1000).default(''),
    group: z.string().trim().max(80).default(''),
  })
  .strict();
export type AssetUploadInput = z.infer<typeof AssetUploadSchema>;
export const AssetVersionInputSchema = z
  .object({ operationId: z.uuid(), recipe: ImageRecipeSchema })
  .strict();
export const AssetPatchSchema = z
  .object({
    baseRevision: z.number().int().positive(),
    name: z.string().trim().min(1).max(240).optional(),
    alt: z.string().max(1000).optional(),
    group: z.string().trim().max(80).optional(),
    archived: z.boolean().optional(),
    posterMediaId: z.uuid().nullable().optional(),
  })
  .strict();
export interface AssetVariant {
  id: string;
  role: string;
  url: string;
  mime: string;
  size: number;
  sha256: string;
  width: number | null;
  height: number | null;
}
export interface AssetVersion {
  storagePolicyId?: string;
  storageName?: string;
  deliveryMode?: 'external' | 'bundled';
  id: string;
  jobId: string | null;
  sourceId: string;
  state: AssetState;
  recipe: ImageRecipe;
  processorVersion: string;
  mediaId: string | null;
  createdAt: string;
  error: string | null;
  variants: AssetVariant[];
}
export interface AssetItem {
  storagePolicyId?: string;
  storageName?: string;
  deliveryMode?: 'external' | 'bundled';
  id: string;
  kind: AssetKind;
  name: string;
  mime: string;
  size: number;
  alt: string;
  group: string;
  width: number | null;
  height: number | null;
  animated: boolean;
  playable: boolean;
  state: AssetState;
  scanState: AssetScanState;
  rescanJobId?: string | null;
  archived: boolean;
  shared: boolean;
  revision: number;
  createdAt: string;
  legacy: boolean;
  canEdit: boolean;
  url: string | null;
  originalUrl: string | null;
  posterUrl: string | null;
  versions: AssetVersion[];
}
export interface AssetUploadReceipt {
  id: string;
  state: AssetState;
  name: string;
  mime: string;
  size: number;
  sha256: string;
  partBytes: number;
  partCount: number;
  receivedParts: { part: number; sha256: string; size: number }[];
  expiresAt: string;
  sourceId: string | null;
  jobId: string | null;
  error: string | null;
  asset?: AssetItem;
}
export interface AssetJob {
  id: string;
  sourceId: string;
  versionId: string;
  state: AssetState;
  progress: number;
  attempts: number;
  createdAt: string;
  error: string | null;
  canRetry: boolean;
  canReconcile: boolean;
}
export interface AssetPage {
  items: AssetItem[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
  uploads: AssetUploadReceipt[];
  capabilities: {
    images: boolean;
    attachments: boolean;
    scannerConfigured: boolean;
    probeConfigured: boolean;
    avif: boolean;
  };
}
export interface AssetMediaManifest {
  schemaVersion: 1;
  images: {
    mediaId: string;
    sourceId: string;
    versionId: string;
    url: string;
    originalUrl: string;
    width: number;
    height: number;
    variants: {
      url: string;
      width: number;
      height: number;
      mime: string;
      sha256: string;
    }[];
  }[];
  attachments: {
    sourceId: string;
    versionId: string;
    url: string;
    mime: string;
    size: number;
    sha256: string;
    kind: 'audio' | 'video' | 'pdf';
    playable: boolean;
    posterUrl?: string;
  }[];
}

/** Persisted owner policy is separate from resource presets and upload inputs. */
export const ScanPolicyInputSchema = z.object({
  operationId: z.uuid(),
  baseRevision: z.number().int().positive(),
  enabled: z.boolean(),
}).strict();
export interface ScanPolicy {
  revision: number;
  enabled: boolean;
  updatedAt: string;
}
export type AssetScanState = 'pending' | 'clean' | 'rejected' | 'unavailable' | 'not-required' | 'skipped-policy';
export const AssetTransferInputSchema = z.object({
  operationId: z.uuid(),
  storagePolicyId: z.string().min(1).max(100),
}).strict();
export const AssetShareInputSchema = z.object({
  baseRevision: z.number().int().positive(),
  shared: z.boolean(),
}).strict();
export const AssetRescanInputSchema = z.object({
  operationId: z.uuid(),
  baseRevision: z.number().int().positive(),
  basePolicyRevision: z.number().int().positive(),
}).strict();
export const AssetScanRetryInputSchema = z.object({
  operationId: z.uuid(),
  baseRevision: z.number().int().positive(),
  basePolicyRevision: z.number().int().positive(),
}).strict();

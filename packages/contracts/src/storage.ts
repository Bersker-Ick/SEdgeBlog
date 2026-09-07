import { z } from 'zod';
import { isPublicHttpUrl } from './urls.ts';
export const StorageDriverSchema = z.enum(['oss', 'cos', 's3', 'local-bundle']);
export type StorageDriver = z.infer<typeof StorageDriverSchema>;
export const StorageRoleSchema = z.enum(['owner', 'admin', 'editor', 'author']);
export const StorageConfigSchema = z
  .object({
    bucket: z.string().trim().max(200).default(''),
    region: z.string().trim().max(100).default(''),
    endpoint: z.string().trim().max(1000).default(''),
    publicBaseUrl: z.string().trim().max(1000).default(''),
    prefix: z.string().trim().max(240).default('sedge'),
    forcePathStyle: z.boolean().default(false),
    credentialRef: z.string().trim().max(100).default(''),
  })
  .strict();
export type StorageConfig = z.infer<typeof StorageConfigSchema>;
export const StorageCredentialsSchema = z
  .object({
    accessKeyId: z.string().min(1).max(500),
    secretAccessKey: z.string().min(1).max(1000),
    sessionToken: z.string().max(10000).optional(),
  })
  .strict();
export type StorageCredentials = z.infer<typeof StorageCredentialsSchema>;
export const StoragePolicyInputSchema = z
  .object({
    operationId: z.uuid(),
    name: z.string().trim().min(1).max(100),
    driver: StorageDriverSchema,
    config: StorageConfigSchema.default(() => StorageConfigSchema.parse({})),
    allowedRoles: z
      .array(StorageRoleSchema)
      .min(1)
      .default(['owner', 'admin', 'editor', 'author']),
    allowedKinds: z
      .array(z.enum(['image', 'audio', 'video', 'pdf']))
      .min(1)
      .default(['image', 'audio', 'video', 'pdf']),
    enabled: z.boolean().default(true),
    credentials: StorageCredentialsSchema.optional(),
  })
  .strict();
export type StoragePolicyInput = z.infer<typeof StoragePolicyInputSchema>;
export const StoragePolicyPatchSchema = StoragePolicyInputSchema.omit({
  driver: true,
}).extend({
  baseRevision: z.number().int().positive(),
});
export type StoragePolicyPatch = z.infer<typeof StoragePolicyPatchSchema>;
export interface StoragePolicyView {
  id: string;
  name: string;
  driver: StorageDriver;
  revision: number;
  enabled: boolean;
  isDefault: boolean;
  allowedRoles: Array<z.infer<typeof StorageRoleSchema>>;
  allowedKinds: Array<'image' | 'audio' | 'video' | 'pdf'>;
  credentialsConfigured: boolean;
  requiresWriteProbe?: boolean;
  config?: StorageConfig;
  canUse: boolean;
}
export interface StoragePolicyPage {
  items: StoragePolicyView[];
  defaultPolicyId: string | null;
  canManage: boolean;
}
export interface StoragePolicyBinding {
  policyId: string;
  policyRevision: number;
  driver: StorageDriver;
  identity: string;
}
export interface BundledAssetFile {
  path: string;
  sourcePath?: string;
  sha256: string;
  size: number;
  mime: string;
  sourceId: string;
  versionId: string;
  fileId: string;
}
export interface DeploymentCapacityIssue {
  code: string;
  severity: 'warning' | 'error';
  message: string;
  path?: string;
  actual?: number;
  limit?: number;
}
export interface DeploymentCapacityReport {
  stage?: 'input' | 'artifact';
  targetId: string;
  provider: string;
  artifactSha256: string;
  fingerprint: string;
  checkedAt: string;
  policyVersion: string;
  totalBytes: number;
  fileCount: number;
  largestFile: { path: string; bytes: number } | null;
  issues: DeploymentCapacityIssue[];
  blocked: boolean;
  needsAcknowledgement: boolean;
}

export const isBundledMediaUrl = (value: string) =>
  /^\/_media\/[a-f0-9-]{36}\/(?:pdf\/)?[a-f0-9-]{36}\.(?:png|jpe?g|gif|webp|avif|mp3|m4a|ogg|oga|opus|wav|mp4|webm|pdf)$/.test(
    value,
  );
/** Resolve only this site's reserved media namespace. Query/fragment stay in authored URLs. */
export function bundledMediaReferencePath(
  value: string,
  siteUrl?: string,
): string | null {
  if (value.startsWith('/_media/')) return value.split(/[?#]/, 1)[0]!;
  if (!siteUrl || !/^(?:https?:)?\/\//i.test(value)) return null;
  try {
    const site = new URL(siteUrl),
      url = new URL(value, site);
    if (
      !['http:', 'https:'].includes(site.protocol) ||
      url.origin !== site.origin ||
      url.username ||
      url.password
    )
      return null;
    return url.pathname.startsWith('/_media/') ? url.pathname : null;
  } catch {
    return null;
  }
}
export const isBundledMediaReference = (value: string) => {
  const path = bundledMediaReferencePath(value);
  return path !== null && isBundledMediaUrl(path);
};
export const MediaUrlSchema = z
  .string()
  .max(2000)
  .refine(
    (value) => isBundledMediaReference(value) || isPublicHttpUrl(value),
    '请输入媒体地址',
  );

export const StorageDefaultInputSchema = z
  .object({ operationId: z.uuid(), baseRevision: z.number().int().positive() })
  .strict();
export const StorageProbeInputSchema = z
  .object({ operationId: z.uuid(), mode: z.enum(['read', 'write']) })
  .strict();

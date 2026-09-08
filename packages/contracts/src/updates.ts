import { z } from 'zod';

const id = z.string().min(1).max(160).regex(/^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$/);
const digest = z.string().regex(/^[a-f0-9]{64}$/);
const operationId = z.string().uuid();
const revision = z.number().int().positive();
const bytes = z.number().int().nonnegative().max(Number.MAX_SAFE_INTEGER);
const url = z.string().min(9).max(2048).regex(/^https:\/\/[^\s?#@\\]+$/);
export const UpdateReleaseKindSchema = z.enum(['system', 'theme', 'updater']);
export const UpdateRepairActionSchema = z.enum(['retry-download', 'reconcile-update', 'cleanup-operation-staging', 'resume-precommit-recovery', 'rollback-compatible-program']);
export const UpdateEndpointSchema = z.object({
  id, kind: z.enum(['github-native', 'github-prefix', 'sedge-static-v1']), baseUrl: url,
  redirectOrigins: z.array(url).max(10).default([]), credentialRef: id.optional(),
}).strict();
export const UpdateImageEndpointSchema = z.object({
  id, registryOrigin: url,
  repositoryMappings: z.array(z.object({ logical: z.string().min(1).max(300), physical: z.string().min(1).max(300) }).strict()).min(1).max(30),
  credentialRef: id.optional(), tokenOrigins: z.array(url).max(10).default([]),
}).strict();
export const UpdateSourceProfileSchema = z.object({
  id, name: z.string().trim().min(1).max(100), revision,
  mode: z.enum(['github-native', 'github-prefix', 'sedge-static-v1']), publisherId: id, enabled: z.boolean(),
  metadata: z.array(UpdateEndpointSchema).min(1).max(3),
  artifacts: z.array(UpdateEndpointSchema).min(1).max(3),
  images: z.array(UpdateImageEndpointSchema).max(3),
  policy: z.object({ allowGithubFallback: z.boolean().default(false), timeoutSeconds: z.number().int().min(5).max(300).default(30), maxDownloadBytes: bytes, maxProbeBytes: bytes }).strict(),
}).strict();
export const UpdatePolicySchema = z.object({
  revision, enabled: z.boolean(), channel: id, checkIntervalHours: z.number().int().min(1).max(168).default(24),
  autoDownload: z.boolean().default(false), installMode: z.literal('manual').default('manual'),
  maxDownloadBytes: bytes, maxCacheBytes: bytes, bytesPerSecond: bytes,
}).strict();
export const UpdateCheckInputSchema = z.object({ operationId }).strict();
export const UpdatePolicyInputSchema = z.object({ operationId, baseRevision: revision, policy: UpdatePolicySchema }).strict();
export const UpdatePlanInputSchema = z.object({ operationId, releaseId: id, baseGeneration: id, sourceProfileRevision: revision }).strict();
export const UpdateExecuteInputSchema = z.object({ operationId, planId: operationId, digest }).strict();
export const UpdateOperationInputSchema = z.object({ operationId }).strict();
export const UpdateCancelInputSchema = z.object({ operationId, baseRevision: revision }).strict();
export const UpdateAnalyzeInputSchema = z.object({ releaseId: id.optional() }).strict();
export const UpdateSourceProbeInputSchema = z.object({ operationId, profileId: id.optional(), revision: revision.optional(), candidate: UpdateSourceProfileSchema.optional(), maxProbeBytes: bytes }).strict();
export const UpdateSourcePlanInputSchema = z.object({ operationId, baseRevision: revision, candidate: UpdateSourceProfileSchema, probeId: operationId.optional() }).strict();
export const UpdateRecoveryPlanInputSchema = z.object({ operationId, failedOperationId: operationId, mode: z.enum(['resume-precommit-recovery', 'rollback-compatible-program', 'restore-checkpoint']) }).strict();
export const UpdateRecoverInputSchema = z.object({ operationId, recoveryPlanId: operationId, digest }).strict();
export const UpdateDownloadInputSchema = z.object({ operationId, releaseId: id, manifestDigest: digest, sourceProfileRevision: revision }).strict();
export const UpdateRepairPlanInputSchema = z.object({ operationId, diagnosticId: operationId, evidenceDigest: digest, action: UpdateRepairActionSchema, hostOperationId: operationId }).strict();
export const ThemeUpdatePlanInputSchema = z.object({ operationId, themeId: id, releaseId: id, sourcePackageDigest: digest, sourceConfigRevision: z.number().int().nonnegative(), sourceProfileRevision: revision }).strict();
export const ThemeUpdateAnalyzeInputSchema = z.object({ releaseId: id, themeId: id }).strict();
export const UpdateProgressGrantInputSchema = z.object({ agentPlanId: operationId.optional(), hostOperationId: operationId.optional() }).strict();
export const AgentUpdateScopeSchema = z.object({
  sourceIds: z.array(id).max(10), releaseKinds: z.array(UpdateReleaseKindSchema).max(3), channels: z.array(id).max(10),
  maxDownloadBytes: bytes, maxProbeBytes: bytes, allowedRepairActions: z.array(UpdateRepairActionSchema).max(5),
}).strict();
export const UpdateObjectSchema = z.object({ assetId: z.string().regex(/^[0-9]+$/), length: bytes, sha256: digest }).strict();
export const SignedUpdateObjectSchema = UpdateObjectSchema.extend({ signature: UpdateObjectSchema }).strict();
export const UpdateReleaseDescriptorSchema = z.object({
  schemaVersion: z.literal(1), kind: UpdateReleaseKindSchema, releaseId: id,
  version: z.string().regex(/^\d+\.\d+\.\d+(?:-rc\.\d+)?$/), channel: id,
  repositoryId: z.string().regex(/^[0-9]+$/), repository: z.string().min(3).max(300),
  commit: z.string().regex(/^[a-f0-9]{40}$/), tag: z.string().min(1).max(200),
  publishedAt: z.string().datetime(), status: z.enum(['available', 'revoked']), replaces: z.array(id).max(30).default([]),
  manifest: SignedUpdateObjectSchema, changes: z.string().max(30000), risk: z.string().max(10000),
  compatibility: z.object({ fromVersions: z.array(z.string().max(100)).max(100), minUpdater: z.string().max(100), minInstaller: z.string().max(100), platforms: z.array(z.enum(['linux/amd64', 'linux/arm64'])).max(2), maintenance: z.string().max(2000) }).strict(),
  support: z.object({ endsAt: z.string().datetime().optional(), replacement: id.optional() }).strict(),
}).strict();
export type UpdateSourceProfile = z.infer<typeof UpdateSourceProfileSchema>;
export type UpdatePolicy = z.infer<typeof UpdatePolicySchema>;
export type UpdateReleaseDescriptor = z.infer<typeof UpdateReleaseDescriptorSchema>;
export type AgentUpdateScope = z.infer<typeof AgentUpdateScopeSchema>;
export type UpdateCheck = { id: string; label: string; state: 'ok' | 'warning' | 'error'; message: string };
export type UpdateOperation = { operationId: string; kind: string; releaseId: string; phase: string; sequence: number; createdAt: string; updatedAt: string; error?: {code: string; message: string}; checks: UpdateCheck[]; result?: Record<string, unknown>; recoveryActions: string[] };
export type UpdatePlan = { planId: string; digest: string; releaseId: string; version: string; baseGeneration: string; sourceProfileRevision: number; expiresAt: string; blockers: string[]; changes: string; backupImpact: string; maintenance: string };
export type SourceProbeResult = { probeId: string; profileRevision: number; publisherId: string; observedAt: string; expiresAt: string; checks: UpdateCheck[]; downloadedBytes: number; elapsedMs: number };
export type UpdateStatus = { managed: boolean; enabled: boolean; current: {version: string; generation: string; platform: string}; policy?: UpdatePolicy; sourceProfile?: UpdateSourceProfile; sourceProfileRevision?: number; lastCheckedAt?: string; releases: UpdateReleaseDescriptor[]; activeOperation?: UpdateOperation; blockers: string[] };
export type ThemeUpdateRelease = UpdateReleaseDescriptor & {themeId: string; packageDigest: string; compatible: boolean; blockers: string[]; sourceProfileRevision: number};

export type UpdateSourceList = {profiles: UpdateSourceProfile[]; activeRevision: number; probes: SourceProbeResult[]};
export type SourceChangePlan = UpdatePlan & {impact?: string};
const ociDigest = z.string().regex(/^sha256:[a-f0-9]{64}$/);
export const UpdateArtifactSchema = z.object({name: id, sha256: digest, length: bytes, assetId: z.string().regex(/^[0-9]+$/), signatureSha256: digest, signatureLength: bytes, signatureAssetId: z.string().regex(/^[0-9]+$/), keyId: id}).strict();
export const UpdateImagePlatformSchema = z.object({manifestDigest: ociDigest, configDigest: ociDigest, runtimeDigest: z.string().min(1).max(200), executorDigest: z.string().min(1).max(200), downloadBytes: bytes, expandedBytes: bytes}).strict();
export const UpdateImageSchema = z.object({role: z.enum(['core','runner','executor','media','upload']), repository: z.string().min(1).max(300), indexDigest: ociDigest, platforms: z.record(z.string(),UpdateImagePlatformSchema), signature: UpdateArtifactSchema}).strict();
export const UpdateMigrationSpecSchema = z.object({from: z.number().int().nonnegative(), to: z.number().int().nonnegative(), fromFingerprint: digest, toFingerprint: digest}).strict();
export const UpdateReleaseManifestSchema = z.object({
 schemaVersion: z.literal(1), releaseId: id, kind: UpdateReleaseKindSchema, version: z.string().regex(/^\d+\.\d+\.\d+(?:-rc\.\d+)?$/), channel: id, publisherId: id, repositoryId: z.string().regex(/^[0-9]+$/),
 changes: z.array(z.string().max(5000)).max(100), platforms: z.array(z.enum(['linux/amd64','linux/arm64'])).min(1).max(2), fromVersions: z.array(z.string().max(100)).max(100),
 schemaMin: z.number().int().nonnegative(), schemaMax: z.number().int().nonnegative(), targetSchema: z.number().int().nonnegative(), revoked: z.boolean(), migration: z.boolean(), minUpdaterVersion: z.string().max(100),
 artifacts: z.array(UpdateArtifactSchema).max(100), images: z.array(UpdateImageSchema).max(5), runtimeDigest: z.string().max(200), executorDigest: z.string().max(200), themeId: id.optional(), packageDigest: digest.optional(),
 databaseMigration: UpdateMigrationSpecSchema, configurationMigration: UpdateMigrationSpecSchema, rollbackVersions: z.array(z.string().max(100)).max(100),
 runtimeBindings: z.record(z.string(),z.object({protocolVersion: z.string().max(100),runtimeDigest: z.string().max(200),executorDigest: z.string().max(200),themeSdkVersion: z.string().max(100),historicalBuild: z.boolean().optional()}).strict()),
 requirements: z.object({minDockerVersion:z.string().max(100),minComposeVersion:z.string().max(100),memoryBytes:bytes,diskBytes:bytes,inodes:bytes}).strict(),
}).strict();

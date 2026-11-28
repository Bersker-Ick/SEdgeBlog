import { z } from 'zod';

/**
 * Windows local builder contract. The device channel is a separate transport
 * for the existing build input/output contract: the core freezes the bundle,
 * the device builds it, and the core revalidates the uploaded zip.
 *
 * Request schemas are exported so the Go core validates the exact same shape
 * through the generated contract bindings. Response types are interfaces: the
 * device never sends them back, so they are not parsed server-side.
 */

const digest = z.string().regex(/^[a-f0-9]{64}$/);
const commit = z.string().regex(/^[a-f0-9]{7,64}$/);

// The exact 32-character length is enforced by the pairing handler. The schema
// keeps the character set and a bound so generated contract vectors stay stable.
export const BuilderPairRequestSchema = z
  .object({
    code: z.string().regex(/^[A-Za-z0-9]{16,64}$/),
    name: z.string().min(1).max(64),
    commit,
    nodeVersion: z.string().regex(/^\d+\.\d+\.\d+$/),
    platform: z.enum(['win32', 'linux', 'darwin']),
    arch: z.enum(['x64', 'arm64']),
    runtimeDigest: digest,
    sourceManifestSha256: digest,
  })
  .strict();

export const BuilderHeartbeatSchema = z
  .object({
    commit,
    runtimeDigest: digest,
    busy: z.boolean(),
  })
  .strict();

export const BuilderClaimSchema = z
  .object({ waitSeconds: z.number().int().min(0).max(50).default(0) })
  .strict();

export const BuilderFailSchema = z
  .object({
    code: z.string().min(1).max(64),
    message: z.string().min(1).max(2000),
    log: z.string().max(1000000).default(''),
  })
  .strict();

export type BuilderDeviceStatus =
  | 'online'
  | 'offline'
  | 'drifted'
  | 'revoked';

export type BuilderTaskState =
  | 'queued'
  | 'claimed'
  | 'uploaded'
  | 'verified'
  | 'failed'
  | 'expired'
  | 'cancelled';

export interface BuilderDevice {
  id: string;
  name: string;
  commit: string;
  platform: string;
  arch: string;
  nodeVersion: string;
  runtimeDigestPrefix: string;
  sourceManifestPrefix: string;
  status: BuilderDeviceStatus;
  lastSeenAt: string;
  currentTask: { id: string; releaseId: string; state: BuilderTaskState } | null;
  createdAt: string;
}

export interface BuilderTaskFile {
  name: 'bundle.json' | 'theme.zip';
  size: number;
  sha256: string;
}

export interface BuilderTask {
  id: string;
  kind: 'build';
  releaseId: string;
  generation: number;
  bundleSha256: string;
  themePackageDigest: string;
  runtimeDigest: string;
  input: { files: BuilderTaskFile[] };
  attempt: number;
  leaseExpiresAt: string;
}

export interface BuilderTaskSummary {
  id: string;
  releaseId: string;
  generation: number;
  state: BuilderTaskState;
  attempt: number;
  deviceName: string;
  createdAt: string;
  updatedAt: string;
  errorCode: string;
  errorMessage: string;
}

export interface BuilderPairResponse {
  deviceId: string;
  token: string;
  serverCommit: string;
  serverNodeVersion: string;
}

export interface BuilderHeartbeatResponse {
  state: 'online' | 'drifted';
  pendingTasks: number;
  serverTime: string;
  serverCommit: string;
}

export interface BuilderClaimResponse {
  task: BuilderTask;
}

export interface BuilderResultResponse {
  state: 'verified';
}

export interface BuilderFailResponse {
  state: BuilderTaskState;
}

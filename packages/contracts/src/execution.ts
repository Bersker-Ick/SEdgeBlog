/** The v2 controller owns task identities and blob transport. Credentials and
 * arbitrary commands, host paths, mounts and image references are not inputs. */
export interface ExecutionRequest {
  schemaVersion: 2;
  instanceId: string;
  executionEpoch: string;
  jobId: string;
  attempt: number;
  fence: number;
  kind: string;
  inputDigest: string;
  executorDigest: string;
  resourceRevision: string;
  /** Upload only. Immutable refs; credential bytes use a separate task channel. */
  uploadPolicyRef?: string;
  secretRef?: string;
}
export type ExecutionState =
  | 'queued' | 'creating' | 'running' | 'succeeded'
  | 'failed' | 'cancelled' | 'unknown';
export interface ExecutorOutputHeader {
  schemaVersion: 2;
  size: number;
  sha256: string;
}
/** One UTF-8 JSON line, then the exact concatenated file bytes in listed order.
 * Each name is a fixed role in the selected executor, never a filesystem path. */
export interface ExecutorInputManifest {
  schemaVersion: 2;
  kind: 'build' | 'render' | 'theme-inspect' | 'image' | 'inspect' | 'scan' | 'upload';
  files: { name: 'bundle.json' | 'theme.zip' | 'render.json' | 'image.json' | 'inspect.json' | 'scan.json' | 'source.bin' | 'upload.json' | 'artifact.zip'; size: number; sha256: string }[];
}

export interface ImageExecutorResult {
  processorVersion: string;
  width: number;
  height: number;
  animated: boolean;
  peakRssKiB: number;
  files: { name: string; role: string; mime: string; width: number | null; height: number | null; size: number; sha256: string }[];
}
export interface AssetInspectionResult {
  mime: string;
  ext: string;
  playable: boolean;
  width: number | null;
  height: number | null;
  peakRssKiB: number;
}
export interface AntivirusExecutorResult {
  state: 'clean' | 'rejected' | 'unavailable';
  version: string;
  message: string;
  peakRssKiB: number;
}

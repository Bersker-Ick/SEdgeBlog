import { readFileSync, statSync } from 'node:fs';
import { resolve } from 'node:path';
type TargetCache = {
  path: string;
  mtimeMs: number;
  size: number;
  ids: string[];
};
let cached: TargetCache | undefined;
export function deploymentTargets(): string[] {
  const config = process.env.SEDGE_TARGETS_FILE;
  if (!config) {
    cached = undefined;
    return [];
  }
  const path = resolve(config);
  try {
    const stats = statSync(path);
    if (
      cached &&
      cached.path === path &&
      cached.mtimeMs === stats.mtimeMs &&
      cached.size === stats.size
    )
      return [...cached.ids];
    const parsed = JSON.parse(readFileSync(path, 'utf8'));
    if (!Array.isArray(parsed))
      throw new Error('SEDGE_TARGETS_FILE must contain an array');
    cached = {
      path,
      mtimeMs: stats.mtimeMs,
      size: stats.size,
      ids: parsed.map((t) => String(t.id)),
    };
  } catch (error) {
    // A manual deployment must not silently lose configured targets. Keep the
    // last valid list and report the failure; an unusable first read still throws.
    if (cached && cached.path === path) {
      console.error(
        JSON.stringify({
          event: 'deployment_targets_unavailable',
          path,
          kind: error instanceof Error ? error.name : 'Unknown',
        }),
      );
      return [...cached.ids];
    }
    throw error;
  }
  return [...cached!.ids];
}
export function loadLocalEnv() {
  // Explicit opt-in path: production injects environment or mounted secrets.
  const path = process.env.SEDGE_ENV_FILE;
  if (path) process.loadEnvFile(path);
}

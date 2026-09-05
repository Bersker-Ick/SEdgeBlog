import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
export function deploymentTargets(): string[] {
  const config = process.env.SEDGE_TARGETS_FILE;
  if (!config) return [];
  const parsed = JSON.parse(readFileSync(resolve(config), 'utf8'));
  if (!Array.isArray(parsed))
    throw new Error('SEDGE_TARGETS_FILE must contain an array');
  return parsed.map((t) => String(t.id));
}
export function loadLocalEnv() {
  // Explicit opt-in path: production injects environment or mounted secrets.
  const path = process.env.SEDGE_ENV_FILE;
  if (path) process.loadEnvFile(path);
}

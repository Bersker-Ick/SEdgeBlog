import { fileURLToPath } from 'node:url';
import { dirname, join, resolve } from 'node:path';

export const suiteDirectory = resolve(
  dirname(fileURLToPath(import.meta.url)),
  '..',
);
export const repositoryRoot = resolve(suiteDirectory, '..', '..');

// Everything the suite writes stays under .local/, which the repository already
// ignores. Traces, screenshots and the machine-readable summary must never be
// candidates for a commit, and must never sit next to tracked sources.
export const artifactsRoot = process.env.SEDGE_E2E_ARTIFACTS
  ? resolve(process.env.SEDGE_E2E_ARTIFACTS)
  : join(repositoryRoot, '.local', 'e2e-artifacts');
export const runtimeRoot = process.env.SEDGE_E2E_RUNTIME
  ? resolve(process.env.SEDGE_E2E_RUNTIME)
  : join(repositoryRoot, '.local', 'e2e-runtime');
export const summaryPath = join(artifactsRoot, 'summary.json');

const number = (name: string, fallback: number) => {
  const raw = process.env[name];
  if (!raw) return fallback;
  const value = Number.parseInt(raw, 10);
  if (!Number.isSafeInteger(value) || value <= 0)
    throw new Error(`${name} must be a positive integer`);
  return value;
};

// The core keeps the default dev origins (localhost:3000 / 127.0.0.1:5173) that
// apps/server/src/app.ts and apps/admin/vite.config.ts already allow, so the
// suite boots exactly the two commands the repository documents.
export const corePort = number('SEDGE_E2E_CORE_PORT', 3000);
export const adminPort = number('SEDGE_E2E_ADMIN_PORT', 5173);
export const coreOrigin = `http://localhost:${corePort}`;
export const adminOrigin = `http://localhost:${adminPort}`;

// Synthetic throwaway credentials. They exist only inside the disposable
// database under .local/ and are never reused outside this suite.
export const ownerUsername = process.env.SEDGE_E2E_USERNAME || 'e2e-owner';
export const ownerPassword =
  process.env.SEDGE_E2E_PASSWORD || 'e2e-synthetic-password-2026';
export const ownerOrigin = adminOrigin;

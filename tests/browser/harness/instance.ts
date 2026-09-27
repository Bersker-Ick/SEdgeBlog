import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { openDb } from '../../../apps/server/src/db.ts';
import { passwordHash } from '../../../apps/server/src/auth.ts';
import { initAuthorization } from '../../../apps/server/src/authorization.ts';
import {
  ownerPassword,
  ownerUsername,
  repositoryRoot,
  runtimeRoot,
} from './paths.ts';

export const databasePath = join(runtimeRoot, 'blog.sqlite');
export const dataPath = join(runtimeRoot, 'data');

export const instanceEnvironment = () => ({
  SEDGE_DB: databasePath,
  SEDGE_DATA_DIR: dataPath,
  // The background worker would race the suite for the same SQLite file and
  // publish nothing the browser journeys read.
  SEDGE_DISABLE_WORKER: '1',
  SEDGE_CODE_ROOT: repositoryRoot,
});

// Storage, cloud and mail variables must not leak in from a developer's shell:
// the suite talks to loopback only and must never reach a real bucket or a
// production instance. The deny list mirrors tests/installation-console-smoke.py.
const denied = [
  'SEDGE_',
  'OSS_',
  'AWS_',
  'CLOUDFLARE_',
  'EDGEONE_',
  'COS_',
  'TENCENT_',
  'SMTP_',
  'ALLOWED_ORIGINS',
  'TRUST_PROXY',
];

export const cleanEnvironment = (extra: Record<string, string> = {}) => {
  const out: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (denied.some((prefix) => key.startsWith(prefix))) continue;
    if (value !== undefined) out[key] = value;
  }
  for (const [key, value] of Object.entries({
    NODE_ENV: 'test',
    ...instanceEnvironment(),
    ...extra,
  }))
    out[key] = value;
  return out;
};

/**
 * First-account bootstrap, identical to the existing API regression fixtures
 * (tests/core.test.ts, tests/collaboration.test.ts): open the real schema, hash
 * a synthetic password with the real hasher, insert the single admin, then let
 * the real authorization initializer promote it to owner. It is safe to run
 * whether or not the core has already opened the file, because the Playwright
 * web server and the global setup have no guaranteed order.
 */
export async function seedInstance() {
  await mkdir(dataPath, { recursive: true, mode: 0o700 });
  const db = openDb(databasePath);
  try {
    const existing = db
      .prepare('SELECT 1 FROM admins WHERE username=?')
      .get(ownerUsername) as unknown;
    if (!existing) {
      db.prepare('INSERT INTO admins VALUES(?,?)').run(
        ownerUsername,
        await passwordHash(ownerPassword),
      );
      initAuthorization(db);
    }
    const owner = db
      .prepare(
        "SELECT a.id id FROM account_ids a JOIN account_profiles p ON p.account_id=a.id WHERE a.username=? AND p.role='owner'",
      )
      .get(ownerUsername) as { id: string } | undefined;
    if (!owner)
      throw new Error(
        'the seeded account was not promoted to owner; the browser journeys need owner capabilities',
      );
    return { databasePath, dataPath, accountId: owner.id };
  } finally {
    db.close();
  }
}

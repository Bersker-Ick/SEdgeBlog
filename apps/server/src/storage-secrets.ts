import {
  readFileSync,
  writeFileSync,
  mkdirSync,
  renameSync,
  openSync,
  closeSync,
  unlinkSync,
  lstatSync,
  realpathSync,
  fsyncSync,
} from 'node:fs';
import { resolve, dirname, relative, isAbsolute } from 'node:path';
import { createHash, randomUUID } from 'node:crypto';
import {
  StorageCredentialsSchema,
  type StorageCredentials,
} from '@sedge/contracts';
import type { Db } from './db.ts';
import { openSecret, sealSecret } from './security.ts';
import { fail } from './errors.ts';
type SecretStore = Record<string, { encrypted: string; keyId: string }>;
const unavailable = () =>
  fail(503, 'STORAGE_SECRET_UNAVAILABLE', '存储凭据不可用，请管理员重新绑定');
const contains = (parent: string, child: string) => {
  const p = relative(parent, child);
  return !p || (!p.startsWith('..') && !isAbsolute(p));
};
function canonical(path: string): string {
  try {
    return realpathSync(path);
  } catch {
    const parent = dirname(path);
    return parent === path
      ? path
      : resolve(canonical(parent), relative(parent, path));
  }
}
export function storageSecretsPath(db: Db) {
  const data = canonical(
    dirname(
      resolve(
        db.name === ':memory:'
          ? process.env.SEDGE_DB || '.local/data/blog.sqlite'
          : db.name,
      ),
    ),
  );
  const file = resolve(
    process.env.SEDGE_STORAGE_SECRETS_FILE ||
      resolve(data, '..', 'keys', 'storage-secrets.json'),
  );
  const target = canonical(file);
  const assets = canonical(
    resolve(process.env.SEDGE_ASSET_ROOT || '.local/assets'),
  );
  if (contains(data, target) || contains(assets, target))
    fail(503, 'STORAGE_SECRET_PATH', '存储凭据文件必须位于数据和素材目录之外');
  try {
    if (lstatSync(file).isSymbolicLink()) unavailable();
  } catch (e: any) {
    if (e.code !== 'ENOENT') throw e;
  }
  return file;
}
function readStore(file: string): SecretStore {
  try {
    return JSON.parse(readFileSync(file, 'utf8'));
  } catch (e: any) {
    if (e.code === 'ENOENT') return {};
    return unavailable();
  }
}
export function saveStorageCredentials(
  db: Db,
  credentials: StorageCredentials,
): string {
  const value = StorageCredentialsSchema.parse(credentials),
    ref = `file:${randomUUID()}`;
  let sealed;
  try {
    sealed = sealSecret(ref, 'storage', JSON.stringify(value));
  } catch {
    return unavailable();
  }
  const file = storageSecretsPath(db);
  mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
  const lock = `${file}.lock`;
  let fd: number;
  try {
    fd = openSync(lock, 'wx', 0o600);
  } catch {
    return fail(409, 'STORAGE_SECRET_BUSY', '存储凭据正在更新，请稍后重试');
  }
  const temp = `${file}.${randomUUID()}.tmp`;
  try {
    const store = readStore(file);
    store[ref] = sealed;
    writeFileSync(temp, JSON.stringify(store), { mode: 0o600, flag: 'wx' });
    const tempFd = openSync(temp, 'r');
    try {
      fsyncSync(tempFd);
    } finally {
      closeSync(tempFd);
    }
    renameSync(temp, file);
    const dirFd = openSync(dirname(file), 'r');
    try {
      fsyncSync(dirFd);
    } finally {
      closeSync(dirFd);
    }
  } finally {
    closeSync(fd);
    unlinkSync(lock);
    try {
      unlinkSync(temp);
    } catch {}
  }
  return ref;
}
export function storageCredentials(db: Db, ref: string): StorageCredentials {
  try {
    if (ref === 'env:legacy-oss')
      return StorageCredentialsSchema.parse({
        accessKeyId: process.env.OSS_ACCESS_KEY_ID,
        secretAccessKey: process.env.OSS_ACCESS_KEY_SECRET,
        ...(process.env.OSS_STS_TOKEN
          ? { sessionToken: process.env.OSS_STS_TOKEN }
          : {}),
      });
    if (/^env:[A-Z][A-Z0-9_]{0,79}$/.test(ref))
      return StorageCredentialsSchema.parse(
        JSON.parse(
          process.env[`SEDGE_STORAGE_CREDENTIALS_${ref.slice(4)}`] || 'null',
        ),
      );
    if (!/^file:[0-9a-f-]{36}$/.test(ref)) return unavailable();
    const entry = readStore(storageSecretsPath(db))[ref];
    if (!entry) return unavailable();
    return StorageCredentialsSchema.parse(
      JSON.parse(openSecret(ref, 'storage', entry.encrypted, entry.keyId)),
    );
  } catch {
    return unavailable();
  }
}
export function storageCredentialsAvailable(db: Db, ref: string): boolean {
  try {
    storageCredentials(db, ref);
    return true;
  } catch {
    return false;
  }
}

export function storageCredentialFingerprint(db: Db, ref: string): string {
  return createHash('sha256')
    .update(JSON.stringify(storageCredentials(db, ref)))
    .digest('hex');
}

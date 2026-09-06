import { scrypt, randomBytes, createHash, timingSafeEqual } from 'node:crypto';
import { promisify } from 'node:util';
import { type Db, now, uid } from './db.ts';
import { resolveActor } from './authorization.ts';
import { fail } from './errors.ts';
const derive = promisify(scrypt);
export function initAccounts(db: Db) {
  db.exec(
    'CREATE TABLE IF NOT EXISTS account_ids(username TEXT PRIMARY KEY REFERENCES admins(username) ON DELETE CASCADE, id TEXT NOT NULL UNIQUE)',
  );
}
export function accountId(db: Db, username: string) {
  const existing = db
    .prepare('SELECT id FROM account_ids WHERE username=?')
    .get(username) as { id: string } | undefined;
  if (existing) return existing.id;
  db.prepare('INSERT OR IGNORE INTO account_ids VALUES(?,?)').run(
    username,
    uid(),
  );
  return (
    db.prepare('SELECT id FROM account_ids WHERE username=?').get(username) as {
      id: string;
    }
  ).id;
}
export const hash = (text: string) =>
  createHash('sha256').update(text).digest('hex');
export async function passwordHash(password: string) {
  const salt = randomBytes(16).toString('hex');
  const key = (await derive(password, salt, 64)) as Buffer;
  return `scrypt:${salt}:${key.toString('hex')}`;
}
export async function verifyPassword(password: string, encoded: string) {
  const [, salt, value] = encoded.split(':');
  if (!salt || !value) return false;
  const key = (await derive(password, salt, 64)) as Buffer;
  const expected = Buffer.from(value, 'hex');
  return key.length === expected.length && timingSafeEqual(key, expected);
}
export function rateLimit(db: Db, key: string, limit: number, seconds: number) {
  db.transaction(() => {
    const current = Date.now();
    const row = db
      .prepare('SELECT count,expires_at FROM rate_limits WHERE key=?')
      .get(key) as { count: number; expires_at: number } | undefined;
    if (!row || row.expires_at <= current) {
      db.prepare('INSERT OR REPLACE INTO rate_limits VALUES(?,1,?)').run(
        key,
        current + seconds * 1000,
      );
      return;
    }
    if (row.count >= limit) fail(429, 'RATE_LIMIT', '操作过于频繁，请稍后再试');
    db.prepare('UPDATE rate_limits SET count=count+1 WHERE key=?').run(key);
  })();
}
export type Session = {
  username: string;
  csrfToken: string;
  accountId: string;
  tokenHash: string;
  authMethod: string;
  authTime: string;
  stepUpTime: string | null;
  securityVersion: number;
  permissionsVersion: number;
};
export function newSession(
  db: Db,
  username: string,
  authMethod = 'password',
  deviceLabel = 'unknown',
) {
  const actor = resolveActor(db, username);
  const token = randomBytes(32).toString('base64url'),
    csrfToken = randomBytes(32).toString('base64url');
  const tokenHash = hash(token),
    authTime = now();
  db.prepare('INSERT INTO sessions VALUES(?,?,?,?)').run(
    tokenHash,
    username,
    csrfToken,
    new Date(Date.now() + 86400_000).toISOString(),
  );
  const stepUpTime = authMethod === 'recovery' ? null : authTime;
  db.prepare('INSERT INTO session_security VALUES(?,?,?,?,?,?,?,?)').run(
    tokenHash,
    authMethod,
    authTime,
    stepUpTime,
    actor.securityVersion,
    actor.permissionsVersion,
    deviceLabel,
    actor.accountId,
  );
  return {
    token,
    username,
    csrfToken,
    accountId: actor.accountId,
    tokenHash,
    authMethod,
    authTime,
    stepUpTime,
    securityVersion: actor.securityVersion,
    permissionsVersion: actor.permissionsVersion,
  };
}
export function getSession(db: Db, token?: string): Session | null {
  if (!token || token.length > 100) return null;
  const tokenHash = hash(token);
  const row = db
    .prepare(
      'SELECT s.username,s.csrf,s.expires_at,x.* FROM sessions s JOIN session_security x ON x.token_hash=s.token_hash WHERE s.token_hash=?',
    )
    .get(tokenHash) as any;
  if (!row || row.expires_at <= now()) return null;
  try {
    const actor = resolveActor(db, row.username);
    if (
      actor.accountId !== row.account_id ||
      actor.securityVersion !== row.security_version ||
      actor.permissionsVersion !== row.permissions_version
    )
      return null;
    if (
      (
        db
          .prepare('SELECT restore_locked FROM security_state WHERE id=1')
          .get() as any
      )?.restore_locked
    )
      return null;
    return {
      username: row.username,
      csrfToken: row.csrf,
      accountId: actor.accountId,
      tokenHash,
      authMethod: row.auth_method,
      authTime: row.auth_time,
      stepUpTime: row.step_up_time,
      securityVersion: row.security_version,
      permissionsVersion: row.permissions_version,
    };
  } catch {
    return null;
  }
}
export function newVisitor(db: Db) {
  const token = randomBytes(32).toString('base64url');
  db.prepare('INSERT INTO visitors VALUES(?,?)').run(
    hash(token),
    new Date(Date.now() + 365 * 86400_000).toISOString(),
  );
  return token;
}
export function getActor(db: Db, token?: string) {
  if (!token || token.length > 100)
    fail(401, 'VISITOR_REQUIRED', '请重新建立访客身份后重试');
  const actor = hash(token);
  const row = db
    .prepare('SELECT expires_at FROM visitors WHERE token_hash=?')
    .get(actor) as { expires_at: string } | undefined;
  if (!row || row.expires_at < now())
    fail(401, 'VISITOR_REQUIRED', '访客身份已过期，请重新建立后重试');
  return actor;
}

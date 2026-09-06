import { scrypt, randomBytes, createHash, timingSafeEqual } from 'node:crypto';
import { promisify } from 'node:util';
import { type Db, now, uid } from './db.ts';
import { fail } from './errors.ts';
const derive = promisify(scrypt);
export function initAccounts(db: Db) {
  db.exec('CREATE TABLE IF NOT EXISTS account_ids(username TEXT PRIMARY KEY REFERENCES admins(username) ON DELETE CASCADE, id TEXT NOT NULL UNIQUE)');
}
function accountId(db: Db, username: string) {
  const existing = db.prepare('SELECT id FROM account_ids WHERE username=?').get(username) as {id:string} | undefined;
  if (existing) return existing.id;
  db.prepare('INSERT OR IGNORE INTO account_ids VALUES(?,?)').run(username, uid());
  return (db.prepare('SELECT id FROM account_ids WHERE username=?').get(username) as {id:string}).id;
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
export function newSession(db: Db, username: string) {
  if (!db.prepare('SELECT username FROM admins WHERE username=?').get(username))
    fail(401, 'ACCOUNT_MISSING', '账号不存在，请重新登录');
  const token = randomBytes(32).toString('base64url');
  const csrfToken = randomBytes(32).toString('base64url');
  db.prepare('INSERT INTO sessions VALUES(?,?,?,?)').run(
    hash(token),
    username,
    csrfToken,
    new Date(Date.now() + 86400_000).toISOString(),
  );
  return { token, username, csrfToken, accountId: accountId(db, username) };
}
export function getSession(db: Db, token?: string) {
  if (!token) return null;
  const row = db
    .prepare('SELECT username,csrf,expires_at FROM sessions WHERE token_hash=?')
    .get(hash(token)) as
    { username: string; csrf: string; expires_at: string } | undefined;
  return row && row.expires_at > now() && db.prepare('SELECT username FROM admins WHERE username=?').get(row.username)
    ? { username: row.username, csrfToken: row.csrf, accountId: accountId(db, row.username) }
    : null;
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

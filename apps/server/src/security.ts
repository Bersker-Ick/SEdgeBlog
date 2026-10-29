import {
  randomBytes,
  createCipheriv,
  createDecipheriv,
  createHash,
} from 'node:crypto';
import { readFileSync } from 'node:fs';
import { verifySync } from 'otplib';
import { type Db, now, uid } from './db.ts';
import { hash, type Session } from './auth.ts';
import { resolveActor } from './authorization.ts';
import { fail } from './errors.ts';

export function initSecurity(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS security_state(id INTEGER PRIMARY KEY CHECK(id=1),restore_locked INTEGER NOT NULL DEFAULT 0);
 INSERT OR IGNORE INTO security_state VALUES(1,0);
 CREATE TABLE IF NOT EXISTS auth_challenges(id TEXT PRIMARY KEY,purpose TEXT NOT NULL,account_id TEXT,expected TEXT NOT NULL,binding_hash TEXT NOT NULL,expires_at TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,consumed_at TEXT,security_version INTEGER,session_hash TEXT);
 CREATE TABLE IF NOT EXISTS account_totp(account_id TEXT PRIMARY KEY,encrypted_secret TEXT NOT NULL,key_id TEXT NOT NULL,last_accepted_step INTEGER NOT NULL DEFAULT -1,enabled_at TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS account_passkeys(credential_id TEXT PRIMARY KEY,account_id TEXT NOT NULL,public_key BLOB NOT NULL,counter INTEGER NOT NULL,transports TEXT NOT NULL,device_type TEXT NOT NULL,backed_up INTEGER NOT NULL,name TEXT NOT NULL,created_at TEXT NOT NULL,last_used_at TEXT);
 CREATE TABLE IF NOT EXISTS account_recovery_codes(account_id TEXT NOT NULL,code_hash TEXT UNIQUE NOT NULL,used_at TEXT);
 CREATE TABLE IF NOT EXISTS session_security(token_hash TEXT PRIMARY KEY REFERENCES sessions(token_hash) ON DELETE CASCADE,auth_method TEXT NOT NULL,auth_time TEXT NOT NULL,step_up_time TEXT,security_version INTEGER NOT NULL,permissions_version INTEGER NOT NULL,device_label TEXT NOT NULL,account_id TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS security_events(id TEXT PRIMARY KEY,account_id TEXT NOT NULL,event TEXT NOT NULL,occurred_at TEXT NOT NULL,coarse_network TEXT NOT NULL,browser_family TEXT NOT NULL,result TEXT NOT NULL,acknowledged_at TEXT);
 CREATE TABLE IF NOT EXISTS security_mail_jobs(id TEXT PRIMARY KEY,event_id TEXT UNIQUE NOT NULL,account_id TEXT NOT NULL,recipient TEXT NOT NULL,subject TEXT NOT NULL,body TEXT NOT NULL,state TEXT NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,error TEXT);
 CREATE INDEX IF NOT EXISTS security_events_account ON security_events(account_id,occurred_at);
 CREATE INDEX IF NOT EXISTS auth_challenges_expiry ON auth_challenges(expires_at);`);
  // Legacy sessions have no assurance record and intentionally require a fresh login.
  db.prepare(
    'DELETE FROM sessions WHERE token_hash NOT IN (SELECT token_hash FROM session_security)',
  ).run();
}
export function assertSecurityReady(db: Db) {
  if (
    (
      db
        .prepare('SELECT restore_locked FROM security_state WHERE id=1')
        .get() as any
    )?.restore_locked
  )
    fail(
      503,
      'SECURITY_RESTORE_CHECK',
      '备份恢复后需站点所有者在服务器完成登录方式检查',
    );
}
type Ring = { active: string; keys: Record<string, string> };
let ringCache: { path: string; revision: string; ring: Ring } | undefined;
function keyUnavailable(): never {
  return fail(
    503,
    'SECURITY_KEY_UNAVAILABLE',
    '动态口令密钥暂不可用，请使用通行密钥或联系站点所有者恢复',
  );
}
function parseRing(raw: string) {
  const ring = JSON.parse(raw) as Ring;
  if (
    !ring.active ||
    !ring.keys ||
    Object.entries(ring.keys).some(
      ([id, key]) =>
        !id ||
        typeof key !== 'string' ||
        Buffer.from(key, 'base64').length !== 32,
    ) ||
    !ring.keys[ring.active]
  )
    throw new Error();
  return ring;
}
function keyring(): Ring {
  const path = process.env.SEDGE_SECURITY_KEYRING_FILE;
  if (!path) return keyUnavailable();
  // 换路径立即失效，旧路径的密钥不得被新配置继续使用。
  if (ringCache && ringCache.path !== path) ringCache = undefined;
  try {
    // 修订版本按文件内容判定，不能用 mtime+size：同尺寸的密钥文件在同一时间戳
    // 刻度内被替换时两者都可能不变，缓存会把已撤销的密钥继续用下去。
    const raw = readFileSync(path);
    const revision = createHash('sha256').update(raw).digest('base64');
    if (ringCache && ringCache.revision === revision)
      return {
        active: ringCache.ring.active,
        keys: { ...ringCache.ring.keys },
      };
    const ring = parseRing(raw.toString('utf8'));
    ringCache = {
      path,
      revision,
      ring: { active: ring.active, keys: { ...ring.keys } },
    };
    return ring;
  } catch (error) {
    // 运维替换密钥文件期间短暂不可读时沿用上一份有效值并报告；日志不含密钥内容。
    if (ringCache) {
      console.error(
        JSON.stringify({
          event: 'security_keyring_unavailable',
          path,
          kind: error instanceof Error ? error.name : 'Unknown',
        }),
      );
      return {
        active: ringCache.ring.active,
        keys: { ...ringCache.ring.keys },
      };
    }
    return keyUnavailable();
  }
}
export function securityKeyAvailable() {
  try {
    keyring();
    return true;
  } catch {
    return false;
  }
}
export function sealSecret(account: string, purpose: string, secret: string) {
  const ring = keyring(),
    keyId = ring.active,
    iv = randomBytes(12),
    cipher = createCipheriv(
      'aes-256-gcm',
      Buffer.from(ring.keys[keyId], 'base64'),
      iv,
    );
  cipher.setAAD(Buffer.from(`${account}\0${purpose}\0${keyId}`));
  const encrypted = Buffer.concat([
    cipher.update(secret, 'utf8'),
    cipher.final(),
  ]);
  return {
    encrypted: [iv, cipher.getAuthTag(), encrypted]
      .map((x) => x.toString('base64url'))
      .join('.'),
    keyId,
  };
}
export function openSecret(
  account: string,
  purpose: string,
  encrypted: string,
  keyId: string,
) {
  const ring = keyring();
  try {
    const [iv, tag, body] = encrypted
      .split('.')
      .map((x) => Buffer.from(x, 'base64url'));
    const cipher = createDecipheriv(
      'aes-256-gcm',
      Buffer.from(ring.keys[keyId], 'base64'),
      iv,
    );
    cipher.setAAD(Buffer.from(`${account}\0${purpose}\0${keyId}`));
    cipher.setAuthTag(tag);
    return Buffer.concat([cipher.update(body), cipher.final()]).toString(
      'utf8',
    );
  } catch {
    return fail(
      503,
      'SECURITY_KEY_UNAVAILABLE',
      '动态口令密钥暂不可用，请使用通行密钥或联系站点所有者恢复',
    );
  }
}
export function rotateSecurityEncryption(db: Db) {
  return db.transaction(() => {
    const rows = db.prepare('SELECT * FROM account_totp').all() as any[];
    for (const row of rows) {
      const encrypted = sealSecret(
        row.account_id,
        'totp',
        openSecret(row.account_id, 'totp', row.encrypted_secret, row.key_id),
      );
      db.prepare(
        'UPDATE account_totp SET encrypted_secret=?,key_id=? WHERE account_id=?',
      ).run(encrypted.encrypted, encrypted.keyId, row.account_id);
    }
    return rows.length;
  })();
}
export function hasMfa(db: Db, id: string) {
  return !!db.prepare('SELECT 1 FROM account_totp WHERE account_id=?').get(id);
}
export function hasStrongFactor(db: Db, id: string) {
  return (
    hasMfa(db, id) ||
    !!db.prepare('SELECT 1 FROM account_passkeys WHERE account_id=?').get(id)
  );
}
export function isStepUpRoute(method: string, path: string) {
  if (['GET', 'HEAD', 'OPTIONS'].includes(method)) return false;
  const normalized = path.replace(/\/+$/, '') || '/';
  const prefixes = [
    '/api/admin/settings',
    '/api/admin/plugins',
    '/api/admin/feeds',
    '/api/admin/extension-jobs',
    '/api/admin/themes',
    '/api/admin/theme-previews',
    '/api/admin/analytics/settings',
    '/api/admin/moderation',
  ];
  if (
    prefixes.some(
      (prefix) => normalized === prefix || normalized.startsWith(`${prefix}/`),
    )
  )
    return true;
  return /^\/api\/admin\/contents\/[^/]+\/summarize$/.test(normalized);
}

export function requireStepUp(db: Db, session: Session) {
  const actor = resolveActor(db, session.username);
  const fresh = db
    .prepare(
      'SELECT x.* FROM session_security x JOIN sessions s ON s.token_hash=x.token_hash WHERE x.token_hash=? AND s.expires_at>?',
    )
    .get(session.tokenHash, now()) as any;
  if (
    !fresh ||
    actor.accountId !== session.accountId ||
    actor.securityVersion !== fresh.security_version ||
    actor.permissionsVersion !== fresh.permissions_version
  )
    fail(401, 'ACCOUNT_CHANGED', '账号已更新，请重新登录');
  if (
    !fresh.step_up_time ||
    !Number.isFinite(Date.parse(fresh.step_up_time)) ||
    Date.parse(fresh.step_up_time) > Date.now() ||
    Date.now() - Date.parse(fresh.step_up_time) > 300_000 ||
    (hasStrongFactor(db, actor.accountId) &&
      !['totp', 'passkey'].includes(fresh.auth_method))
  )
    fail(403, 'STEP_UP_REQUIRED', '请先验证当前登录方式，再进行此操作');
  return actor;
}
export function revokeSecurity(db: Db, id: string) {
  db.prepare(
    'UPDATE account_profiles SET security_version=security_version+1 WHERE account_id=?',
  ).run(id);
  db.prepare(
    'DELETE FROM sessions WHERE username IN (SELECT username FROM account_ids WHERE id=?)',
  ).run(id);
  db.prepare(
    "UPDATE security_mail_jobs SET state='cancelled',body='',updated_at=? WHERE state='queued' AND event_id IN (SELECT id FROM auth_challenges WHERE account_id=?)",
  ).run(now(), id);
  db.prepare('DELETE FROM auth_challenges WHERE account_id=?').run(id);
}
export function consumeTotp(db: Db, id: string, code: string) {
  const row = db
    .prepare('SELECT * FROM account_totp WHERE account_id=?')
    .get(id) as any;
  if (!row || !/^\d{6}$/.test(code))
    fail(400, 'AUTH_INVALID', '验证未通过，请检查后重试');
  const result = verifySync({
    secret: openSecret(id, 'totp', row.encrypted_secret, row.key_id),
    token: code,
    period: 30,
    digits: 6,
    epochTolerance: 30,
    afterTimeStep:
      row.last_accepted_step >= 0 ? row.last_accepted_step : undefined,
  });
  if (
    !result.valid ||
    !('timeStep' in result) ||
    !db
      .prepare(
        'UPDATE account_totp SET last_accepted_step=? WHERE account_id=? AND last_accepted_step<?',
      )
      .run(result.timeStep, id, result.timeStep).changes
  )
    fail(400, 'AUTH_INVALID', '验证未通过，请检查后重试');
}
export function rotateRecoveryCodes(db: Db, id: string) {
  db.prepare('DELETE FROM account_recovery_codes WHERE account_id=?').run(id);
  const codes = Array.from({ length: 10 }, () =>
    randomBytes(16)
      .toString('hex')
      .match(/.{1,8}/g)!
      .join('-'),
  );
  for (const code of codes)
    db.prepare('INSERT INTO account_recovery_codes VALUES(?,?,NULL)').run(
      id,
      hash(code.replaceAll('-', '').toLowerCase()),
    );
  return codes;
}
export function consumeRecoveryCode(db: Db, id: string, code: string) {
  if (
    !db
      .prepare(
        'UPDATE account_recovery_codes SET used_at=? WHERE account_id=? AND code_hash=? AND used_at IS NULL',
      )
      .run(now(), id, hash(code.replaceAll('-', '').toLowerCase())).changes
  )
    fail(400, 'AUTH_INVALID', '验证未通过，请检查后重试');
}
export function newChallenge(
  db: Db,
  purpose: string,
  account: string | null,
  expected: unknown,
  binding: string,
  sessionHash: string | null = null,
) {
  const id = uid(),
    expiresAt = new Date(Date.now() + 300_000).toISOString();
  const version = account
    ? (
        db
          .prepare(
            'SELECT security_version FROM account_profiles WHERE account_id=?',
          )
          .get(account) as any
      )?.security_version
    : null;
  db.prepare(
    'INSERT INTO auth_challenges(id,purpose,account_id,expected,binding_hash,expires_at,security_version,session_hash) VALUES(?,?,?,?,?,?,?,?)',
  ).run(
    id,
    purpose,
    account,
    JSON.stringify(expected),
    hash(binding),
    expiresAt,
    version,
    sessionHash,
  );
  return { challengeId: id, expiresAt };
}
export function challengeAttempt(
  db: Db,
  id: string,
  purpose: string,
  binding: string,
  sessionHash: string | null = null,
) {
  // Commit attempt before credential validation so failed transactions cannot erase attempts.
  const row = db
    .prepare('SELECT * FROM auth_challenges WHERE id=?')
    .get(id) as any;
  if (
    !row ||
    row.purpose !== purpose ||
    row.binding_hash !== hash(binding) ||
    row.session_hash !== sessionHash ||
    row.expires_at <= now() ||
    row.consumed_at ||
    row.attempts >= 5
  )
    fail(400, 'CHALLENGE_INVALID', '验证已过期或不可用，请重新开始');
  db.prepare('UPDATE auth_challenges SET attempts=attempts+1 WHERE id=?').run(
    id,
  );
  return row;
}
export function consumeChallenge(db: Db, row: any) {
  const current = db
    .prepare('SELECT * FROM auth_challenges WHERE id=?')
    .get(row.id) as any;
  if (!current || current.consumed_at || current.expires_at <= now())
    fail(400, 'CHALLENGE_INVALID', '验证已过期或已使用');
  if (row.account_id) {
    const account = db
      .prepare(
        'SELECT a.username,p.status,p.security_version FROM account_profiles p JOIN account_ids a ON a.id=p.account_id JOIN admins u ON u.username=a.username WHERE p.account_id=?',
      )
      .get(row.account_id) as any;
    if (
      !account ||
      account.status !== 'active' ||
      account.security_version !== row.security_version
    )
      fail(400, 'CHALLENGE_INVALID', '账号状态已改变，请重新登录');
    resolveActor(db, account.username);
  }
  if (
    !db
      .prepare(
        'UPDATE auth_challenges SET consumed_at=? WHERE id=? AND consumed_at IS NULL',
      )
      .run(now(), row.id).changes
  )
    fail(400, 'CHALLENGE_INVALID', '验证已使用');
}
export function securityEventTitle(event: string) {
  const labels: Record<string, string> = {
    new_device_login: '从新的浏览器或网络登录',
    failed_login_surge: '短时间内多次登录失败',
    totp_enabled: '启用或更换动态口令',
    totp_removed: '移除动态口令',
    passkey_added: '添加通行密钥',
    passkey_removed: '移除通行密钥',
    recovery_codes_changed: '重新生成恢复码',
    password_changed: '修改密码',
    offline_account_recovery: '在服务器恢复登录方式',
    restore_security_confirmed: '完成备份恢复后的安全检查',
  };
  return labels[event] || '账号安全设置已改变';
}
export function securityEvent(
  db: Db,
  account: string,
  event: string,
  result = 'success',
  network = 'direct',
  browser = 'unknown',
) {
  const id = uid();
  db.prepare('INSERT INTO security_events VALUES(?,?,?,?,?,?,?,NULL)').run(
    id,
    account,
    event,
    now(),
    network,
    browser,
    result,
  );
  const email = (
    db
      .prepare('SELECT verified_email FROM account_profiles WHERE account_id=?')
      .get(account) as any
  )?.verified_email;
  if (
    email &&
    !['email_verified', 'login_failed', 'login_success'].includes(event)
  )
    enqueueSecurityMail(
      db,
      id,
      account,
      email,
      'SEdgeBlog 账号安全提醒',
      `您的账号发生安全活动：${securityEventTitle(event)}\n时间：${now()}\n请登录工作台查看；如果不是您本人操作，请尽快更改登录方式。`,
    );
  return id;
}
export function enqueueSecurityMail(
  db: Db,
  eventId: string,
  account: string,
  to: string,
  subject: string,
  body: string,
) {
  const configured =
    !!process.env.SEDGE_SMTP_HOST && !!process.env.SEDGE_SMTP_FROM;
  db.prepare(
    'INSERT OR IGNORE INTO security_mail_jobs VALUES(?,?,?,?,?,?,?,?,?,NULL)',
  ).run(
    uid(),
    eventId,
    account,
    to,
    subject,
    // 未配置邮件服务时无人会取用正文；与发送成功后清空一致，不在库中留明文。
    configured ? body : '',
    configured ? 'queued' : 'unavailable',
    now(),
    now(),
  );
  return configured ? 'queued' : 'unavailable';
}
export function resetSecurityAfterRestore(db: Db) {
  initSecurity(db);
  db.transaction(() => {
    db.prepare('UPDATE security_state SET restore_locked=1 WHERE id=1').run();
    db.prepare('DELETE FROM sessions').run();
    db.prepare('DELETE FROM session_security').run();
    // A Go-created backup can carry delegated access. Node recovery must revoke it too.
    const hasAgentTable = (name: string) => Boolean(db.prepare("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?").get(name));
    if (hasAgentTable('agent_grants')) db.prepare('UPDATE agent_grants SET revoked_at=COALESCE(revoked_at,?)').run(now());
    if (hasAgentTable('agent_oauth_sessions')) db.prepare('DELETE FROM agent_oauth_sessions').run();
    if (hasAgentTable('agent_oauth_consents')) db.prepare('DELETE FROM agent_oauth_consents').run();
    if (hasAgentTable('agent_plans')) db.prepare("UPDATE agent_plans SET state='revoked' WHERE state!='executed'").run();
    db.prepare('DELETE FROM auth_challenges').run();
    db.prepare('DELETE FROM account_recovery_codes').run();
    db.prepare(
      "UPDATE security_mail_jobs SET state='cancelled',body='',updated_at=? WHERE state IN ('queued','sending')",
    ).run(now());
    db.prepare(
      'UPDATE account_profiles SET security_version=security_version+1',
    ).run();
  })();
}

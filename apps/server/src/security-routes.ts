import type { Hono } from 'hono';
import { bodyLimit } from 'hono/body-limit';
import { getCookie, setCookie } from 'hono/cookie';
import { randomBytes } from 'node:crypto';
import { generateSecret, generateURI, verifySync } from 'otplib';
import {
  generateAuthenticationOptions,
  generateRegistrationOptions,
  verifyAuthenticationResponse,
  verifyRegistrationResponse,
} from '@simplewebauthn/server';
import { z } from 'zod';
import { type Db, now } from './db.ts';
import { AppError, fail } from './errors.ts';
import {
  hash,
  verifyPassword,
  newSession,
  getSession,
  rateLimit,
  type Session,
} from './auth.ts';
import { resolveActor } from './authorization.ts';
import {
  assertSecurityReady,
  securityKeyAvailable,
  newChallenge,
  challengeAttempt,
  consumeChallenge,
  hasMfa,
  hasStrongFactor,
  sealSecret,
  openSecret,
  consumeTotp,
  consumeRecoveryCode,
  rotateRecoveryCodes,
  requireStepUp,
  revokeSecurity,
  securityEvent,
  enqueueSecurityMail,
} from './security.ts';
const text = z.string().min(1).max(2048);
function config() {
  const origins = (
    process.env.SEDGE_AUTH_ORIGINS ||
    process.env.ALLOWED_ORIGINS ||
    (process.env.NODE_ENV === 'production'
      ? ''
      : 'http://localhost:3000,http://localhost:5173,http://127.0.0.1:3000,http://127.0.0.1:5173')
  )
    .split(',')
    .filter(Boolean);
  const rpID =
    process.env.SEDGE_AUTH_RP_ID ||
    (process.env.NODE_ENV === 'production' ? '' : 'localhost');
  if (
    !origins.length ||
    !rpID ||
    origins.some((x) => {
      try {
        return new URL(x).origin !== x;
      } catch {
        return true;
      }
    })
  )
    fail(503, 'AUTH_CONFIG_REQUIRED', '请站点所有者配置工作台登录域名');
  return { origins, rpID };
}
// Sec-Fetch-Site 由浏览器强制附加，脚本无法伪造；即使代理剥掉 Origin 也能拒绝跨站写请求。
export function assertSameOriginWrite(
  c: any,
  allowed?: ReadonlySet<string> | readonly string[],
) {
  if (['GET', 'HEAD', 'OPTIONS'].includes(c.req.method)) return;
  if (
    String(c.req.header('sec-fetch-site') || '')
      .trim()
      .toLowerCase() === 'cross-site'
  )
    fail(403, 'CSRF', '跨站写请求不被允许，请从本站页面操作');
  const sent = c.req.header('origin');
  // Origin 缺失的请求不是浏览器发起的写操作，保持既有非浏览器客户端可用。
  if (!sent || !allowed) return;
  const permitted = Array.isArray(allowed)
    ? (allowed as readonly string[]).includes(sent)
    : (allowed as ReadonlySet<string>).has(sent);
  if (!permitted) fail(403, 'ORIGIN_DENIED', '当前来源不允许此操作');
}
function origin(c: any) {
  assertSameOriginWrite(c);
  const cfg = config();
  if (!cfg.origins.includes(c.req.header('origin') || ''))
    fail(403, 'ORIGIN', '登录请求来源不受允许');
  return cfg;
}
function browser(c: any) {
  const ua = c.req.header('user-agent') || '';
  return /Firefox\//.test(ua)
    ? 'Firefox'
    : /Edg\//.test(ua)
      ? 'Edge'
      : /Chrome\//.test(ua)
        ? 'Chrome'
        : /Safari\//.test(ua)
          ? 'Safari'
          : 'unknown';
}
// node-server 适配器把真实对端放在 c.env.incoming，其它运行时退回 c.req.raw。
function requestSocket(c: any) {
  return c.env?.incoming?.socket || c.req?.raw?.socket;
}
// 对端 TCP 地址只有在不使用 X-Forwarded-For 时才可信，可复用于任何按网络限流或记账的调用方。
export function peerAddress(c: any) {
  const remote = requestSocket(c)?.remoteAddress;
  return typeof remote === 'string' ? remote : '';
}
function normalizeIP(raw: string): string {
  const trimmed = raw.trim().replace(/^\[|\]$/g, '');
  if (trimmed.startsWith('::ffff:')) return trimmed.slice(7);
  return trimmed;
}
function isTrustedProxyIP(raw: string): boolean {
  const ip = normalizeIP(raw);
  if (!ip) return false;
  const configured = String(process.env.TRUSTED_PROXY_CIDRS || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
  if (configured.length > 0) {
    return configured.some((entry) => {
      const [base, prefixStr] = entry.split('/');
      const normBase = normalizeIP(base || '');
      if (!prefixStr) return ip === normBase;
      const prefix = Number(prefixStr);
      if (!Number.isInteger(prefix)) return false;
      const ipParts = ip.split('.').map(Number);
      const baseParts = normBase.split('.').map(Number);
      if (
        ipParts.length === 4 &&
        baseParts.length === 4 &&
        ipParts.every((n) => n >= 0 && n <= 255) &&
        baseParts.every((n) => n >= 0 && n <= 255) &&
        prefix >= 0 &&
        prefix <= 32
      ) {
        const ipInt =
          ((ipParts[0] << 24) |
            (ipParts[1] << 16) |
            (ipParts[2] << 8) |
            ipParts[3]) >>>
          0;
        const baseInt =
          ((baseParts[0] << 24) |
            (baseParts[1] << 16) |
            (baseParts[2] << 8) |
            baseParts[3]) >>>
          0;
        const mask = prefix === 0 ? 0 : (~0 << (32 - prefix)) >>> 0;
        return (ipInt & mask) === (baseInt & mask);
      }
      return ip === normBase;
    });
  }
  if (ip === '127.0.0.1' || ip === '::1') return true;
  if (ip.startsWith('10.') || ip.startsWith('192.168.')) return true;
  const m = /^172\.(\d+)\./.exec(ip);
  if (m) {
    const second = Number(m[1]);
    return second >= 16 && second <= 31;
  }
  return false;
}
export function requestNetwork(c: any) {
  const peer = normalizeIP(peerAddress(c));
  const strictPeer = String(process.env.TRUSTED_PROXY_CIDRS || '').trim() !== '';
  let ip = peer;
  if (
    process.env.TRUST_PROXY === '1' &&
    (!strictPeer || !peer || isTrustedProxyIP(peer))
  ) {
    const hops = String(c.req.header('x-forwarded-for') || '')
      .split(',')
      .map((s) => normalizeIP(s))
      .filter(Boolean);
    let chosen = '';
    for (let i = hops.length - 1; i >= 0; i--) {
      chosen = hops[i];
      if (!isTrustedProxyIP(hops[i])) break;
    }
    if (chosen) ip = chosen;
  }
  return ip ? hash(ip).slice(0, 16) : 'direct';
}
function secureRequest(c: any) {
  if (requestSocket(c)?.encrypted || c.req?.raw?.protocol === 'https')
    return true;
  // 未经显式信任的 X-Forwarded-Proto 可被客户端伪造，纯 HTTP 下不得据此设 Secure。
  if (process.env.TRUST_PROXY !== '1') return false;
  return (
    String(c.req.header('x-forwarded-proto') || '')
      .split(',')[0]
      .trim()
      .toLowerCase() === 'https'
  );
}
function secureCookie(c: any) {
  // 声明 production 的部署维持原语义；HTTPS 直连或受信反代终结 TLS 时同样启用。
  return process.env.NODE_ENV === 'production' || secureRequest(c);
}
function binding(c: any, create = false) {
  let value = getCookie(c, 'sedge_auth_binding');
  if (create) {
    value ||= randomBytes(32).toString('base64url');
    setCookie(c, 'sedge_auth_binding', value, {
      httpOnly: true,
      secure: secureCookie(c),
      sameSite: 'Strict',
      path: '/api',
      maxAge: 600,
    });
  }
  if (!value) fail(400, 'CHALLENGE_INVALID', '请重新开始验证');
  return value!;
}
function current(db: Db, c: any): Session {
  const s = getSession(db, getCookie(c, 'sedge_session'));
  if (!s) fail(401, 'AUTH_REQUIRED', '请重新登录');
  return s!;
}
function limit(db: Db, c: any, id = 'anonymous') {
  rateLimit(db, `security:network:${requestNetwork(c)}`, 60, 300);
  rateLimit(db, `security:account:${id}`, 20, 300);
}
function accountUsername(db: Db, id: string) {
  const row = db
    .prepare('SELECT username FROM account_ids WHERE id=?')
    .get(id) as any;
  if (!row) fail(400, 'AUTH_INVALID', '验证未通过，请重新登录');
  return row.username as string;
}
function finish(db: Db, c: any, username: string, method: string) {
  const s = newSession(db, username, method, browser(c));
  setCookie(c, 'sedge_session', s.token, {
    httpOnly: true,
    secure: secureCookie(c),
    sameSite: 'Strict',
    path: '/',
    maxAge: 86400,
  });
  const seen = db
    .prepare(
      "SELECT 1 FROM security_events WHERE account_id=? AND event='login_success' AND coarse_network=? AND browser_family=? LIMIT 1",
    )
    .get(s.accountId, requestNetwork(c), browser(c));
  if (!seen)
    securityEvent(
      db,
      s.accountId,
      'new_device_login',
      'success',
      requestNetwork(c),
      browser(c),
    );
  securityEvent(
    db,
    s.accountId,
    'login_success',
    'success',
    requestNetwork(c),
    browser(c),
  );
  return {
    username: s.username,
    csrfToken: s.csrfToken,
    accountId: s.accountId,
    role: resolveActor(db, username).role,
    recoveryRequired: method === 'recovery',
  };
}
function failed(db: Db, c: any, id: string) {
  securityEvent(
    db,
    id,
    'login_failed',
    'failed',
    requestNetwork(c),
    browser(c),
  );
  const since = new Date(Date.now() - 300_000).toISOString();
  const count = (
    db
      .prepare(
        "SELECT count(*) AS n FROM security_events WHERE account_id=? AND event='login_failed' AND occurred_at>? ",
      )
      .get(id, since) as any
  ).n;
  if (count === 5)
    securityEvent(
      db,
      id,
      'failed_login_surge',
      'warning',
      requestNetwork(c),
      browser(c),
    );
}
async function assertion(
  db: Db,
  c: any,
  purpose: string,
  body: any,
  session: Session | null = null,
) {
  if (session) current(db, c);
  const cfg = origin(c),
    row = challengeAttempt(
      db,
      text.parse(body.challengeId),
      purpose,
      binding(c),
      session?.tokenHash || null,
    ),
    expected = JSON.parse(row.expected);
  const credentialId = text.parse(body.response?.id),
    key = db
      .prepare('SELECT * FROM account_passkeys WHERE credential_id=?')
      .get(credentialId) as any;
  if (!key || (row.account_id && key.account_id !== row.account_id))
    fail(400, 'AUTH_INVALID', '验证未通过，请重新开始');
  limit(db, c, key.account_id);
  const actor = resolveActor(db, accountUsername(db, key.account_id));
  let result;
  try {
    result = await verifyAuthenticationResponse({
      response: body.response,
      expectedChallenge: expected.challenge,
      expectedOrigin: cfg.origins,
      expectedRPID: cfg.rpID,
      requireUserVerification: true,
      credential: {
        id: key.credential_id,
        publicKey: new Uint8Array(key.public_key),
        counter: key.counter,
        transports: JSON.parse(key.transports),
      },
    });
  } catch {
    failed(db, c, key.account_id);
    return fail(400, 'AUTH_INVALID', '验证未通过，请重新开始');
  }
  if (!result.verified) fail(400, 'AUTH_INVALID', '验证未通过，请重新开始');
  return db.transaction(() => {
    assertSecurityReady(db);
    if (session) current(db, c);
    const fresh = resolveActor(db, actor.username);
    const latest = db
      .prepare('SELECT * FROM account_passkeys WHERE credential_id=?')
      .get(key.credential_id) as any;
    if (
      !latest ||
      latest.account_id !== key.account_id ||
      latest.counter !== key.counter ||
      !Buffer.from(latest.public_key).equals(Buffer.from(key.public_key)) ||
      fresh.securityVersion !== actor.securityVersion
    )
      fail(400, 'AUTH_INVALID', '登录方式已改变，请重新开始');
    consumeChallenge(db, row);
    db.prepare(
      'UPDATE account_passkeys SET counter=?,backed_up=?,last_used_at=? WHERE credential_id=?',
    ).run(
      result.authenticationInfo.newCounter,
      result.authenticationInfo.credentialBackedUp ? 1 : 0,
      now(),
      key.credential_id,
    );
    if (session) {
      db.prepare(
        "UPDATE session_security SET auth_method='passkey',step_up_time=? WHERE token_hash=?",
      ).run(now(), session.tokenHash);
      return { verified: true };
    }
    return finish(db, c, actor.username, 'passkey');
  })();
}
export function registerSecurityRoutes(app: Hono<any>, db: Db) {
  const bounded = bodyLimit({
    maxSize: 65536,
    onError: (c) =>
      c.json(
        { error: { code: 'TOO_LARGE', message: '验证请求过大，请重新开始' } },
        413,
      ),
  });
  app.use('/api/auth/*', bounded);
  app.use('/api/admin/security/*', bounded);
  app.post('/api/auth/login', async (c) => {
    origin(c);
    assertSecurityReady(db);
    const b = z
      .object({ username: z.string().min(1).max(100), password: text })
      .parse(await c.req.json());
    limit(db, c, hash(b.username));
    const user = db
      .prepare('SELECT password_hash FROM admins WHERE username=?')
      .get(b.username) as any;
    let initialError: unknown;
    const initialActor = user
      ? (() => {
          try {
            return resolveActor(db, b.username);
          } catch (error) {
            initialError = error;
            return null;
          }
        })()
      : null;
    if (!user || !(await verifyPassword(b.password, user.password_hash))) {
      if (user) {
        const id = (
          db
            .prepare('SELECT id FROM account_ids WHERE username=?')
            .get(b.username) as any
        )?.id;
        if (id) failed(db, c, id);
      }
      fail(401, 'AUTH_INVALID', '用户名、密码或验证信息不正确');
    }
    if (!initialActor) {
      if (initialError instanceof AppError && initialError.status === 503)
        throw initialError;
      fail(401, 'AUTH_INVALID', '用户名、密码或验证信息不正确');
    }
    return c.json({
      data: db.transaction(() => {
        const fresh = db
          .prepare('SELECT password_hash FROM admins WHERE username=?')
          .get(b.username) as any;
        if (!fresh || fresh.password_hash !== user.password_hash)
          fail(401, 'AUTH_INVALID', '用户名、密码或验证信息不正确');
        const actor = resolveActor(db, b.username);
        if (
          actor.accountId !== initialActor.accountId ||
          actor.securityVersion !== initialActor.securityVersion ||
          actor.permissionsVersion !== initialActor.permissionsVersion
        )
          fail(401, 'AUTH_INVALID', '账号已更新，请重新登录');
        if (hasMfa(db, actor.accountId))
          return {
            next: 'totp',
            ...newChallenge(
              db,
              'login-mfa',
              actor.accountId,
              { passwordHash: hash(user.password_hash) },
              binding(c, true),
            ),
          };
        return finish(db, c, b.username, 'password');
      })(),
    });
  });
  app.post('/api/auth/mfa/verify', async (c) => {
    origin(c);
    assertSecurityReady(db);
    const b = z
      .object({
        challengeId: text,
        code: text,
        recovery: z.boolean().optional(),
      })
      .parse(await c.req.json());
    const row = challengeAttempt(db, b.challengeId, 'login-mfa', binding(c));
    limit(db, c, row.account_id);
    try {
      return c.json({
        data: db.transaction(() => {
          consumeChallenge(db, row);
          const username = accountUsername(db, row.account_id),
            user = db
              .prepare('SELECT password_hash FROM admins WHERE username=?')
              .get(username) as any;
          if (
            hash(user.password_hash) !== JSON.parse(row.expected).passwordHash
          )
            fail(400, 'AUTH_INVALID', '请重新登录');
          if (b.recovery) consumeRecoveryCode(db, row.account_id, b.code);
          else consumeTotp(db, row.account_id, b.code);
          return finish(db, c, username, b.recovery ? 'recovery' : 'totp');
        })(),
      });
    } catch (error) {
      failed(db, c, row.account_id);
      throw error;
    }
  });
  app.post('/api/auth/passkeys/options', async (c) => {
    const cfg = origin(c);
    assertSecurityReady(db);
    limit(db, c);
    const options = await generateAuthenticationOptions({
      rpID: cfg.rpID,
      userVerification: 'required',
    });
    return c.json({
      data: {
        options,
        ...newChallenge(
          db,
          'login-passkey',
          null,
          { challenge: options.challenge },
          binding(c, true),
        ),
      },
    });
  });
  app.post('/api/auth/passkeys/verify', async (c) =>
    c.json({
      data: await assertion(db, c, 'login-passkey', await c.req.json()),
    }),
  );
  app.get('/api/admin/security', (c) => {
    const s = current(db, c);
    const keys = db
      .prepare(
        'SELECT credential_id AS id,name,device_type AS deviceType,backed_up AS backedUp,created_at AS createdAt,last_used_at AS lastUsedAt FROM account_passkeys WHERE account_id=? ORDER BY created_at',
      )
      .all(s.accountId);
    return c.json({
      data: {
        totpEnabled: hasMfa(db, s.accountId),
        keyAvailable: securityKeyAvailable(),
        passkeys: keys,
        recoveryRemaining: (
          db
            .prepare(
              'SELECT count(*) AS n FROM account_recovery_codes WHERE account_id=? AND used_at IS NULL',
            )
            .get(s.accountId) as any
        ).n,
        verifiedEmail:
          (
            db
              .prepare(
                'SELECT verified_email FROM account_profiles WHERE account_id=?',
              )
              .get(s.accountId) as any
          )?.verified_email || null,
        smtpConfigured:
          !!process.env.SEDGE_SMTP_HOST && !!process.env.SEDGE_SMTP_FROM,
        emailVerification:
          db
            .prepare(
              "SELECT c.id AS challengeId,c.expires_at AS expiresAt,m.state FROM auth_challenges c JOIN security_mail_jobs m ON m.event_id=c.id WHERE c.account_id=? AND c.session_hash=? AND c.purpose='verify-email' AND c.consumed_at IS NULL ORDER BY c.expires_at DESC LIMIT 1",
            )
            .get(s.accountId, s.tokenHash) || null,
        recoveryRequired: s.authMethod === 'recovery',
        strongFactor: hasStrongFactor(db, s.accountId),
      },
    });
  });
  app.post('/api/admin/security/step-up', async (c) => {
    origin(c);
    const s = current(db, c),
      b = await c.req.json();
    current(db, c);
    limit(db, c, s.accountId);
    if (b.method === 'passkey-options') {
      const cfg = config();
      const keys = db
        .prepare(
          'SELECT credential_id,transports FROM account_passkeys WHERE account_id=?',
        )
        .all(s.accountId) as any[];
      const options = await generateAuthenticationOptions({
        rpID: cfg.rpID,
        userVerification: 'required',
        allowCredentials: keys.map((k) => ({
          id: k.credential_id,
          transports: JSON.parse(k.transports),
        })),
      });
      current(db, c);
      return c.json({
        data: {
          options,
          ...newChallenge(
            db,
            'stepup-passkey',
            s.accountId,
            { challenge: options.challenge },
            binding(c, true),
            s.tokenHash,
          ),
        },
      });
    }
    if (b.method === 'passkey')
      return c.json({ data: await assertion(db, c, 'stepup-passkey', b, s) });
    if (hasStrongFactor(db, s.accountId)) {
      db.transaction(() => {
        current(db, c);
        consumeTotp(db, s.accountId, text.parse(b.code));
        db.prepare(
          "UPDATE session_security SET auth_method='totp',step_up_time=? WHERE token_hash=?",
        ).run(now(), s.tokenHash);
      })();
    } else {
      const row = db
        .prepare('SELECT password_hash FROM admins WHERE username=?')
        .get(s.username) as any;
      if (!(await verifyPassword(text.parse(b.password), row.password_hash)))
        fail(400, 'AUTH_INVALID', '验证未通过');
      db.transaction(() => {
        current(db, c);
        const fresh = db
          .prepare('SELECT password_hash FROM admins WHERE username=?')
          .get(s.username) as any;
        if (fresh.password_hash !== row.password_hash)
          fail(400, 'AUTH_INVALID', '账号已更新');
        db.prepare(
          "UPDATE session_security SET auth_method='password',step_up_time=? WHERE token_hash=?",
        ).run(now(), s.tokenHash);
      })();
    }
    return c.json({ data: { verified: true } });
  });
  app.post('/api/admin/security/totp/setup', async (c) => {
    origin(c);
    const s = current(db, c);
    requireStepUp(db, s);
    limit(db, c, s.accountId);
    const secret = generateSecret(),
      encrypted = sealSecret(s.accountId, 'totp-pending', secret);
    const ch = newChallenge(
      db,
      'totp-setup',
      s.accountId,
      encrypted,
      binding(c, true),
      s.tokenHash,
    );
    return c.json({
      data: {
        ...ch,
        secret,
        uri: generateURI({
          issuer: 'SEdgeBlog',
          label: s.username,
          secret,
          period: 30,
          digits: 6,
        }),
      },
    });
  });
  app.post('/api/admin/security/totp/confirm', async (c) => {
    origin(c);
    const s = current(db, c);
    requireStepUp(db, s);
    const b = z
      .object({ challengeId: text, code: z.string().regex(/^\d{6}$/) })
      .parse(await c.req.json());
    const row = challengeAttempt(
      db,
      b.challengeId,
      'totp-setup',
      binding(c),
      s.tokenHash,
    );
    limit(db, c, s.accountId);
    const pending = JSON.parse(row.expected),
      secret = openSecret(
        s.accountId,
        'totp-pending',
        pending.encrypted,
        pending.keyId,
      ),
      result = verifySync({
        secret,
        token: b.code,
        period: 30,
        digits: 6,
        epochTolerance: 30,
      });
    if (!result.valid || !('timeStep' in result))
      fail(400, 'AUTH_INVALID', '动态口令不正确，请检查设备时间');
    return c.json({
      data: db.transaction(() => {
        requireStepUp(db, s);
        consumeChallenge(db, row);
        const sealed = sealSecret(s.accountId, 'totp', secret);
        db.prepare('INSERT OR REPLACE INTO account_totp VALUES(?,?,?,?,?)').run(
          s.accountId,
          sealed.encrypted,
          sealed.keyId,
          result.timeStep,
          now(),
        );
        const codes = rotateRecoveryCodes(db, s.accountId);
        revokeSecurity(db, s.accountId);
        securityEvent(db, s.accountId, 'totp_enabled');
        return {
          recoveryCodes: codes,
          session: finish(db, c, s.username, 'totp'),
        };
      })(),
    });
  });
  app.delete('/api/admin/security/totp', (c) => {
    origin(c);
    const s = current(db, c);
    return c.json({
      data: db.transaction(() => {
        requireStepUp(db, s);
        db.prepare('DELETE FROM account_totp WHERE account_id=?').run(
          s.accountId,
        );
        db.prepare('DELETE FROM account_recovery_codes WHERE account_id=?').run(
          s.accountId,
        );
        revokeSecurity(db, s.accountId);
        securityEvent(db, s.accountId, 'totp_removed');
        return { session: finish(db, c, s.username, 'password') };
      })(),
    });
  });
  app.post('/api/admin/security/recovery-codes/rotate', (c) => {
    origin(c);
    const s = current(db, c);
    return c.json({
      data: db.transaction(() => {
        requireStepUp(db, s);
        if (!hasMfa(db, s.accountId))
          fail(400, 'TOTP_REQUIRED', '请先启用动态口令');
        const codes = rotateRecoveryCodes(db, s.accountId);
        revokeSecurity(db, s.accountId);
        securityEvent(db, s.accountId, 'recovery_codes_changed');
        return {
          recoveryCodes: codes,
          session: finish(db, c, s.username, s.authMethod),
        };
      })(),
    });
  });
  app.post('/api/admin/security/passkeys/options', async (c) => {
    const cfg = origin(c),
      s = current(db, c);
    requireStepUp(db, s);
    limit(db, c, s.accountId);
    const keys = db
      .prepare('SELECT credential_id FROM account_passkeys WHERE account_id=?')
      .all(s.accountId) as any[];
    if (keys.length >= 20) fail(400, 'PASSKEY_LIMIT', '最多保留 20 个通行密钥');
    const options = await generateRegistrationOptions({
      rpName: 'SEdgeBlog',
      rpID: cfg.rpID,
      userID: new TextEncoder().encode(s.accountId),
      userName: s.username,
      attestationType: 'none',
      excludeCredentials: keys.map((k) => ({ id: k.credential_id })),
      authenticatorSelection: {
        residentKey: 'required',
        userVerification: 'required',
      },
    });
    return c.json({
      data: {
        options,
        ...newChallenge(
          db,
          'register-passkey',
          s.accountId,
          { challenge: options.challenge },
          binding(c, true),
          s.tokenHash,
        ),
      },
    });
  });
  app.post('/api/admin/security/passkeys/verify', async (c) => {
    const cfg = origin(c),
      s = current(db, c);
    requireStepUp(db, s);
    const b = await c.req.json(),
      name = z.string().trim().min(1).max(80).parse(b.name),
      row = challengeAttempt(
        db,
        text.parse(b.challengeId),
        'register-passkey',
        binding(c),
        s.tokenHash,
      );
    limit(db, c, s.accountId);
    let result;
    try {
      result = await verifyRegistrationResponse({
        response: b.response,
        expectedChallenge: JSON.parse(row.expected).challenge,
        expectedOrigin: cfg.origins,
        expectedRPID: cfg.rpID,
        requireUserVerification: true,
      });
    } catch {
      fail(400, 'AUTH_INVALID', '通行密钥登记未通过，请重新开始');
    }
    if (!result!.verified || !result!.registrationInfo)
      fail(400, 'AUTH_INVALID', '通行密钥登记未通过');
    return c.json({
      data: db.transaction(() => {
        requireStepUp(db, s);
        consumeChallenge(db, row);
        const info = result!.registrationInfo!;
        if (
          db
            .prepare('SELECT 1 FROM account_passkeys WHERE credential_id=?')
            .get(info.credential.id)
        )
          fail(409, 'PASSKEY_EXISTS', '此通行密钥已经登记');
        db.prepare(
          'INSERT INTO account_passkeys VALUES(?,?,?,?,?,?,?,?,?,NULL)',
        ).run(
          info.credential.id,
          s.accountId,
          Buffer.from(info.credential.publicKey),
          info.credential.counter,
          JSON.stringify(info.credential.transports || []),
          info.credentialDeviceType,
          info.credentialBackedUp ? 1 : 0,
          name,
          now(),
        );
        revokeSecurity(db, s.accountId);
        securityEvent(db, s.accountId, 'passkey_added');
        return { session: finish(db, c, s.username, 'passkey') };
      })(),
    });
  });
  app.patch('/api/admin/security/passkeys/:id', async (c) => {
    origin(c);
    const s = current(db, c),
      name = z
        .string()
        .trim()
        .min(1)
        .max(80)
        .parse((await c.req.json()).name);
    current(db, c);
    if (
      !db
        .prepare(
          'UPDATE account_passkeys SET name=? WHERE credential_id=? AND account_id=?',
        )
        .run(name, c.req.param('id'), s.accountId).changes
    )
      fail(404, 'NOT_FOUND', '通行密钥不存在');
    return c.json({ data: { updated: true } });
  });
  app.delete('/api/admin/security/passkeys/:id', (c) => {
    origin(c);
    const s = current(db, c);
    return c.json({
      data: db.transaction(() => {
        requireStepUp(db, s);
        if (
          !db
            .prepare(
              'DELETE FROM account_passkeys WHERE credential_id=? AND account_id=?',
            )
            .run(c.req.param('id'), s.accountId).changes
        )
          fail(404, 'NOT_FOUND', '通行密钥不存在');
        revokeSecurity(db, s.accountId);
        securityEvent(db, s.accountId, 'passkey_removed');
        return { session: finish(db, c, s.username, s.authMethod) };
      })(),
    });
  });
  app.get('/api/admin/security/events', (c) => {
    const s = current(db, c);
    return c.json({
      data: db
        .prepare(
          'SELECT e.id,e.event,e.occurred_at AS occurredAt,e.coarse_network AS network,e.browser_family AS browser,e.result,m.state AS mailState FROM security_events e LEFT JOIN security_mail_jobs m ON m.event_id=e.id WHERE e.account_id=? ORDER BY e.occurred_at DESC LIMIT 100',
        )
        .all(s.accountId),
    });
  });
  app.post('/api/admin/security/email/request', async (c) => {
    origin(c);
    const s = current(db, c);
    requireStepUp(db, s);
    limit(db, c, `${s.accountId}:email`);
    const email = z
      .email()
      .max(254)
      .parse((await c.req.json()).email);
    if (!process.env.SEDGE_SMTP_HOST || !process.env.SEDGE_SMTP_FROM)
      fail(
        503,
        'SMTP_UNAVAILABLE',
        '邮件服务尚未配置，请联系站点所有者；安全记录仍可在此查看',
      );
    requireStepUp(db, s);
    const code = randomBytes(16).toString('hex');
    const ch = newChallenge(
      db,
      'verify-email',
      s.accountId,
      { email, codeHash: hash(code) },
      binding(c, true),
      s.tokenHash,
    );
    const state = enqueueSecurityMail(
      db,
      ch.challengeId,
      s.accountId,
      email,
      '验证 SEdgeBlog 安全邮箱',
      `请在工作台输入此一次性验证码：${code}\n验证码将在 5 分钟后过期。`,
    );
    return c.json({ data: { ...ch, state } });
  });
  app.post('/api/admin/security/email/confirm', async (c) => {
    origin(c);
    const s = current(db, c),
      b = await c.req.json();
    requireStepUp(db, s);
    const row = challengeAttempt(
      db,
      text.parse(b.challengeId),
      'verify-email',
      binding(c),
      s.tokenHash,
    );
    limit(db, c, s.accountId);
    return c.json({
      data: db.transaction(() => {
        consumeChallenge(db, row);
        const expected = JSON.parse(row.expected);
        if (hash(text.parse(b.code)) !== expected.codeHash)
          fail(400, 'AUTH_INVALID', '邮箱验证码不正确');
        db.prepare(
          'UPDATE account_profiles SET verified_email=? WHERE account_id=?',
        ).run(expected.email, s.accountId);
        securityEvent(db, s.accountId, 'email_verified');
        return { verified: true };
      })(),
    });
  });
}

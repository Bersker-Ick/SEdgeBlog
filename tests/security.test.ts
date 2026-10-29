import test from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtempSync,
  writeFileSync,
  rmSync,
  statSync,
  utimesSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import {
  randomBytes,
  generateKeyPairSync,
  createHash,
  sign,
} from 'node:crypto';
import { isoCBOR } from '@simplewebauthn/server/helpers';
import { generateSync, generateSecret } from 'otplib';
import { Hono } from 'hono';
import { createApp } from '../apps/server/src/app.ts';
import { openDb, now } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import {
  passwordHash,
  newSession,
  getSession,
  accountId,
} from '../apps/server/src/auth.ts';
import {
  initSecurity,
  sealSecret,
  openSecret,
  rotateSecurityEncryption,
  consumeTotp,
  rotateRecoveryCodes,
  consumeRecoveryCode,
  newChallenge,
  challengeAttempt,
  consumeChallenge,
  requireStepUp,
  revokeSecurity,
  resetSecurityAfterRestore,
  assertSecurityReady,
  enqueueSecurityMail,
} from '../apps/server/src/security.ts';
import { registerSecurityRoutes } from '../apps/server/src/security-routes.ts';
import { runSecurityJobs } from '../apps/server/src/security-jobs.ts';
import { recoverAccount } from '../tools/recover-account.ts';
import { AppError } from '../apps/server/src/errors.ts';
import { MailSendError } from '../apps/server/src/extension-jobs.ts';
const dir = mkdtempSync(join(tmpdir(), 'sedge-security-')),
  ringPath = join(dir, 'keyring.json'),
  key1 = randomBytes(32).toString('base64'),
  key2 = randomBytes(32).toString('base64');
process.env.SEDGE_SECURITY_KEYRING_FILE = ringPath;
process.env.SEDGE_AUTH_ORIGINS = 'http://localhost:3000';
process.env.SEDGE_AUTH_RP_ID = 'localhost';
function ring(active = 'one') {
  writeFileSync(
    ringPath,
    JSON.stringify({ active, keys: { one: key1, two: key2 } }),
    { mode: 0o600 },
  );
}
ring();
async function fixture() {
  const db = openDb(':memory:');
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'owner',
    await passwordHash('long-test-password'),
  );
  initAuthorization(db);
  initSecurity(db);
  const id = accountId(db, 'owner');
  const app = new Hono();
  app.onError((e, c) =>
    c.json(
      { error: { code: e instanceof AppError ? e.code : 'INTERNAL' } },
      e instanceof AppError ? (e.status as any) : 500,
    ),
  );
  registerSecurityRoutes(app, db);
  return { db, id, app };
}
function installTotp(db: any, id: string) {
  const secret = generateSecret(),
    sealed = sealSecret(id, 'totp', secret);
  db.prepare('INSERT INTO account_totp VALUES(?,?,?,?,?)').run(
    id,
    sealed.encrypted,
    sealed.keyId,
    -1,
    now(),
  );
  return secret;
}
async function request(
  app: Hono,
  path: string,
  body: any,
  cookie = '',
  origin = 'http://localhost:3000',
) {
  return app.request(path, {
    method: 'POST',
    headers: { origin, 'content-type': 'application/json', cookie },
    body: JSON.stringify(body),
  });
}
function cookie(response: Response, name: string) {
  return (
    response.headers
      .getSetCookie()
      .find((x) => x.startsWith(name + '='))
      ?.split(';')[0] || ''
  );
}
test('AEAD binds account and purpose; key rotation keeps factor usable without exposing secret', async () => {
  const { db, id } = await fixture();
  try {
    ring();
    const secret = installTotp(db, id),
      row = db.prepare('SELECT * FROM account_totp').get() as any;
    assert.ok(!row.encrypted_secret.includes(secret));
    assert.equal(
      openSecret(id, 'totp', row.encrypted_secret, row.key_id),
      secret,
    );
    assert.throws(() =>
      openSecret('different', 'totp', row.encrypted_secret, row.key_id),
    );
    assert.throws(() =>
      openSecret(id, 'different', row.encrypted_secret, row.key_id),
    );
    ring('two');
    assert.equal(rotateSecurityEncryption(db), 1);
    const rotated = db.prepare('SELECT * FROM account_totp').get() as any;
    assert.equal(rotated.key_id, 'two');
    assert.equal(
      openSecret(id, 'totp', rotated.encrypted_secret, 'two'),
      secret,
    );
  } finally {
    db.close();
    ring();
  }
});
test('TOTP step and recovery code are single-use within transactions', async () => {
  const { db, id } = await fixture();
  try {
    const secret = installTotp(db, id),
      code = generateSync({ secret });
    db.transaction(() => consumeTotp(db, id, code))();
    assert.throws(() => db.transaction(() => consumeTotp(db, id, code))());
    const codes = rotateRecoveryCodes(db, id);
    assert.equal(codes.length, 10);
    assert.ok(codes.every((c) => c.replaceAll('-', '').length === 32));
    db.transaction(() => consumeRecoveryCode(db, id, codes[0]))();
    assert.throws(() =>
      db.transaction(() => consumeRecoveryCode(db, id, codes[0]))(),
    );
    assert.equal(
      (
        db
          .prepare(
            'SELECT count(*) n FROM account_recovery_codes WHERE used_at IS NULL',
          )
          .get() as any
      ).n,
      9,
    );
  } finally {
    db.close();
  }
});
test('challenge attempts survive failed transaction and purpose/browser/session/version are bound', async () => {
  const { db, id } = await fixture();
  try {
    const c = newChallenge(db, 'login-mfa', id, {}, 'browser');
    assert.throws(() =>
      challengeAttempt(db, c.challengeId, 'register-passkey', 'browser'),
    );
    assert.throws(() =>
      challengeAttempt(db, c.challengeId, 'login-mfa', 'other'),
    );
    const row = challengeAttempt(db, c.challengeId, 'login-mfa', 'browser');
    assert.throws(() =>
      db.transaction(() => {
        consumeChallenge(db, row);
        throw new Error('invalid credential');
      })(),
    );
    assert.equal(
      (
        db
          .prepare('SELECT attempts FROM auth_challenges WHERE id=?')
          .get(c.challengeId) as any
      ).attempts,
      1,
    );
    db.transaction(() => consumeChallenge(db, row))();
    assert.throws(() => db.transaction(() => consumeChallenge(db, row))());
    const next = newChallenge(db, 'login-mfa', id, {}, 'browser');
    const stale = challengeAttempt(
      db,
      next.challengeId,
      'login-mfa',
      'browser',
    );
    db.prepare(
      'UPDATE account_profiles SET security_version=security_version+1 WHERE account_id=?',
    ).run(id);
    assert.throws(() => consumeChallenge(db, stale));
  } finally {
    db.close();
  }
});
test('password stage with MFA returns no session; parallel OTP/recovery completions allow one success', async () => {
  const { db, id, app } = await fixture();
  try {
    const secret = installTotp(db, id),
      login = await request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      });
    assert.equal(login.status, 200);
    const first = ((await login.json()) as any).data;
    assert.equal(first.next, 'totp');
    assert.equal(first.csrfToken, undefined);
    assert.equal(cookie(login, 'sedge_session'), '');
    assert.equal(
      (db.prepare('SELECT count(*) n FROM sessions').get() as any).n,
      0,
    );
    const binding = cookie(login, 'sedge_auth_binding'),
      code = generateSync({ secret });
    const results = await Promise.all([
      request(
        app,
        '/api/auth/mfa/verify',
        { challengeId: first.challengeId, code },
        binding,
      ),
      request(
        app,
        '/api/auth/mfa/verify',
        { challengeId: first.challengeId, code },
        binding,
      ),
    ]);
    assert.deepEqual(results.map((r) => r.status).sort(), [200, 400]);
    const codes = rotateRecoveryCodes(db, id);
    const logins = await Promise.all([
      request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      }),
      request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      }),
    ]);
    const inputs = await Promise.all(
      logins.map(async (r) => ({
        b: cookie(r, 'sedge_auth_binding'),
        id: ((await r.json()) as any).data.challengeId,
      })),
    );
    const recoveries = await Promise.all(
      inputs.map((i) =>
        request(
          app,
          '/api/auth/mfa/verify',
          { challengeId: i.id, code: codes[0], recovery: true },
          i.b,
        ),
      ),
    );
    assert.deepEqual(recoveries.map((r) => r.status).sort(), [200, 400]);
  } finally {
    db.close();
  }
});
test('login enforces exact origin and durable challenge attempt limit', async () => {
  const { db, id, app } = await fixture();
  try {
    installTotp(db, id);
    assert.equal(
      (
        await request(
          app,
          '/api/auth/login',
          { username: 'owner', password: 'long-test-password' },
          '',
          'http://evil.local',
        )
      ).status,
      403,
    );
    const login = await request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      }),
      c = ((await login.json()) as any).data,
      b = cookie(login, 'sedge_auth_binding');
    for (let i = 0; i < 6; i++)
      assert.equal(
        (
          await request(
            app,
            '/api/auth/mfa/verify',
            { challengeId: c.challengeId, code: 'x' },
            b,
          )
        ).status,
        400,
      );
    assert.equal(
      (
        db
          .prepare('SELECT attempts FROM auth_challenges WHERE id=?')
          .get(c.challengeId) as any
      ).attempts,
      5,
    );
    assert.equal(
      (
        db
          .prepare(
            "SELECT count(*) n FROM security_events WHERE event='failed_login_surge'",
          )
          .get() as any
      ).n,
      1,
    );
  } finally {
    db.close();
  }
});
test('security version invalidates sessions; recovery login never grants step-up', async () => {
  const { db, id } = await fixture();
  try {
    const session = newSession(db, 'owner');
    assert.ok(getSession(db, session.token));
    requireStepUp(db, session);
    installTotp(db, id);
    assert.throws(() => requireStepUp(db, session));
    const recovery = newSession(db, 'owner', 'recovery');
    assert.throws(() => requireStepUp(db, recovery));
    const strong = newSession(db, 'owner', 'totp');
    requireStepUp(db, strong);
    revokeSecurity(db, id);
    assert.equal(getSession(db, strong.token), null);
  } finally {
    db.close();
  }
});
test('backup restore retains factors, invalidates recovery material and locks public login until offline owner check', async () => {
  const { db, id, app } = await fixture();
  try {
    installTotp(db, id);
    rotateRecoveryCodes(db, id);
    newSession(db, 'owner');
    newChallenge(db, 'login-mfa', id, {}, 'b');
    resetSecurityAfterRestore(db);
    assert.throws(() => assertSecurityReady(db));
    assert.equal(
      (db.prepare('SELECT count(*) n FROM account_totp').get() as any).n,
      1,
    );
    for (const table of [
      'sessions',
      'auth_challenges',
      'account_recovery_codes',
    ])
      assert.equal(
        (db.prepare(`SELECT count(*) n FROM ${table}`).get() as any).n,
        0,
      );
    assert.equal(
      (
        await request(app, '/api/auth/login', {
          username: 'owner',
          password: 'long-test-password',
        })
      ).status,
      503,
    );
    assert.throws(() => recoverAccount(db, 'missing', [], true));
    recoverAccount(db, 'owner', [], true);
    assertSecurityReady(db);
    assert.equal(
      (
        await request(app, '/api/auth/login', {
          username: 'owner',
          password: 'long-test-password',
        })
      ).status,
      200,
    );
  } finally {
    db.close();
  }
});
test('security mail uses event deduplication and leaves uncertain sends for manual reconciliation', async () => {
  const { db, id } = await fixture();
  try {
    process.env.SEDGE_SMTP_HOST = 'smtp.example';
    process.env.SEDGE_SMTP_FROM = 'security@example.com';
    enqueueSecurityMail(
      db,
      'event-1',
      id,
      'owner@example.com',
      'subject',
      'body',
    );
    enqueueSecurityMail(
      db,
      'event-1',
      id,
      'owner@example.com',
      'subject',
      'body',
    );
    let sends = 0;
    await runSecurityJobs(db, async () => {
      sends++;
      throw new MailSendError(true);
    });
    await runSecurityJobs(db, async () => {
      sends++;
    });
    assert.equal(sends, 1);
    const job = db
      .prepare('SELECT state,body FROM security_mail_jobs')
      .get() as any;
    assert.equal(job.state, 'unknown');
    assert.equal(job.body, '');
    delete process.env.SEDGE_SMTP_HOST;
    delete process.env.SEDGE_SMTP_FROM;
    assert.equal(
      enqueueSecurityMail(db, 'event-2', id, 'owner@example.com', 'x', 'x'),
      'unavailable',
    );
  } finally {
    db.close();
  }
});
function webauthnKey() {
  const pair = generateKeyPairSync('ec', { namedCurve: 'prime256v1' }),
    jwk = pair.publicKey.export({ format: 'jwk' });
  const cose = isoCBOR.encode(
    new Map<number, any>([
      [1, 2],
      [3, -7],
      [-1, 1],
      [-2, new Uint8Array(Buffer.from(jwk.x!, 'base64url'))],
      [-3, new Uint8Array(Buffer.from(jwk.y!, 'base64url'))],
    ]),
  );
  return { ...pair, cose, id: randomBytes(32).toString('base64url') };
}
function authenticatorData(flags: number, counter = 0, rp = 'localhost') {
  const n = Buffer.alloc(4);
  n.writeUInt32BE(counter);
  return Buffer.concat([
    createHash('sha256').update(rp).digest(),
    Buffer.from([flags]),
    n,
  ]);
}
function assertionResponse(
  key: ReturnType<typeof webauthnKey>,
  challenge: string,
  flags = 5,
  origin = 'http://localhost:3000',
  rp = 'localhost',
  counter = 0,
) {
  const client = Buffer.from(
      JSON.stringify({ type: 'webauthn.get', challenge, origin }),
    ),
    auth = authenticatorData(flags, counter, rp);
  return {
    id: key.id,
    rawId: key.id,
    type: 'public-key',
    clientExtensionResults: {},
    response: {
      clientDataJSON: client.toString('base64url'),
      authenticatorData: auth.toString('base64url'),
      signature: sign(
        'sha256',
        Buffer.concat([auth, createHash('sha256').update(client).digest()]),
        key.privateKey,
      ).toString('base64url'),
    },
  };
}
test('real WebAuthn signature verifies discoverable zero-counter keys and rejects origin/RP/UV/replay', async () => {
  const { db, id, app } = await fixture();
  try {
    const key = webauthnKey();
    db.prepare(
      'INSERT INTO account_passkeys VALUES(?,?,?,?,?,?,?,?,?,NULL)',
    ).run(
      key.id,
      id,
      Buffer.from(key.cose),
      0,
      '[]',
      'singleDevice',
      0,
      'Test device',
      now(),
    );
    async function ceremony(
      flags = 5,
      origin = 'http://localhost:3000',
      rp = 'localhost',
    ) {
      const options = await request(app, '/api/auth/passkeys/options', {}),
        body = ((await options.json()) as any).data,
        binding = cookie(options, 'sedge_auth_binding');
      return {
        response: await request(
          app,
          '/api/auth/passkeys/verify',
          {
            challengeId: body.challengeId,
            response: assertionResponse(
              key,
              body.options.challenge,
              flags,
              origin,
              rp,
            ),
          },
          binding,
        ),
        body,
        binding,
      };
    }
    assert.equal((await ceremony(1)).response.status, 400);
    assert.equal((await ceremony(5, 'http://evil.local')).response.status, 400);
    assert.equal(
      (await ceremony(5, 'http://localhost:3000', 'evil.local')).response
        .status,
      400,
    );
    const valid = await ceremony();
    assert.equal(valid.response.status, 200);
    assert.equal(((await valid.response.json()) as any).data.username, 'owner');
    assert.equal(
      (
        await request(
          app,
          '/api/auth/passkeys/verify',
          {
            challengeId: valid.body.challengeId,
            response: assertionResponse(key, valid.body.options.challenge),
          },
          valid.binding,
        )
      ).status,
      400,
    );
    assert.equal((await ceremony()).response.status, 200);
  } finally {
    db.close();
  }
});
test('real WebAuthn registration requires user verification and binds session challenge', async () => {
  const { db, id, app } = await fixture();
  try {
    const session = newSession(db, 'owner'),
      sessionCookie = `sedge_session=${session.token}`,
      key = webauthnKey(),
      options = await request(
        app,
        '/api/admin/security/passkeys/options',
        {},
        sessionCookie,
      ),
      body = ((await options.json()) as any).data,
      binding = cookie(options, 'sedge_auth_binding'),
      client = Buffer.from(
        JSON.stringify({
          type: 'webauthn.create',
          challenge: body.options.challenge,
          origin: 'http://localhost:3000',
        }),
      ),
      cred = Buffer.from(key.id, 'base64url'),
      length = Buffer.alloc(2);
    length.writeUInt16BE(cred.length);
    const auth = Buffer.concat([
        authenticatorData(69),
        Buffer.alloc(16),
        length,
        cred,
        Buffer.from(key.cose),
      ]),
      attestation = isoCBOR.encode(
        new Map<string, any>([
          ['fmt', 'none'],
          ['attStmt', new Map()],
          ['authData', new Uint8Array(auth)],
        ]),
      ),
      response = {
        id: key.id,
        rawId: key.id,
        type: 'public-key',
        clientExtensionResults: { credProps: { rk: true } },
        response: {
          clientDataJSON: client.toString('base64url'),
          attestationObject: Buffer.from(attestation).toString('base64url'),
          transports: ['internal'],
        },
      };
    assert.equal(
      (
        await request(
          app,
          '/api/admin/security/passkeys/verify',
          { challengeId: body.challengeId, response, name: 'Laptop' },
          sessionCookie,
        )
      ).status,
      400,
    );
    const registered = await request(
      app,
      '/api/admin/security/passkeys/verify',
      { challengeId: body.challengeId, response, name: 'Laptop' },
      `${sessionCookie}; ${binding}`,
    );
    assert.equal(registered.status, 200);
    assert.equal(
      (
        db
          .prepare('SELECT name FROM account_passkeys WHERE account_id=?')
          .get(id) as any
      ).name,
      'Laptop',
    );
    assert.equal(getSession(db, session.token), null);
  } finally {
    db.close();
  }
});
test('complete app middleware protects security writes, account actions and expired step-up', async () => {
  const { db } = await fixture();
  try {
    const app = createApp(db),
      login = await request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      });
    assert.equal(login.status, 200);
    const data = ((await login.json()) as any).data,
      cookieValue = cookie(login, 'sedge_session'),
      headers = {
        origin: 'http://localhost:3000',
        'content-type': 'application/json',
        cookie: cookieValue,
        'x-csrf-token': data.csrfToken,
      };
    const sessionResult = await app.request('/api/admin/session', {
      headers: { cookie: cookieValue },
    });
    const publicSession = ((await sessionResult.json()) as any).data;
    assert.equal(publicSession.role, 'owner');
    assert.equal(publicSession.tokenHash, undefined);
    assert.equal(
      (await request(app, '/api/admin/security/totp/setup', {}, cookieValue))
        .status,
      403,
    );
    assert.equal(
      (
        await app.request('/api/admin/security/new-unregistered-route', {
          method: 'POST',
          headers,
          body: '{}',
        })
      ).status,
      403,
    );
    const tokenHash = (
      db.prepare('SELECT token_hash FROM sessions').get() as any
    ).token_hash;
    db.prepare(
      'UPDATE session_security SET step_up_time=? WHERE token_hash=?',
    ).run(new Date(Date.now() - 301000).toISOString(), tokenHash);
    const denied = await app.request('/api/admin/accounts', {
      method: 'POST',
      headers,
      body: JSON.stringify({
        username: 'writer',
        password: 'writer-password-long',
        currentPassword: 'long-test-password',
        role: 'author',
      }),
    });
    assert.equal(denied.status, 403);
    assert.equal(((await denied.json()) as any).error.code, 'STEP_UP_REQUIRED');
    assert.equal(
      (
        await app.request('/api/admin/export', {
          headers: { cookie: cookieValue },
        })
      ).status,
      403,
    );
    const step = await app.request('/api/admin/security/step-up', {
      method: 'POST',
      headers,
      body: JSON.stringify({ password: 'long-test-password' }),
    });
    assert.equal(step.status, 200);
    const created = await app.request('/api/admin/accounts', {
      method: 'POST',
      headers,
      body: JSON.stringify({
        username: 'writer',
        password: 'writer-password-long',
        currentPassword: 'long-test-password',
        role: 'author',
      }),
    });
    assert.equal(created.status, 201);
    const authorLogin = await request(app, '/api/auth/login', {
      username: 'writer',
      password: 'writer-password-long',
    });
    const authorCookie = cookie(authorLogin, 'sedge_session');
    assert.equal(
      (
        await app.request('/api/admin/security', {
          headers: { cookie: authorCookie },
        })
      ).status,
      200,
    );
    assert.equal(
      (
        await app.request('/api/admin/accounts', {
          headers: { cookie: authorCookie },
        })
      ).status,
      403,
    );
    assert.equal(
      (
        await app.request('/api/admin/export', {
          headers: { cookie: authorCookie },
        })
      ).status,
      403,
    );
    db.prepare(
      'UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?',
    ).run(accountId(db, 'writer'));
    assert.equal(
      (
        await app.request('/api/admin/security', {
          headers: { cookie: authorCookie },
        })
      ).status,
      401,
    );
  } finally {
    db.close();
  }
});
test('full middleware rejects preauthentication cookie as admin session', async () => {
  const { db, id } = await fixture();
  try {
    installTotp(db, id);
    const app = createApp(db),
      login = await request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      }),
      b = cookie(login, 'sedge_auth_binding');
    assert.equal(
      (await app.request('/api/admin/security', { headers: { cookie: b } }))
        .status,
      401,
    );
    assert.equal(
      (await app.request('/api/admin/session', { headers: { cookie: b } }))
        .status,
      401,
    );
  } finally {
    db.close();
  }
});
test('password verification rejects a same-hash account recreation or security version change mid-flight', async () => {
  for (const mutation of ['recreate', 'version']) {
    const { db, id, app } = await fixture();
    const prepare = db.prepare.bind(db);
    let armed = true;
    try {
      (db as any).prepare = (sql: string) => {
        const statement = prepare(sql);
        if (sql === 'SELECT password_hash FROM admins WHERE username=?') {
          const get = statement.get.bind(statement);
          statement.get = ((...args: any[]) => {
            const result = get(...args) as any;
            if (armed) {
              armed = false;
              queueMicrotask(() => {
                if (mutation === 'version')
                  prepare(
                    'UPDATE account_profiles SET security_version=security_version+1 WHERE account_id=?',
                  ).run(id);
                else {
                  prepare('DELETE FROM admins WHERE username=?').run('owner');
                  prepare('INSERT INTO admins VALUES(?,?)').run(
                    'owner',
                    result.password_hash,
                  );
                  initAuthorization(db);
                }
              });
            }
            return result;
          }) as any;
        }
        return statement;
      };
      const result = await request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      });
      assert.equal(result.status, 401);
      assert.equal(
        (prepare('SELECT count(*) n FROM sessions').get() as any).n,
        0,
      );
    } finally {
      (db as any).prepare = prepare;
      db.close();
    }
  }
});
test('mail worker without ownership neither claims nor finishes jobs', async () => {
  const { db, id } = await fixture();
  try {
    process.env.SEDGE_SMTP_HOST = 'smtp.example';
    process.env.SEDGE_SMTP_FROM = 'security@example.com';
    enqueueSecurityMail(
      db,
      'ownership',
      id,
      'owner@example.com',
      'subject',
      'body',
    );
    let sends = 0;
    assert.equal(
      await runSecurityJobs(
        db,
        async () => {
          sends++;
        },
        () => false,
      ),
      false,
    );
    assert.equal(sends, 0);
    let owned = true;
    await runSecurityJobs(
      db,
      async () => {
        sends++;
        owned = false;
      },
      () => owned,
    );
    assert.equal(sends, 1);
    assert.equal(
      (db.prepare('SELECT state FROM security_mail_jobs').get() as any).state,
      'sending',
    );
  } finally {
    delete process.env.SEDGE_SMTP_HOST;
    delete process.env.SEDGE_SMTP_FROM;
    db.close();
  }
});
test('TOTP setup keeps old factor until confirmed and recovery rotation revokes older sessions', async () => {
  const { db, id } = await fixture();
  try {
    const app = createApp(db),
      initial = newSession(db, 'owner');
    let sessionCookie = `sedge_session=${initial.token}`,
      csrf = initial.csrfToken;
    async function admin(path: string, body: any, bindingCookie = '') {
      return app.request(path, {
        method: 'POST',
        headers: {
          origin: 'http://localhost:3000',
          'content-type': 'application/json',
          cookie: sessionCookie + (bindingCookie ? `; ${bindingCookie}` : ''),
          'x-csrf-token': csrf,
        },
        body: JSON.stringify(body),
      });
    }
    const pending = await admin('/api/admin/security/totp/setup', {}),
      setup = ((await pending.json()) as any).data,
      bind = cookie(pending, 'sedge_auth_binding');
    assert.equal(
      (db.prepare('SELECT count(*) n FROM account_totp').get() as any).n,
      0,
    );
    assert.ok(
      !(
        db
          .prepare('SELECT expected FROM auth_challenges WHERE id=?')
          .get(setup.challengeId) as any
      ).expected.includes(setup.secret),
    );
    assert.equal(
      (
        await admin(
          '/api/admin/security/totp/confirm',
          { challengeId: setup.challengeId, code: 'abc' },
          bind,
        )
      ).status,
      400,
    );
    const confirmed = await admin(
      '/api/admin/security/totp/confirm',
      {
        challengeId: setup.challengeId,
        code: generateSync({ secret: setup.secret }),
      },
      bind,
    );
    assert.equal(confirmed.status, 200);
    const enabled = ((await confirmed.json()) as any).data;
    assert.equal(enabled.recoveryCodes.length, 10);
    assert.equal(getSession(db, initial.token), null);
    sessionCookie = cookie(confirmed, 'sedge_session');
    csrf = enabled.session.csrfToken;
    const old = db
      .prepare('SELECT encrypted_secret FROM account_totp WHERE account_id=?')
      .get(id) as any;
    const replacement = await admin('/api/admin/security/totp/setup', {}),
      replacementData = ((await replacement.json()) as any).data;
    assert.equal(
      (
        db
          .prepare(
            'SELECT encrypted_secret FROM account_totp WHERE account_id=?',
          )
          .get(id) as any
      ).encrypted_secret,
      old.encrypted_secret,
    );
    const second = await admin(
      '/api/admin/security/totp/confirm',
      {
        challengeId: replacementData.challengeId,
        code: generateSync({ secret: replacementData.secret }),
      },
      cookie(replacement, 'sedge_auth_binding'),
    );
    assert.equal(second.status, 200);
    const secondData = ((await second.json()) as any).data;
    sessionCookie = cookie(second, 'sedge_session');
    csrf = secondData.session.csrfToken;
    const oldToken = sessionCookie.split('=')[1];
    const rotated = await admin(
      '/api/admin/security/recovery-codes/rotate',
      {},
    );
    assert.equal(rotated.status, 200);
    assert.equal(getSession(db, oldToken), null);
    assert.throws(() => consumeRecoveryCode(db, id, enabled.recoveryCodes[0]));
  } finally {
    db.close();
  }
});
test('restoring a legacy database without security tables still locks password login', async () => {
  const { db } = await fixture();
  try {
    for (const table of [
      'auth_challenges',
      'account_totp',
      'account_passkeys',
      'account_recovery_codes',
      'session_security',
      'security_state',
      'security_mail_jobs',
      'security_events',
    ])
      db.exec(`DROP TABLE ${table}`);
    resetSecurityAfterRestore(db);
    assert.throws(() => assertSecurityReady(db));
    const app = createApp(db);
    assert.equal(
      (
        await request(app, '/api/auth/login', {
          username: 'owner',
          password: 'long-test-password',
        })
      ).status,
      503,
    );
  } finally {
    db.close();
  }
});
test('missing encryption key never downgrades MFA and a registered passkey remains usable', async () => {
  const { db, id, app } = await fixture();
  const env = process.env.SEDGE_SECURITY_KEYRING_FILE;
  try {
    installTotp(db, id);
    const key = webauthnKey();
    db.prepare(
      'INSERT INTO account_passkeys VALUES(?,?,?,?,?,?,?,?,?,NULL)',
    ).run(
      key.id,
      id,
      Buffer.from(key.cose),
      0,
      '[]',
      'singleDevice',
      0,
      'Test device',
      now(),
    );
    delete process.env.SEDGE_SECURITY_KEYRING_FILE;
    const login = await request(app, '/api/auth/login', {
        username: 'owner',
        password: 'long-test-password',
      }),
      data = ((await login.json()) as any).data;
    assert.equal(data.next, 'totp');
    assert.equal(
      (
        await request(
          app,
          '/api/auth/mfa/verify',
          { challengeId: data.challengeId, code: '123456' },
          cookie(login, 'sedge_auth_binding'),
        )
      ).status,
      503,
    );
    assert.equal(
      (db.prepare('SELECT count(*) n FROM sessions').get() as any).n,
      0,
    );
    const options = await request(app, '/api/auth/passkeys/options', {}),
      body = ((await options.json()) as any).data;
    assert.equal(
      (
        await request(
          app,
          '/api/auth/passkeys/verify',
          {
            challengeId: body.challengeId,
            response: assertionResponse(key, body.options.challenge),
          },
          cookie(options, 'sedge_auth_binding'),
        )
      ).status,
      200,
    );
  } finally {
    process.env.SEDGE_SECURITY_KEYRING_FILE = env;
    db.close();
  }
});
test('email verification queues truthful delivery state and binds a one-use code to the current session', async () => {
  const { db, id } = await fixture();
  try {
    const app = createApp(db),
      s = newSession(db, 'owner'),
      headers = {
        origin: 'http://localhost:3000',
        'content-type': 'application/json',
        cookie: `sedge_session=${s.token}`,
        'x-csrf-token': s.csrfToken,
      };
    delete process.env.SEDGE_SMTP_HOST;
    delete process.env.SEDGE_SMTP_FROM;
    assert.equal(
      (
        await app.request('/api/admin/security/email/request', {
          method: 'POST',
          headers,
          body: JSON.stringify({ email: 'new@example.test' }),
        })
      ).status,
      503,
    );
    process.env.SEDGE_SMTP_HOST = 'smtp.example.test';
    process.env.SEDGE_SMTP_FROM = 'security@example.test';
    const sent = await app.request('/api/admin/security/email/request', {
        method: 'POST',
        headers,
        body: JSON.stringify({ email: 'new@example.test' }),
      }),
      data = ((await sent.json()) as any).data;
    assert.equal(data.state, 'queued');
    assert.equal(
      (
        db
          .prepare(
            'SELECT verified_email FROM account_profiles WHERE account_id=?',
          )
          .get(id) as any
      ).verified_email,
      null,
    );
    let message = '';
    await runSecurityJobs(db, async (mail) => {
      message = mail.text;
    });
    const code = /[0-9a-f]{32}/.exec(message)![0],
      body = JSON.stringify({ challengeId: data.challengeId, code });
    assert.equal(
      (
        await app.request('/api/admin/security/email/confirm', {
          method: 'POST',
          headers,
          body,
        })
      ).status,
      400,
    );
    const boundHeaders = {
      ...headers,
      cookie: headers.cookie + '; ' + cookie(sent, 'sedge_auth_binding'),
    };
    assert.equal(
      (
        await app.request('/api/admin/security/email/confirm', {
          method: 'POST',
          headers: boundHeaders,
          body,
        })
      ).status,
      200,
    );
    assert.equal(
      (
        db
          .prepare(
            'SELECT verified_email FROM account_profiles WHERE account_id=?',
          )
          .get(id) as any
      ).verified_email,
      'new@example.test',
    );
    assert.equal(
      (
        await app.request('/api/admin/security/email/confirm', {
          method: 'POST',
          headers: boundHeaders,
          body,
        })
      ).status,
      400,
    );
  } finally {
    delete process.env.SEDGE_SMTP_HOST;
    delete process.env.SEDGE_SMTP_FROM;
    db.close();
  }
});
function setCookieValue(response: Response, name: string) {
  return (
    response.headers.getSetCookie().find((x) => x.startsWith(name + '=')) || ''
  );
}
// node-server 适配器把真实对端放在 c.env.incoming，测试按同一形状注入。
function fromPeer(
  app: Hono,
  path: string,
  socket: Record<string, unknown>,
  headers: Record<string, string> = {},
  body: unknown = {},
) {
  return app.fetch(
    new Request(`http://localhost:3000${path}`, {
      method: 'POST',
      headers: {
        origin: 'http://localhost:3000',
        'content-type': 'application/json',
        ...headers,
      },
      body: JSON.stringify(body),
    }),
    { incoming: { socket } },
  );
}
test('network limit dimension is the peer address, and a forged X-Forwarded-For is ignored without TRUST_PROXY', async () => {
  const { db, app } = await fixture();
  const proxy = process.env.TRUST_PROXY;
  delete process.env.TRUST_PROXY;
  const login = { username: 'owner', password: 'long-test-password' };
  try {
    await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.10' },
      {},
      login,
    );
    await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.10' },
      {},
      login,
    );
    await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.11' },
      { 'x-forwarded-for': '203.0.113.10' },
      login,
    );
    const networks = (
      db
        .prepare(
          "SELECT key FROM rate_limits WHERE key LIKE 'security:network:%' ORDER BY key",
        )
        .all() as { key: string }[]
    ).map((r) => r.key.slice('security:network:'.length));
    assert.equal(
      networks.length,
      2,
      'distinct peers must not share one bucket',
    );
    assert.ok(!networks.includes('direct'), networks.join(','));
    assert.notEqual(networks[0], networks[1]);
    const recorded = (
      db
        .prepare('SELECT DISTINCT coarse_network n FROM security_events')
        .all() as { n: string }[]
    ).map((r) => r.n);
    assert.ok(recorded.length > 0 && recorded.length <= 2);
    assert.ok(
      recorded.every((n) => networks.includes(n)),
      recorded.join(','),
    );
    assert.ok(
      !JSON.stringify(networks).includes('203.0.113'),
      'raw addresses must not be stored',
    );
    process.env.TRUST_PROXY = '1';
    await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '198.51.100.7' },
      { 'x-forwarded-for': '198.51.100.9, 10.0.0.1' },
      login,
    );
    const trusted = (
      db
        .prepare(
          "SELECT key FROM rate_limits WHERE key LIKE 'security:network:%' AND key NOT IN (?,?)",
        )
        .all(...networks.map((n) => `security:network:${n}`)) as any[]
    ).map((r) => r.key);
    assert.equal(trusted.length, 1);
    assert.notEqual(trusted[0].slice('security:network:'.length), 'direct');
  } finally {
    if (proxy === undefined) delete process.env.TRUST_PROXY;
    else process.env.TRUST_PROXY = proxy;
    db.close();
  }
});
test('session and binding cookies are Secure exactly when the request is HTTPS', async () => {
  const { db, app } = await fixture();
  const env = process.env.NODE_ENV,
    proxy = process.env.TRUST_PROXY;
  delete process.env.NODE_ENV;
  delete process.env.TRUST_PROXY;
  const login = { username: 'owner', password: 'long-test-password' };
  try {
    const plain = await fromPeer(app, '/api/auth/passkeys/options', {
      remoteAddress: '203.0.113.12',
    });
    const plainLogin = await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.12' },
      {},
      login,
    );
    assert.ok(!setCookieValue(plain, 'sedge_auth_binding').includes('Secure'));
    assert.ok(setCookieValue(plain, 'sedge_auth_binding').includes('HttpOnly'));
    assert.ok(
      setCookieValue(plain, 'sedge_auth_binding').includes('Path=/api'),
    );
    assert.ok(!setCookieValue(plainLogin, 'sedge_session').includes('Secure'));
    assert.ok(setCookieValue(plainLogin, 'sedge_session').includes('HttpOnly'));
    const tls = await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.12', encrypted: true },
      {},
      login,
    );
    assert.ok(setCookieValue(tls, 'sedge_session').includes('Secure'));
    const tlsBinding = await fromPeer(app, '/api/auth/passkeys/options', {
      remoteAddress: '203.0.113.12',
      encrypted: true,
    });
    assert.ok(
      setCookieValue(tlsBinding, 'sedge_auth_binding').includes('Secure'),
    );
    const forged = await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.12' },
      { 'x-forwarded-proto': 'https' },
      login,
    );
    assert.ok(!setCookieValue(forged, 'sedge_session').includes('Secure'));
    process.env.TRUST_PROXY = '1';
    const terminated = await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.12' },
      { 'x-forwarded-proto': 'https, http' },
      login,
    );
    assert.ok(setCookieValue(terminated, 'sedge_session').includes('Secure'));
    const stillPlain = await fromPeer(
      app,
      '/api/auth/login',
      { remoteAddress: '203.0.113.12' },
      { 'x-forwarded-proto': 'http' },
      login,
    );
    assert.ok(!setCookieValue(stillPlain, 'sedge_session').includes('Secure'));
    assert.ok(
      setCookieValue(stillPlain, 'sedge_session').includes('SameSite=Strict'),
    );
  } finally {
    if (env === undefined) delete process.env.NODE_ENV;
    else process.env.NODE_ENV = env;
    if (proxy === undefined) delete process.env.TRUST_PROXY;
    else process.env.TRUST_PROXY = proxy;
    db.close();
  }
});
test('browser cross-site writes are refused even when the origin header is allowed or absent', async () => {
  const { db, app } = await fixture();
  try {
    const crossSite = await app.request('/api/auth/login', {
      method: 'POST',
      headers: {
        origin: 'http://localhost:3000',
        'content-type': 'application/json',
        'sec-fetch-site': 'cross-site',
      },
      body: JSON.stringify({
        username: 'owner',
        password: 'long-test-password',
      }),
    });
    assert.equal(crossSite.status, 403);
    assert.equal(((await crossSite.json()) as any).error.code, 'CSRF');
    assert.equal(
      (db.prepare('SELECT count(*) n FROM sessions').get() as any).n,
      0,
    );
    const headerless = await app.request('/api/auth/login', {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        username: 'owner',
        password: 'long-test-password',
      }),
    });
    assert.equal(
      headerless.status,
      403,
      'login still requires an allowed origin',
    );
    assert.equal(
      (
        await app.request('/api/auth/passkeys/options', {
          method: 'POST',
          headers: {
            origin: 'http://localhost:3000',
            'content-type': 'application/json',
            'sec-fetch-site': 'same-origin',
          },
          body: '{}',
        })
      ).status,
      200,
    );
  } finally {
    db.close();
  }
});
test('the keyring is cached per file revision, keeps the last valid ring and reports failures', async () => {
  const { db, id } = await fixture();
  const env = process.env.SEDGE_SECURITY_KEYRING_FILE;
  const errors: string[] = [];
  const original = console.error;
  console.error = (value: any) => errors.push(String(value));
  try {
    ring('one');
    // 时间戳先对齐到整毫秒，替换后再写回同一个值：只按 mtime+size 判定修订版本
    // 的实现会在这里必然命中旧缓存，继续使用已被替换掉的密钥。
    const pinned = new Date(Math.floor(statSync(ringPath).mtimeMs));
    utimesSync(ringPath, pinned, pinned);
    assert.equal(sealSecret(id, 'totp', 'cache-check').keyId, 'one');
    const before = statSync(ringPath);
    ring('two');
    utimesSync(ringPath, before.atime, before.mtime);
    assert.equal(
      statSync(ringPath).size,
      before.size,
      'the replacement must keep the size so the check stays meaningful',
    );
    assert.equal(
      sealSecret(id, 'totp', 'cache-check').keyId,
      'two',
      'a replaced keyring file must take effect without a restart',
    );
    writeFileSync(ringPath, '{"active":"broken"', { mode: 0o600 });
    assert.equal(
      sealSecret(id, 'totp', 'cache-check').keyId,
      'two',
      'an unreadable replacement keeps the last valid ring',
    );
    assert.equal(errors.length, 1);
    assert.ok(errors[0].includes('security_keyring_unavailable'));
    assert.ok(!errors[0].includes(key1) && !errors[0].includes(key2));
    rmSync(ringPath, { force: true });
    assert.equal(sealSecret(id, 'totp', 'cache-check').keyId, 'two');
    const fresh = join(dir, 'unusable.json');
    process.env.SEDGE_SECURITY_KEYRING_FILE = fresh;
    assert.throws(() => sealSecret(id, 'totp', 'cache-check'), {
      code: 'SECURITY_KEY_UNAVAILABLE',
    });
    writeFileSync(
      fresh,
      JSON.stringify({ active: 'one', keys: { one: 'short' } }),
      {
        mode: 0o600,
      },
    );
    assert.throws(() => sealSecret(id, 'totp', 'cache-check'), {
      code: 'SECURITY_KEY_UNAVAILABLE',
    });
    assert.equal(
      errors.length,
      2,
      'only the usable-file failures are reported',
    );
  } finally {
    console.error = original;
    ring();
    process.env.SEDGE_SECURITY_KEYRING_FILE = env;
    db.close();
  }
});
test('mail without a configured service never persists the body in cleartext', async () => {
  const { db, id } = await fixture();
  try {
    assert.equal(
      enqueueSecurityMail(
        db,
        'event-unavailable',
        id,
        'owner@example.com',
        'subject',
        'one-time-code-body',
      ),
      'unavailable',
    );
    const job = db
      .prepare(
        "SELECT state,body FROM security_mail_jobs WHERE event_id='event-unavailable'",
      )
      .get() as any;
    assert.equal(job.state, 'unavailable');
    assert.equal(job.body, '');
    process.env.SEDGE_SMTP_HOST = 'smtp.example.test';
    process.env.SEDGE_SMTP_FROM = 'security@example.test';
    try {
      enqueueSecurityMail(
        db,
        'event-queued',
        id,
        'owner@example.com',
        'subject',
        'one-time-code-body',
      );
      const queued = db
        .prepare(
          "SELECT state,body FROM security_mail_jobs WHERE event_id='event-queued'",
        )
        .get() as any;
      assert.equal(queued.state, 'queued');
      assert.equal(queued.body, 'one-time-code-body');
      let delivered = '';
      await runSecurityJobs(db, async (mail) => {
        delivered = mail.text;
      });
      assert.equal(delivered, 'one-time-code-body');
      assert.equal(
        (
          db
            .prepare(
              "SELECT body FROM security_mail_jobs WHERE event_id='event-queued'",
            )
            .get() as any
        ).body,
        '',
        'a delivered body must not stay in the database',
      );
    } finally {
      delete process.env.SEDGE_SMTP_HOST;
      delete process.env.SEDGE_SMTP_FROM;
    }
  } finally {
    db.close();
  }
});
test('actor resolution initializes an account created after startup but never probes unknown usernames', async () => {
  const db = openDb(':memory:');
  try {
    const encoded = await passwordHash('long-test-password');
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', encoded);
    initAuthorization(db);
    db.prepare(
      'INSERT INTO contents(id,path,revision,updated_at) VALUES(?,?,1,?)',
    ).run('post-1', '/post', now());
    resolveActor(db, 'owner');
    db.prepare('DELETE FROM content_ownership').run();
    assert.throws(() => resolveActor(db, 'absent-guest'), {
      code: 'ACCOUNT_UNAVAILABLE',
    });
    assert.equal(
      (db.prepare('SELECT count(*) n FROM content_ownership').get() as any).n,
      0,
      'an unknown username must not run the initialization transaction',
    );
    db.prepare('INSERT INTO admins VALUES(?,?)').run('setup-late', encoded);
    const actor = resolveActor(db, 'setup-late');
    assert.equal(actor.username, 'setup-late');
    assert.equal(
      (
        db
          .prepare('SELECT role FROM account_profiles WHERE account_id=?')
          .get(actor.accountId) as any
      ).role,
      'admin',
    );
    assert.equal(
      (db.prepare('SELECT count(*) n FROM account_profiles').get() as any).n,
      2,
      'initialization covers every account, not only the requested one',
    );
    assert.equal(
      (db.prepare('SELECT count(*) n FROM content_ownership').get() as any).n,
      1,
      'an account created after startup still initializes on first use',
    );
  } finally {
    db.close();
  }
});
test.after(() => {
  rmSync(dir, { recursive: true, force: true });
  delete process.env.SEDGE_SECURITY_KEYRING_FILE;
});

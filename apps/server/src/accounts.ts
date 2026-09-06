import { transferAssetOwnership, cancelAccountAssetWork } from './assets.ts';
import type { Hono } from 'hono';
import { z } from 'zod';
import { type Db, audit, now, uid } from './db.ts';
import { passwordHash, verifyPassword, rateLimit, hash } from './auth.ts';
import {
  authorize,
  resolveActor,
  requestActor,
  type AccountActor,
  type AccountRole,
} from './authorization.ts';
import { fail } from './errors.ts';
import { requireStepUp, securityEvent } from './security.ts';
const password = z.string().min(12).max(200);
const roles = z.enum(['owner', 'admin', 'editor', 'author']);
function listAccounts(db: Db, actor: AccountActor) {
  return (
    db
      .prepare(
        'SELECT a.id,p.*,u.username FROM admins u JOIN account_ids a ON a.username=u.username JOIN account_profiles p ON p.account_id=a.id ORDER BY u.username',
      )
      .all() as any[]
  )
    .filter(
      (r) =>
        actor.role === 'owner' ||
        ['author', 'editor'].includes(r.role) ||
        r.id === actor.accountId,
    )
    .map((r) => ({
      id: r.id,
      username: r.username,
      role: r.role,
      status: r.status,
      version: r.permissions_version,
      contentCount: (
        db
          .prepare(
            'SELECT count(*) n FROM content_ownership WHERE account_id=?',
          )
          .get(r.id) as any
      ).n,
      mediaCount: (
        db
          .prepare(
            "SELECT (SELECT count(*) FROM media_ownership WHERE account_id=?)+(SELECT count(*) FROM asset_sources WHERE account_id=? AND kind!='image') n",
          )
          .get(r.id, r.id) as any
      ).n,
    }));
}
function targetAccount(db: Db, id: string, key: 'id' | 'username' = 'id') {
  const row = db
    .prepare(
      `SELECT a.id,u.username,p.* FROM admins u JOIN account_ids a ON a.username=u.username JOIN account_profiles p ON p.account_id=a.id WHERE ${key === 'id' ? 'a.id' : 'u.username'}=?`,
    )
    .get(id) as any;
  return row ?? fail(404, 'NOT_FOUND', '账号不存在');
}
function manageTarget(actor: AccountActor, target: any, role?: AccountRole) {
  if (
    actor.role !== 'owner' &&
    (!['author', 'editor'].includes(target.role) ||
      (role && !['author', 'editor'].includes(role)))
  )
    fail(403, 'FORBIDDEN', '管理员只能管理作者和编辑账号');
}
function preserveOwner(
  db: Db,
  target: any,
  newRole = target.role,
  newStatus = target.status,
) {
  if (
    target.role === 'owner' &&
    target.status === 'active' &&
    (newRole !== 'owner' || newStatus !== 'active') &&
    (
      db
        .prepare(
          "SELECT count(*) n FROM account_profiles WHERE role='owner' AND status='active'",
        )
        .get() as any
    ).n <= 1
  )
    fail(409, 'LAST_OWNER', '至少保留一位有效所有者，请先转让所有权');
}
function revoke(db: Db, account: any, security = false) {
  db.prepare(
    `UPDATE account_profiles SET permissions_version=permissions_version+1${security ? ',security_version=security_version+1' : ''} WHERE account_id=?`,
  ).run(account.id);
  db.prepare('DELETE FROM sessions WHERE username=?').run(account.username);
  db.prepare('DELETE FROM auth_challenges WHERE account_id=?').run(account.id);
  db.prepare(
    "UPDATE publication_grants SET state='revoked' WHERE actor_id=?",
  ).run(account.id);
}
function teamOperation<T>(
  db: Db,
  actor: AccountActor,
  raw: { operationId: string },
  run: () => T,
): T {
  return db.transaction(() => {
    authorize(db, actor, 'team.manage');
    const digest = hash(JSON.stringify(raw));
    const old = db
      .prepare(
        'SELECT * FROM team_operations WHERE actor_id=? AND operation_id=?',
      )
      .get(actor.accountId, raw.operationId) as any;
    if (old) {
      if (old.request_hash !== digest)
        fail(409, 'OPERATION_CONFLICT', '这次操作内容已改变');
      return JSON.parse(old.result);
    }
    const result = run();
    db.prepare('INSERT INTO team_operations VALUES(?,?,?,?)').run(
      actor.accountId,
      raw.operationId,
      digest,
      JSON.stringify(result),
    );
    return result;
  })();
}
async function verifyCurrent(
  db: Db,
  username: string,
  currentPassword: string,
) {
  rateLimit(db, `account:${username}`, 10, 600);
  const row = db
    .prepare('SELECT password_hash FROM admins WHERE username=?')
    .get(username) as any;
  if (!row || !(await verifyPassword(currentPassword, row.password_hash)))
    fail(403, 'PASSWORD_INVALID', '当前密码不正确');
  return row.password_hash;
}
function recheckPassword(db: Db, username: string, expected: string) {
  if (
    (
      db
        .prepare('SELECT password_hash FROM admins WHERE username=?')
        .get(username) as any
    )?.password_hash !== expected
  )
    fail(409, 'ACCOUNT_CHANGED', '账号已更新，请重新登录');
}
export function registerAccountRoutes(app: Hono<any>, db: Db) {
  const actor = (c: any) => requestActor(db, c.get('session'));
  app.get('/api/admin/accounts', (c) =>
    c.json({ data: listAccounts(db, actor(c)) }),
  );
  app.post('/api/admin/accounts', async (c) => {
    const input = z
      .object({
        username: z
          .string()
          .trim()
          .regex(/^[\p{L}\p{N}_.@-]{1,80}$/u),
        password,
        currentPassword: z.string().max(500),
        role: roles.default('author'),
      })
      .strict()
      .parse(await c.req.json());
    const a = actor(c);
    authorize(db, a, 'team.manage');
    requireStepUp(db, c.get('session'));
    manageTarget(a, { role: input.role }, input.role);
    const expected = await verifyCurrent(db, a.username, input.currentPassword),
      encoded = await passwordHash(input.password);
    const result = db.transaction(() => {
      authorize(db, a, 'team.manage');
      requireStepUp(db, c.get('session'));
      recheckPassword(db, a.username, expected);
      if (
        db.prepare('SELECT 1 FROM admins WHERE username=?').get(input.username)
      )
        fail(409, 'ACCOUNT_EXISTS', '用户名已存在');
      const id = uid();
      db.prepare('INSERT INTO admins VALUES(?,?)').run(input.username, encoded);
      db.prepare('INSERT INTO account_ids VALUES(?,?)').run(input.username, id);
      db.prepare(
        "INSERT INTO account_profiles(account_id,role,status,created_at) VALUES(?,?,'active',?)",
      ).run(id, input.role, now());
      audit(db, 'account.create', id);
      return { id, username: input.username, role: input.role };
    })();
    return c.json({ data: result }, 201);
  });
  app.put('/api/admin/accounts/password', async (c) => {
    const input = z
      .object({ password, currentPassword: z.string().max(500) })
      .strict()
      .parse(await c.req.json());
    const a = actor(c);
    requireStepUp(db, c.get('session'));
    const expected = await verifyCurrent(db, a.username, input.currentPassword),
      encoded = await passwordHash(input.password);
    db.transaction(() => {
      authorize(db, a, 'security.self');
      requireStepUp(db, c.get('session'));
      recheckPassword(db, a.username, expected);
      db.prepare('UPDATE admins SET password_hash=? WHERE username=?').run(
        encoded,
        a.username,
      );
      revoke(db, { id: a.accountId, username: a.username }, true);
      audit(db, 'account.password', a.accountId);
      securityEvent(db, a.accountId, 'password_changed');
    })();
    return c.json({ data: { reauthenticate: true } });
  });
  for (const field of ['role', 'status'] as const)
    app.patch(`/api/admin/accounts/:id/${field}`, async (c) => {
      const input = z
        .object({
          operationId: z.uuid(),
          baseVersion: z.number().int().positive(),
          value: field === 'role' ? roles : z.enum(['active', 'disabled']),
        })
        .strict()
        .parse(await c.req.json());
      const a = actor(c);
      requireStepUp(db, c.get('session'));
      const id = c.req.param('id');
      return c.json({
        data: teamOperation(db, a, { ...input, id, field } as any, () => {
          const target = targetAccount(db, id);
          manageTarget(
            a,
            target,
            field === 'role' ? (input.value as AccountRole) : undefined,
          );
          if (target.permissions_version !== input.baseVersion)
            fail(409, 'ACCOUNT_CHANGED', '账号已更新，请重新读取');
          preserveOwner(
            db,
            target,
            field === 'role' ? input.value : target.role,
            field === 'status' ? input.value : target.status,
          );
          db.prepare(
            `UPDATE account_profiles SET ${field}=? WHERE account_id=?`,
          ).run(input.value, target.id);
          revoke(db, target, field === 'status');
          if (field === 'status' && input.value === 'disabled')
            cancelAccountAssetWork(db, target.id);
          audit(db, `account.${field}`, target.id);
          return { updated: true };
        }),
      });
    });
  app.patch('/api/admin/contents/:id/owner', async (c) => {
    const input = z
        .object({
          operationId: z.uuid(),
          baseVersion: z.number().int().positive(),
          accountId: z.uuid(),
        })
        .strict()
        .parse(await c.req.json()),
      a = actor(c),
      id = c.req.param('id');
    requireStepUp(db, c.get('session'));
    return c.json({
      data: teamOperation(db, a, { ...input, id } as any, () => {
        const target = targetAccount(db, input.accountId);
        if (target.status !== 'active')
          fail(400, 'ACCOUNT_UNAVAILABLE', '接收账号不可用');
        const row = db
          .prepare('SELECT revision FROM contents WHERE id=?')
          .get(id) as any;
        if (!row || row.revision !== input.baseVersion)
          fail(409, 'REVISION_CONFLICT', '内容已改变，请重新读取');
        db.prepare('INSERT OR REPLACE INTO content_ownership VALUES(?,?)').run(
          id,
          target.id,
        );
        audit(db, 'content.owner', id);
        return { transferred: true };
      }),
    });
  });
  app.delete('/api/admin/accounts/:username', async (c) => {
    const input = z
      .object({
        currentPassword: z.string().max(500),
        transferTo: z.uuid().optional(),
      })
      .strict()
      .parse(await c.req.json());
    const a = actor(c);
    requireStepUp(db, c.get('session'));
    const expected = await verifyCurrent(db, a.username, input.currentPassword);
    const id = c.req.param('username');
    db.transaction(() => {
      authorize(db, a, 'team.manage');
      requireStepUp(db, c.get('session'));
      recheckPassword(db, a.username, expected);
      const target = targetAccount(db, id, 'username');
      manageTarget(a, target);
      if (target.id === a.accountId)
        fail(400, 'ACCOUNT_SELF', '不能删除当前账号');
      preserveOwner(db, target, target.role, 'deleted');
      const count = (
        db
          .prepare(
            'SELECT (SELECT count(*) FROM content_ownership WHERE account_id=?)+(SELECT count(*) FROM media_ownership WHERE account_id=?)+(SELECT count(*) FROM asset_sources WHERE account_id=?) n',
          )
          .get(target.id, target.id, target.id) as any
      ).n;
      if (count && !input.transferTo)
        fail(409, 'TRANSFER_REQUIRED', '请先选择接收内容和素材的账号');
      if (input.transferTo) {
        const receiver = targetAccount(db, input.transferTo);
        if (receiver.id === target.id || receiver.status !== 'active')
          fail(400, 'INVALID_TRANSFER', '请选择其他有效账号');
        db.prepare(
          'UPDATE content_ownership SET account_id=? WHERE account_id=?',
        ).run(receiver.id, target.id);
        db.prepare(
          'UPDATE media_ownership SET account_id=? WHERE account_id=?',
        ).run(receiver.id, target.id);
        transferAssetOwnership(db, target.id, receiver.id);
      }
      cancelAccountAssetWork(db, target.id);
      revoke(db, target, true);
      db.prepare('INSERT INTO account_tombstones VALUES(?,?,?)').run(
        target.id,
        target.username,
        now(),
      );
      db.prepare(
        "UPDATE account_profiles SET status='deleted' WHERE account_id=?",
      ).run(target.id);
      db.prepare('DELETE FROM writing_operations WHERE username=?').run(target.username);
      db.prepare('DELETE FROM ops_requests WHERE actor=?').run(target.username);
      db.prepare('DELETE FROM admins WHERE username=?').run(target.username);
      audit(db, 'account.delete', target.id);
    })();
    return c.json({ data: { deleted: true } });
  });
  app.get('/api/admin/account/sessions', (c) =>
    c.json({
      data: (
        db
          .prepare(
            'SELECT token_hash,csrf,expires_at FROM sessions WHERE username=? AND expires_at>? ORDER BY expires_at DESC',
          )
          .all(c.get('session').username, now()) as any[]
      ).map((r) => ({
        id: r.token_hash,
        expiresAt: r.expires_at,
        current: r.csrf === c.get('session').csrfToken,
      })),
    }),
  );
  app.delete('/api/admin/account/sessions/:id', (c) => {
    db.prepare('DELETE FROM sessions WHERE username=? AND token_hash=?').run(
      c.get('session').username,
      c.req.param('id'),
    );
    audit(db, 'account.session.revoke', c.get('session').username);
    return c.json({ data: { revoked: true } });
  });
}

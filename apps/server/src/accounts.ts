import type { Hono } from 'hono';
import { z } from 'zod';
import { type Db, audit, now } from './db.ts';
import { passwordHash, verifyPassword, rateLimit } from './auth.ts';
import { fail } from './errors.ts';
type AdminApp = Hono<{
  Variables: { session: { username: string; csrfToken: string } };
}>;
const password = z.string().min(12).max(200);
async function authorize(db: Db, username: string, currentPassword: string) {
  rateLimit(db, `account:${username}`, 10, 600);
  const row = db
    .prepare('SELECT password_hash FROM admins WHERE username=?')
    .get(username) as { password_hash: string } | undefined;
  if (!row || !(await verifyPassword(currentPassword, row.password_hash)))
    fail(403, 'PASSWORD_INVALID', '当前密码不正确');
  return row.password_hash;
}
function recheck(db: Db, username: string, expected: string) {
  if (
    (
      db
        .prepare('SELECT password_hash FROM admins WHERE username=?')
        .get(username) as any
    )?.password_hash !== expected
  )
    fail(409, 'ACCOUNT_CHANGED', '账号已更新，请重新登录');
}
export function registerAccountRoutes(app: AdminApp, db: Db) {
  app.get('/api/admin/accounts', (c) =>
    c.json({
      data: db.prepare('SELECT username FROM admins ORDER BY username').all(),
    }),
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
      })
      .parse(await c.req.json());
    const me = c.get('session').username,
      expected = await authorize(db, me, input.currentPassword);
    const encoded = await passwordHash(input.password);
    db.transaction(() => {
      recheck(db, me, expected);
      if (
        db
          .prepare('SELECT username FROM admins WHERE username=?')
          .get(input.username)
      )
        fail(409, 'ACCOUNT_EXISTS', '用户名已存在');
      db.prepare('INSERT INTO admins VALUES(?,?)').run(input.username, encoded);
      audit(db, 'account.create', input.username);
    })();
    return c.json({ data: { username: input.username } }, 201);
  });
  app.put('/api/admin/accounts/password', async (c) => {
    const input = z
      .object({ password, currentPassword: z.string().max(500) })
      .parse(await c.req.json());
    const me = c.get('session').username,
      expected = await authorize(db, me, input.currentPassword),
      encoded = await passwordHash(input.password);
    db.transaction(() => {
      recheck(db, me, expected);
      db.prepare('UPDATE admins SET password_hash=? WHERE username=?').run(
        encoded,
        me,
      );
      db.prepare('DELETE FROM sessions WHERE username=?').run(me);
      audit(db, 'account.password', me);
    })();
    return c.json({ data: { reauthenticate: true } });
  });
  app.delete('/api/admin/accounts/:username', async (c) => {
    const input = z
      .object({ currentPassword: z.string().max(500) })
      .parse(await c.req.json());
    const me = c.get('session').username,
      name = c.req.param('username'),
      expected = await authorize(db, me, input.currentPassword);
    if (me === name) fail(400, 'ACCOUNT_SELF', '不能删除当前账号');
    db.transaction(() => {
      recheck(db, me, expected);
      if ((db.prepare('SELECT count(*) n FROM admins').get() as any).n <= 1)
        fail(400, 'LAST_ACCOUNT', '至少保留一个管理账号');
      db.prepare('DELETE FROM sessions WHERE username=?').run(name);
      db.prepare('DELETE FROM writing_operations WHERE username=?').run(name);
      if (!db.prepare('DELETE FROM admins WHERE username=?').run(name).changes)
        fail(404, 'NOT_FOUND', '账号不存在');
      audit(db, 'account.delete', name);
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

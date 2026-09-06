import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { openDb } from '../apps/server/src/db.ts';
import { createApp } from '../apps/server/src/app.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import { newSession, passwordHash } from '../apps/server/src/auth.ts';

async function collisionFixture() {
  const db = openDb(':memory:');
  const password = 'preflight-accounts-password';
  const encoded = await passwordHash(password);
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', encoded);
  initAuthorization(db);
  const targetId = randomUUID();
  // The UUID-named account precedes the account whose immutable ID matches it.
  for (const [username, id] of [
    [targetId, randomUUID()],
    ['intended', targetId],
  ]) {
    db.prepare('INSERT INTO admins VALUES(?,?)').run(username, encoded);
    db.prepare('INSERT INTO account_ids VALUES(?,?)').run(username, id);
    initAuthorization(db);
    db.prepare(
      "UPDATE account_profiles SET role='author' WHERE account_id=?",
    ).run(id);
  }
  const app = createApp(db);
  const session = newSession(db, 'owner');
  const request = (path: string, method: string, body: unknown) =>
    app.request(`/api/admin${path}`, {
      method,
      headers: {
        Origin: 'http://localhost:3000',
        Cookie: `sedge_session=${session.token}`,
        'X-CSRF-Token': session.csrfToken,
        'Content-Type': 'application/json',
      },
      body: JSON.stringify(body),
    });
  return { db, targetId, password, request };
}

test('account role mutations resolve immutable IDs independently of UUID-shaped usernames', async () => {
  const f = await collisionFixture();
  try {
    const response = await f.request(`/accounts/${f.targetId}/role`, 'PATCH', {
      operationId: randomUUID(),
      baseVersion: 1,
      value: 'admin',
    });
    assert.equal(response.status, 200);
    assert.equal(resolveActor(f.db, 'intended').role, 'admin');
    assert.equal(resolveActor(f.db, f.targetId).role, 'author');
  } finally {
    f.db.close();
  }
});

test('account deletion resolves the username namespace even when it matches another account ID', async () => {
  const f = await collisionFixture();
  try {
    // Exercise the reverse insertion order too: SQL OR must not pick the ID owner.
    f.db.exec('PRAGMA reverse_unordered_selects=ON');
    const response = await f.request(`/accounts/${f.targetId}`, 'DELETE', {
      currentPassword: f.password,
    });
    assert.equal(response.status, 200);
    assert.equal(
      f.db.prepare('SELECT 1 FROM admins WHERE username=?').get(f.targetId),
      undefined,
    );
    assert.ok(
      f.db.prepare('SELECT 1 FROM admins WHERE username=?').get('intended'),
    );
  } finally {
    f.db.close();
  }
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
  ownMedia,
} from '../apps/server/src/authorization.ts';
import {
  listTemplates,
  createTemplate,
  updateTemplate,
  deleteTemplate,
  templateSnapshot,
} from '../apps/server/src/templates.ts';
function fixture() {
  const db = openDb(':memory:');
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'not-used');
  initAuthorization(db);
  const owner = resolveActor(db, 'owner');
  for (const username of ['alice', 'bob'])
    db.prepare('INSERT INTO admins VALUES(?,?)').run(username, 'not-used');
  initAuthorization(db);
  db.prepare(
    "UPDATE account_profiles SET role='author' WHERE account_id!=?",
  ).run(owner.accountId);
  return {
    db,
    owner,
    alice: resolveActor(db, 'alice'),
    bob: resolveActor(db, 'bob'),
  };
}
test('templates separate builtins personal/shared visibility and optimistic writes', () => {
  const f = fixture();
  try {
    assert.equal(
      listTemplates(f.db, f.alice).filter((item) => item.builtin).length,
      4,
    );
    const a = createTemplate(f.db, f.alice, {
      name: '个人流程',
      body: '# 私有草稿',
      kind: 'post',
    });
    assert.ok(listTemplates(f.db, f.alice).some((item) => item.id === a.id));
    assert.ok(!listTemplates(f.db, f.bob).some((item) => item.id === a.id));
    assert.throws(
      () => templateSnapshot(f.db, f.bob, a.id, a.revision),
      /不存在或无权/,
    );
    assert.throws(
      () =>
        createTemplate(f.db, f.alice, {
          name: '不能共享',
          body: '文本',
          shared: true,
        }),
      /个人模板/,
    );
    const shared = createTemplate(f.db, f.owner, {
      name: '公共流程',
      body: '# 共享',
      shared: true,
    });
    assert.ok(listTemplates(f.db, f.bob).some((item) => item.id === shared.id));
    assert.throws(
      () =>
        updateTemplate(f.db, f.bob, shared.id, {
          name: '越权',
          body: 'x',
          baseRevision: 1,
        }),
      /自己的模板/,
    );
    const updated = updateTemplate(f.db, f.alice, a.id, {
      name: '个人流程2',
      body: '# 第二版',
      baseRevision: 1,
    });
    assert.equal(updated.revision, 2);
    assert.throws(() => templateSnapshot(f.db, f.alice, a.id, 1), /已更新/);
    assert.throws(
      () => deleteTemplate(f.db, f.alice, a.id, { baseRevision: 1 }),
      /已更新/,
    );
    deleteTemplate(f.db, f.alice, a.id, { baseRevision: 2 });
    assert.throws(() => templateSnapshot(f.db, f.alice, a.id, 2), /不存在/);
  } finally {
    f.db.close();
  }
});
test('template snapshots copy only safe metadata and enforce referenced media visibility', () => {
  const f = fixture();
  try {
    assert.throws(() =>
      createTemplate(f.db, f.alice, {
        name: '不安全默认值',
        body: '正文',
        defaultMetadata: {
          path: '/fixed',
          publishedAt: new Date().toISOString(),
        },
      }),
    );
    const id = randomUUID(),
      url = 'https://example.test/private.png';
    f.db
      .prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)')
      .run(
        id,
        'private',
        url,
        url,
        'private.png',
        'image/png',
        1,
        'hash',
        new Date().toISOString(),
      );
    ownMedia(f.db, id, f.alice);
    assert.throws(
      () =>
        createTemplate(f.db, f.bob, {
          name: '引用别人素材',
          body: `![图](${url})`,
        }),
      /无权/,
    );
    const template = createTemplate(f.db, f.alice, {
      name: '带插图',
      body: `![图](${url})`,
      defaultMetadata: { tags: ['原始'], commentEnabled: false },
    });
    const snapshot = templateSnapshot(f.db, f.alice, template.id, 1);
    snapshot.defaultMetadata.tags!.push('修改');
    assert.deepEqual(
      templateSnapshot(f.db, f.alice, template.id, 1).defaultMetadata.tags,
      ['原始'],
    );
    assert.ok(!('owner_id' in snapshot));
    assert.ok(!('path' in snapshot.defaultMetadata));
    f.db
      .prepare('UPDATE media_ownership SET account_id=? WHERE media_id=?')
      .run(f.bob.accountId, id);
    assert.throws(
      () => templateSnapshot(f.db, f.alice, template.id, 1),
      /无权/,
    );
  } finally {
    f.db.close();
  }
});
test('template create operation retries return the same object and recheck authorization', () => {
  const f = fixture();
  try {
    const operationId = randomUUID(),
      input = { operationId, name: '重试模板', body: '正文' };
    const a = createTemplate(f.db, f.alice, input),
      again = createTemplate(f.db, f.alice, input);
    assert.equal(a.id, again.id);
    assert.throws(
      () => createTemplate(f.db, f.alice, { ...input, body: '不同内容' }),
      /另一份模板/,
    );
    assert.equal(
      (
        f.db.prepare('SELECT COUNT(*) n FROM writing_templates').get() as {
          n: number;
        }
      ).n,
      1,
    );
    f.db
      .prepare(
        "UPDATE account_profiles SET status='disabled' WHERE account_id=?",
      )
      .run(f.alice.accountId);
    assert.throws(() => createTemplate(f.db, f.alice, input), /停用/);
  } finally {
    f.db.close();
  }
});

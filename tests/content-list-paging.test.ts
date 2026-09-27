import test from 'node:test';
import assert from 'node:assert/strict';
import { openDb } from '../apps/server/src/db.ts';
import { initAuthorization } from '../apps/server/src/authorization.ts';
import { listContents, saveContent } from '../apps/server/src/content.ts';
import {
  adminCommentPage,
  adminComments,
} from '../apps/server/src/interactions.ts';
import { newSession } from '../apps/server/src/auth.ts';
import { createApp } from '../apps/server/src/app.ts';

const article = (path: string, title: string, tags: string[] = []) => ({
  kind: 'post' as const,
  path,
  title,
  format: 'markdown' as const,
  body: `${title} 正文`,
  tags,
  categories: [],
});

function fixture() {
  const db = openDb(':memory:');
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'synthetic');
  initAuthorization(db);
  const owner = { accountId: '', role: 'owner', username: 'owner' } as any;
  const account = (
    db
      .prepare('SELECT id FROM account_ids WHERE username=?')
      .get('owner') as any
  ).id;
  owner.accountId = account;
  return { db, owner };
}

test('内容列表把权限、类型、搜索与分页下推到 SQL', () => {
  const { db, owner } = fixture();
  try {
    for (let i = 0; i < 7; i++)
      saveContent(
        db,
        article(`/post-${i}/`, `标题 ${i}`, i % 2 ? ['随笔'] : []),
      );
    saveContent(db, { ...article('/about/', '关于'), kind: 'page' as any });

    const all = listContents(db, owner, { kind: 'post', unpaged: true });
    assert.equal(all.items.length, 7);
    assert.equal(all.total, 7);

    const first = listContents(db, owner, { kind: 'post', pageSize: 3 });
    assert.equal(first.items.length, 3);
    assert.equal(first.total, 7);
    assert.equal(first.totalPages, 3);
    const second = listContents(db, owner, {
      kind: 'post',
      pageSize: 3,
      page: 2,
    });
    assert.deepEqual(
      new Set([
        ...first.items.map((x) => x.id),
        ...second.items.map((x) => x.id),
      ]).size,
      6,
    );

    const searched = listContents(db, owner, { kind: 'post', q: '随笔' });
    assert.equal(searched.items.length, 3);
    const byPath = listContents(db, owner, { kind: 'post', q: 'post-4' });
    assert.equal(byPath.items.length, 1);
    const page = listContents(db, owner, { kind: 'page' });
    assert.equal(page.items.length, 1);
    assert.equal(page.items[0].content.title, '关于');
    assert.equal(
      listContents(db, owner, { kind: 'post', status: 'draft' }).total,
      7,
    );
  } finally {
    db.close();
  }
});

test('作者只能列出自己名下的内容', () => {
  const { db } = fixture();
  try {
    const mine = saveContent(db, article('/mine/', '我的文章'));
    const author = {
      accountId: (db.prepare('SELECT id FROM account_ids LIMIT 1').get() as any)
        .id,
      role: 'author',
      username: 'author',
    } as any;
    saveContent(db, article('/theirs/', '别人的文章'));
    db.prepare('INSERT OR IGNORE INTO content_ownership VALUES(?,?)').run(
      mine.id,
      author.accountId,
    );
    const listed = listContents(db, author, { unpaged: true });
    assert.deepEqual(
      listed.items.map((x) => x.content.title),
      ['我的文章'],
    );
  } finally {
    db.close();
  }
});

test('内容列表分页时不再逐条授权', () => {
  const { db, owner } = fixture();
  try {
    for (let i = 0; i < 5; i++)
      saveContent(db, article(`/p-${i}/`, `条目 ${i}`));
    const prepare = db.prepare.bind(db);
    let statements = 0;
    db.prepare = ((sql: string) => {
      statements++;
      return prepare(sql);
    }) as typeof db.prepare;
    listContents(db, owner, { pageSize: 2 });
    assert.ok(
      statements <= 2,
      `expected at most a count and a page query, saw ${statements}`,
    );
  } finally {
    db.close();
  }
});

type AdminCommentRow = {
  id: string;
  subjectId: string;
  subjectTitle: string;
  moderationReason: string;
};

function seedComments(db: ReturnType<typeof openDb>, count: number) {
  const content = saveContent(db, article('/talk/', '留言测试'));
  for (let i = 0; i < count; i++) {
    db.prepare('INSERT INTO comments VALUES(?,?,?,?,?,?,?,?,?,?,?)').run(
      `comment-${i}`,
      content.id,
      null,
      `visitor-${i}`,
      `访客 ${i}`,
      '',
      '',
      `留言 ${i}`,
      'pending',
      0,
      new Date(Date.UTC(2026, 0, 1, 0, 0, i)).toISOString(),
    );
  }
  return content;
}

test('审核列表按游标分页，遍历完整且不重复', () => {
  const { db } = fixture();
  try {
    seedComments(db, 12);
    const seen: string[] = [];
    let cursor: string | null = null;
    for (let guard = 0; guard < 10; guard++) {
      const params = new URLSearchParams({ status: 'pending', limit: '5' });
      if (cursor) params.set('cursor', cursor);
      const page = adminCommentPage(db, {
        status: 'pending',
        limit: '5',
        cursor: cursor || undefined,
      });
      assert.ok(page.items.length <= 5);
      seen.push(...page.items.map((x: any) => x.id));
      if (!page.hasMore) break;
      assert.ok(page.nextCursor);
      cursor = page.nextCursor;
    }
    assert.equal(seen.length, 12);
    assert.equal(new Set(seen).size, 12);
    assert.equal(seen[0], 'comment-11');
  } finally {
    db.close();
  }
});

test('审核列表的失效游标被拒绝而不是回到第一页', () => {
  const { db } = fixture();
  try {
    seedComments(db, 3);
    assert.throws(
      () => adminCommentPage(db, { limit: '2', cursor: 'nonsense' }),
      /INVALID_CURSOR|分页游标无效/,
    );
    assert.throws(
      () => adminCommentPage(db, { status: 'nope', limit: '2' }),
      /审核状态无效/,
    );
    assert.equal(adminComments(db, 'pending').length, 3);
  } finally {
    db.close();
  }
});

test('审核列表在一页内批量读取审核原因与标题', () => {
  const { db } = fixture();
  try {
    const content = seedComments(db, 4);
    for (let i = 0; i < 4; i++)
      db.prepare('INSERT INTO comment_preferences VALUES(?,?,?)').run(
        `comment-${i}`,
        0,
        `原因 ${i}`,
      );
    const page = adminCommentPage(db, { status: 'pending', limit: '10' });
    const items = page.items as AdminCommentRow[];
    assert.equal(items.length, 4);
    assert.equal(
      items[0].subjectTitle,
      '留言测试',
      'subject title is resolved',
    );
    assert.ok(items.some((x) => x.moderationReason.startsWith('原因')));
    assert.equal(content.id, items[0].subjectId);
  } finally {
    db.close();
  }
});

test('后台接口同时支持旧的全量列表与新的分页形状', async () => {
  const { db } = fixture();
  try {
    const content = seedComments(db, 3);
    saveContent(db, article('/hello/', '你好'));
    const session = newSession(db, 'owner');
    const app = createApp(db);
    const cookie = `sedge_session=${session.token}`;
    const legacy = (await (
      await app.request('http://localhost:3000/api/admin/contents', {
        headers: { cookie },
      })
    ).json()) as any;
    assert.equal(Array.isArray(legacy.data), true);
    assert.equal(legacy.data.length, 2);
    const paged = (await (
      await app.request(
        'http://localhost:3000/api/admin/contents?kind=post&pageSize=1',
        { headers: { cookie } },
      )
    ).json()) as any;
    assert.equal(paged.data.items.length, 1);
    assert.equal(paged.data.total, 2);
    assert.equal(paged.data.totalPages, 2);
    const flatComments = (await (
      await app.request(
        'http://localhost:3000/api/admin/comments?status=pending',
        {
          headers: { cookie },
        },
      )
    ).json()) as any;
    assert.equal(flatComments.data.length, 3);
    const pageComments = (await (
      await app.request(
        'http://localhost:3000/api/admin/comments?status=pending&limit=2',
        { headers: { cookie } },
      )
    ).json()) as any;
    assert.equal(pageComments.data.items.length, 2);
    assert.equal(pageComments.data.hasMore, true);
    assert.ok(pageComments.data.nextCursor);
    const bad = await app.request(
      'http://localhost:3000/api/admin/comments?limit=2&cursor=bogus',
      { headers: { cookie } },
    );
    assert.equal(bad.status, 400);
    assert.equal(content.id, pageComments.data.items[0].subjectId);
  } finally {
    db.close();
  }
});

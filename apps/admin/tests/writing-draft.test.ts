import test from 'node:test';
import assert from 'node:assert/strict';
import { ContentInputSchema } from '../../../packages/contracts/src/index.ts';
import {
  recoveryKey,
  readRecovery,
  discoverRecoveries,
  revisionDifference,
  recoveryTab,
  documentInstance,
  prunableCopies,
  recoveryRetentionMs,
} from '../src/writing-draft.ts';
const content = () =>
  ContentInputSchema.parse({
    kind: 'post',
    format: 'markdown',
    title: '旧标题',
    path: '/test',
    body: '共同开头\n旧段落\n共同结尾',
  });
function storage() {
  const data = new Map<string, string>();
  return {
    get length() {
      return data.size;
    },
    key: (index: number) => [...data.keys()][index] ?? null,
    getItem: (key: string) => data.get(key) || null,
    setItem: (key: string, value: string) => {
      data.set(key, value);
    },
    removeItem: (key: string) => {
      data.delete(key);
    },
  };
}
test('恢复副本按账号和内容隔离，错误归属与损坏JSON拒绝读取', () => {
  const store = storage();
  const draft = {
    owner: 'alice',
    kind: 'post',
    content: content(),
    baseline: 'old',
    updatedAt: '2026-09-06',
    pending: null,
  };
  store.setItem(recoveryKey('alice', 'content-a:tab-1'), JSON.stringify(draft));
  assert.equal(
    readRecovery(store, 'alice', 'content-a:tab-1')?.content.title,
    '旧标题',
  );
  assert.equal(readRecovery(store, 'alice', 'content-a:tab-2'), null);
  assert.equal(readRecovery(store, 'bob', 'content-a:tab-1'), null);
  store.setItem(recoveryKey('bob', 'content-a'), JSON.stringify(draft));
  assert.equal(readRecovery(store, 'bob', 'content-a'), null);
  store.setItem(recoveryKey('alice', 'bad'), '{invalid');
  assert.equal(readRecovery(store, 'alice', 'bad'), null);
});
test('恢复线索可跨刷新保持但每个页面自取独立实例号，克隆的会话存储也互不冲突', () => {
  const a = storage(),
    b = storage();
  assert.equal(recoveryTab(a), recoveryTab(a));
  assert.notEqual(recoveryTab(a), recoveryTab(b));
  // A page opened with an opener inherits the whole sessionStorage, hint
  // included. The document instance is still generated per page, so the two
  // pages never address the same recovery key.
  const cloned = storage();
  cloned.setItem('sedge-writing-tab', recoveryTab(a));
  assert.equal(recoveryTab(cloned), recoveryTab(a));
  const first = documentInstance(),
    second = documentInstance();
  assert.notEqual(first, second);
  assert.notEqual(
    recoveryKey('alice', `content-a:${first}`),
    recoveryKey('alice', `content-a:${second}`),
  );
});
test('修订对比同时识别正文区间、元数据和嵌套SEO，不把baseRevision显示为变化', () => {
  const a = content(),
    b = {
      ...content(),
      body: '共同开头\n新段落\n共同结尾',
      title: '新标题',
      baseRevision: 2,
      features: {
        ...content().features,
        seo: {
          title: '搜索标题',
          description: '',
          canonical: '',
          noindex: false,
        },
      },
    };
  const diff = revisionDifference(a, b);
  assert.equal(diff.startLine, 2);
  assert.equal(diff.before, '旧段落');
  assert.equal(diff.after, '新段落');
  assert(diff.fields.some((x) => x.path === 'title'));
  assert(diff.fields.some((x) => x.path === 'features.seo.title'));
  assert(!diff.fields.some((x) => x.path === 'baseRevision'));
  assert.equal(revisionDifference(a, a).bodyChanged, false);
});

test('新标签页可发现同账号同内容遗留副本，自己标签页优先，其他按时间且最多八份', () => {
  const store = storage();
  for (let index = 0; index < 12; index++)
    store.setItem(
      recoveryKey('account-alice', `content-a:old-tab-${index}`),
      JSON.stringify({
        owner: 'account-alice',
        kind: 'post',
        content: { ...content(), title: `副本${index}` },
        baseline: 'old',
        pending: null,
        updatedAt: new Date(Date.UTC(2026, 8, 6, 0, index)).toISOString(),
      }),
    );
  store.setItem(
    recoveryKey('account-alice', 'content-other:old-tab'),
    JSON.stringify({
      owner: 'account-alice',
      content: content(),
      baseline: 'old',
      updatedAt: '2026-09-06',
    }),
  );
  const reopened = discoverRecoveries(
    store,
    'account-alice',
    'content-a',
    'new-tab',
  );
  assert.equal(reopened.length, 8);
  assert.equal(reopened[0].draft.content.title, '副本11');
  assert(reopened.every((x) => !x.ownDocument));
  const own = discoverRecoveries(
    store,
    'account-alice',
    'content-a',
    'old-tab-0',
  );
  assert.equal(own[0].draft.content.title, '副本0');
  assert.equal(own[0].ownDocument, true);
  assert.equal(own[1].draft.content.title, '副本11');
  assert.equal(
    discoverRecoveries(store, 'account-recreated-alice', 'content-a', 'new-tab')
      .length,
    0,
  );
  assert.equal(
    discoverRecoveries(store, 'account-alice', 'content-a-extra', 'new-tab')
      .length,
    0,
  );
});

test('两个共享会话存储的页面各自保留副本，清理不会删掉对方的未保存内容', () => {
  const store = storage();
  const session = storage();
  session.setItem('sedge-writing-tab', 'cloned-hint');
  const pageA = documentInstance(),
    pageB = documentInstance();
  // Both pages inherited the same hint, so the old tab id cannot own a copy.
  assert.equal(recoveryTab(session), 'cloned-hint');
  const write = (instance: string, title: string) => {
    const key = recoveryKey('alice', `content-a:${instance}`);
    store.setItem(
      key,
      JSON.stringify({
        owner: 'alice',
        kind: 'post',
        producerId: instance,
        content: { ...content(), title },
        baseline: 'old',
        pending: null,
        updatedAt: '2026-09-06T00:00:00.000Z',
      }),
    );
    return key;
  };
  const keyA = write(pageA, '页面A未保存'),
    keyB = write(pageB, '页面B未保存');
  assert.notEqual(keyA, keyB);
  // A page that became clean removes only its own copy.
  store.removeItem(recoveryKey('alice', `content-a:${pageA}`));
  assert.equal(readRecovery(store, 'alice', `content-a:${pageA}`), null);
  assert.equal(
    readRecovery(store, 'alice', `content-a:${pageB}`)?.content.title,
    '页面B未保存',
  );
  // A page that is clean prunes only duplicates and expired copies.
  const now = Date.parse('2026-09-06T01:00:00.000Z');
  store.setItem(
    recoveryKey('alice', 'content-a:stale'),
    JSON.stringify({
      owner: 'alice',
      kind: 'post',
      producerId: 'stale',
      content: { ...content(), title: '页面B未保存' },
      baseline: 'old',
      pending: null,
      updatedAt: new Date(now - 1000).toISOString(),
    }),
  );
  store.setItem(
    recoveryKey('alice', 'content-a:old'),
    JSON.stringify({
      owner: 'alice',
      kind: 'post',
      producerId: 'old',
      content: { ...content(), title: '更早的副本' },
      baseline: 'old',
      pending: null,
      updatedAt: new Date(now - recoveryRetentionMs - 1000).toISOString(),
    }),
  );
  const prunable = prunableCopies(
    store,
    'alice',
    'content-a',
    pageB,
    now,
  ).map((item) => item.reason);
  assert.deepEqual(prunable.sort(), ['duplicate', 'expired']);
  // The other live page's different content is never prunable.
  assert.equal(
    readRecovery(store, 'alice', 'content-a:old')?.content.title,
    '更早的副本',
  );
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { ContentInputSchema } from '../../../packages/contracts/src/index.ts';
import {
  recoveryKey,
  readRecovery,
  discoverRecoveries,
  revisionDifference,
  recoveryTab,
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
test('每个标签页的恢复编号可跨刷新保持', () => {
  const a = storage(),
    b = storage();
  assert.equal(recoveryTab(a), recoveryTab(a));
  assert.notEqual(recoveryTab(a), recoveryTab(b));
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
  assert(reopened.every((x) => !x.ownTab));
  const own = discoverRecoveries(
    store,
    'account-alice',
    'content-a',
    'old-tab-0',
  );
  assert.equal(own[0].draft.content.title, '副本0');
  assert.equal(own[0].ownTab, true);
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

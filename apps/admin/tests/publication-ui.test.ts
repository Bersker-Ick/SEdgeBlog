import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { runInNewContext } from 'node:vm';
import * as vue from 'vue';
import ts from 'typescript';

async function harness(
  file: string,
  exposed: string,
  role: string,
  props: Record<string, unknown> = {},
) {
  const path = new URL(`../src/${file}.vue`, import.meta.url);
  const source = (await readFile(path, 'utf8')).match(
    /<script setup lang="ts">([\s\S]*?)<\/script>/,
  )![1];
  const code = ts.transpileModule(
    source + `\nObject.assign(exports,{${exposed}});`,
    {
      compilerOptions: {
        target: ts.ScriptTarget.ES2023,
        module: ts.ModuleKind.CommonJS,
      },
    },
  ).outputText;
  const require = createRequire(path),
    exports: any = {},
    scope = vue.effectScope();
  const session = vue.ref({
    role,
    username: 'tester',
    accountId: 'test-account',
  });
  const writes: { path: string; method: string; body: any }[] = [],
    reads: string[] = [];
  const store = new Map<string, string>();
  let failWrite: Error | undefined;
  const api = async (path: string) => {
    reads.push(path);
    return path === '/admin/writing/settings'
      ? { availableTargets: ['test-target'] }
      : [];
  };
  const send = async (path: string, method: string, body: unknown) => {
    writes.push({ path, method, body });
    if (failWrite) throw failWrite;
    return {};
  };
  scope.run(() =>
    runInNewContext(code, {
      exports,
      require: (name: string) =>
        name === 'vue'
          ? {
              ...vue,
              onMounted: () => {},
              onBeforeUnmount: () => {},
              onUnmounted: () => {},
            }
          : name === 'vue-router'
            ? {
                useRouter: () => ({
                  push: async () => {},
                  replace: async () => {},
                }),
                useRoute: () => ({ query: {} }),
                onBeforeRouteLeave: () => {},
              }
            : name === '../api'
              ? {
                  api,
                  send,
                  session,
                  dateText: (value: string) => value,
                  ApiFailure: Error,
                }
              : name.endsWith('/confirmation')
                ? { confirmAction: async () => true }
                : name.endsWith('.vue')
                  ? {}
                  : require(name),
      defineProps: () => vue.reactive(props),
      crypto,
      console,
      setTimeout,
      clearTimeout,
      localStorage: {
        getItem: (key: string) => store.get(key) || null,
        setItem: (key: string, value: string) => store.set(key, value),
        removeItem: (key: string) => store.delete(key),
      },
    }),
  );
  await vue.nextTick();
  return {
    state: exports,
    session,
    writes,
    reads,
    fail: (value?: Error) => {
      failWrite = value;
    },
    close: () => scope.stop(),
  };
}

test('content list refuses author publication and preserves administrator override reason in its batch', async () => {
  const h = await harness(
    'views/ContentList',
    'items,selected,publish,publishReason,batchPending,permissions',
    'author',
    { kind: 'post' },
  );
  try {
    h.state.items.value = [
      { id: 'content-1', revision: 3, content: { kind: 'post' } },
    ];
    h.state.selected.value = ['content-1'];
    await h.state.publish();
    assert.equal(h.writes.length, 0);
    assert.equal(h.state.permissions.value.publish, false);
    h.session.value.role = 'admin';
    h.state.publishReason.value = '  负责人确认本次紧急修正  ';
    await h.state.publish();
    assert.equal(h.writes[0].path, '/admin/writing/batch');
    assert.equal(h.writes[0].body.reason, '负责人确认本次紧急修正');
    assert.equal(h.writes[0].body.selections[0].revision, 3);
  } finally {
    h.close();
  }
});

test('release actions reject editor retry and rollback but send administrator reason', async () => {
  const h = await harness(
    'views/Releases',
    'action,publishReason,permissions',
    'editor',
  );
  try {
    await h.state.action({ id: 'release-1' }, 'retry');
    await h.state.action({ id: 'release-1' }, 'rollback');
    assert.equal(h.writes.length, 0);
    assert.equal(h.state.permissions.value.override, false);
    h.session.value.role = 'owner';
    h.state.publishReason.value = '重新核对旧稿后恢复';
    await h.state.action({ id: 'release-1' }, 'rollback');
    assert.equal(h.writes[0].path, '/admin/releases/release-1/rollback');
    assert.equal(h.writes[0].body.reason, '重新核对旧稿后恢复');
  } finally {
    h.close();
  }
});

test('schedule uses writer-visible targets, retries the same operation and sends override reason', async () => {
  const h = await harness(
    'components/SchedulePublish',
    'load,action,scheduledAt,publishReason,selected',
    'admin',
    { contentId: 'content-1', revision: 7 },
  );
  try {
    await h.state.load();
    assert.ok(h.reads.includes('/admin/writing/settings'));
    assert.ok(!h.reads.includes('/admin/operations'));
    h.state.scheduledAt.value = new Date(Date.now() + 3600000).toISOString();
    h.state.publishReason.value = '已由负责人复核';
    h.fail(new Error('response lost'));
    await h.state.action('create');
    h.fail();
    await h.state.action('create');
    assert.equal(h.writes.length, 2);
    assert.equal(h.writes[0].body.reason, '已由负责人复核');
    assert.equal(h.writes[0].body.operationId, h.writes[1].body.operationId);
    assert.deepEqual([...h.writes[0].body.targets], ['test-target']);
    h.session.value.role = 'author';
    await h.state.action('create');
    assert.equal(h.writes.length, 2);
  } finally {
    h.close();
  }
});

test('review actions require a reviewer other than the author and publication of an approved revision', async () => {
  const h = await harness(
    'views/Reviews',
    'act,selected,mayReview,note',
    'editor',
  );
  try {
    h.state.selected.value = {
      id: 'review-1',
      contentId: 'content-1',
      revision: 4,
      version: 2,
      state: 'submitted',
      submittedBy: 'test-account',
    };
    await h.state.act('approved');
    await h.state.act('publish');
    assert.equal(h.writes.length, 0);
    assert.equal(h.state.mayReview.value, false);
    h.state.selected.value.submittedBy = 'another-account';
    h.state.selected.value.state = 'approved';
    await h.state.act('publish');
    assert.equal(h.writes[0].path, '/admin/publish');
    assert.equal(h.writes[0].body.selections[0].revision, 4);
  } finally {
    h.close();
  }
});

test('theme publication is unavailable to editors and includes administrator override reason', async () => {
  const h = await harness(
    'views/Themes',
    'state,editingDigest,baseline,options,preview,previewFresh,publishReason,canPublish,publishPreview',
    'editor',
  );
  try {
    const digest = 'a'.repeat(64);
    h.state.state.value = {
      selectedDigest: digest,
      previewAvailable: true,
      themes: [
        {
          packageDigest: digest,
          enabled: true,
          manifest: { id: 'theme-a', name: 'Theme A', version: '1.0.0' },
          config: { revision: 1, values: {} },
        },
      ],
    };
    h.state.editingDigest.value = digest;
    h.state.baseline.value = '{}';
    h.state.preview.value = {
      id: 'preview-1',
      state: 'ready',
      expiresAt: new Date(Date.now() + 3600000).toISOString(),
      theme: { packageDigest: digest, configRevision: 1, version: '1.0.0' },
    };
    h.state.previewFresh.value = true;
    assert.equal(h.state.canPublish.value, false);
    await h.state.publishPreview();
    assert.equal(h.writes.length, 0);
    h.session.value.role = 'owner';
    assert.equal(h.state.canPublish.value, true);
    h.state.publishReason.value = '已核对预览内的全部稿件';
    await h.state.publishPreview();
    assert.equal(h.writes[0].path, '/admin/theme-previews/preview-1/publish');
    assert.equal(h.writes[0].body.reason, '已核对预览内的全部稿件');
  } finally {
    h.close();
  }
});

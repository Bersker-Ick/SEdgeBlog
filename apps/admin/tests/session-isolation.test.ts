import test from 'node:test';
import assert from 'node:assert/strict';
import { api, download, session, ApiFailure } from '../src/api.ts';
import { readFile } from 'node:fs/promises';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';

test('旧请求迟到的 401 不会注销重新登录后的会话', async () => {
  const originalFetch = globalThis.fetch;
  try {
    for (const call of [
      () => api('/admin/contents'),
      () => download('/admin/backups/file', 'backup.zip'),
    ]) {
      session.value = { username: 'alice', csrfToken: 'old' };
      let resolve!: (response: Response) => void;
      globalThis.fetch = () =>
        new Promise<Response>((done) => {
          resolve = done;
        });
      const result = call();
      session.value = { username: 'bob', csrfToken: 'new' };
      resolve(
        new Response(JSON.stringify({ error: { code: 'UNAUTHORIZED' } }), {
          status: 401,
        }),
      );
      await assert.rejects(result);
      assert.equal(session.value?.username, 'bob');
      assert.equal(session.value?.csrfToken, 'new');
    }
    globalThis.fetch = async () => new Response('{}', { status: 401 });
    await assert.rejects(api('/admin/contents'), ApiFailure);
    assert.equal(session.value, null);
  } finally {
    globalThis.fetch = originalFetch;
    session.value = null;
  }
});

test('工作台保留同账号重新登录的编辑状态并在换账号时更换组件身份', async () => {
  const file = await readFile(
    new URL('../src/App.vue', import.meta.url),
    'utf8',
  );
  const source = file.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
  const code = ts.transpileModule(
    source + '\nObject.assign(exports,{workspaceIdentity,entered});',
    {
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2023,
      },
    },
  ).outputText;
  const current = vue.ref<any>(null),
    exports: any = {},
    scope = vue.effectScope();
  try {
    scope.run(() =>
      runInNewContext(code, {
        exports,
        require: (name: string) =>
          name === 'vue'
            ? { ...vue, onMounted: () => {} }
            : name === 'vue-router'
              ? { useRouter: () => ({}), useRoute: () => ({}) }
              : name === './api'
                ? { session: current }
                : {},
      }),
    );
    current.value = { username: 'alice', accountId: 'account-a' };
    await vue.nextTick();
    assert.equal(exports.workspaceIdentity.value, 'account-a:');
    current.value = null;
    await vue.nextTick();
    assert.equal(exports.workspaceIdentity.value, 'account-a:');
    current.value = { username: 'alice', accountId: 'account-a' };
    await vue.nextTick();
    assert.equal(exports.workspaceIdentity.value, 'account-a:');
    current.value = { username: 'bob', accountId: 'account-b' };
    await vue.nextTick();
    assert.equal(exports.workspaceIdentity.value, 'account-b:');
    current.value = { username: 'bob', accountId: 'account-b', role: 'author' };
    await vue.nextTick();
    assert.equal(exports.workspaceIdentity.value, 'account-b:author');
    assert.match(file, /:key="workspaceIdentity"/);
  } finally {
    scope.stop();
  }
});

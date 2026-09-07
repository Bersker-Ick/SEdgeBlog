import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';
import { ScanPolicyInputSchema } from '@sedge/contracts';
import { ApiFailure } from '../src/api.ts';

async function harness(storage = new Map<string, string>()) {
  const source = (
    await readFile(
      new URL('../src/components/ScanPolicySettings.vue', import.meta.url),
      'utf8',
    )
  ).match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
  const current = vue.ref<any>({
    accountId: 'owner-a',
    username: 'alice',
    role: 'owner',
  });
  const state: any = {
    revision: 1,
    enabled: true,
    updatedAt: '2026-09-06T00:00:00Z',
  };
  const calls: any[] = [];
  let failure: unknown = null;
  let read: () => Promise<any> = async () => ({ ...state });
  const exports: any = {};
  const scope = vue.effectScope();
  scope.run(() =>
    runInNewContext(
      ts.transpileModule(
        source +
          '\nObject.assign(exports,{policy,enabled,busy,error,unconfirmed,load,save});',
        {
          compilerOptions: {
            module: ts.ModuleKind.CommonJS,
            target: ts.ScriptTarget.ES2023,
          },
        },
      ).outputText,
      {
        exports,
        crypto: { randomUUID },
        sessionStorage: {
          getItem: (key: string) => storage.get(key) || null,
          setItem: (key: string, value: string) => storage.set(key, value),
          removeItem: (key: string) => storage.delete(key),
        },
        require: (name: string) =>
          name === 'vue'
            ? { ...vue, onBeforeUnmount: () => {} }
            : name === '@sedge/contracts'
              ? { ScanPolicyInputSchema }
              : name === '../api'
                ? {
                    session: current,
                    ApiFailure,
                    api: () => read(),
                    send: async (
                      _path: string,
                      _method: string,
                      value: any,
                    ) => {
                      calls.push(value);
                      if (failure) throw failure;
                      Object.assign(state, {
                        revision: state.revision + 1,
                        enabled: value.enabled,
                      });
                      return { ...state };
                    },
                  }
                : {},
      },
    ),
  );
  await vue.nextTick();
  await Promise.resolve();
  return {
    ...exports,
    current,
    state,
    calls,
    storage,
    fail: (value: unknown) => {
      failure = value;
    },
    read: (value: () => Promise<any>) => {
      read = value;
    },
    close: () => scope.stop(),
  };
}

test('病毒检查变更跨二次验证保留同一操作和版本，成功后清理待提交状态', async () => {
  const storage = new Map<string, string>();
  const first = await harness(storage);
  first.enabled.value = false;
  first.fail(new ApiFailure(403, 'STEP_UP_REQUIRED', '请验证身份'));
  await first.save();
  assert.equal(first.calls.length, 1);
  assert.equal(first.policy.value.enabled, true);
  assert.equal(storage.size, 1);
  const operation = first.calls[0].operationId;
  first.close();
  const second = await harness(storage);
  try {
    assert.equal(second.enabled.value, false);
    await second.save();
    assert.equal(second.calls[0].operationId, operation);
    assert.equal(second.calls[0].baseRevision, 1);
    assert.equal(second.policy.value.enabled, false);
    assert.equal(storage.size, 0);
  } finally {
    second.close();
  }
});

test('病毒检查并发冲突要求重新读取，新的提交使用服务器最新版本', async () => {
  const h = await harness();
  try {
    h.enabled.value = false;
    h.fail(new ApiFailure(409, 'SCAN_POLICY_CONFLICT', '设置已更新'));
    await h.save();
    assert.equal(h.unconfirmed.value, true);
    await h.save();
    assert.equal(h.calls.length, 1);
    h.state.revision = 2;
    h.fail(null);
    await h.load();
    assert.equal(h.enabled.value, true);
    assert.equal(h.unconfirmed.value, false);
    h.enabled.value = false;
    await h.save();
    assert.equal(h.calls[1].baseRevision, 2);
    assert.notEqual(h.calls[1].operationId, h.calls[0].operationId);
  } finally {
    h.close();
  }
});

test('病毒检查结果未知时核对当前状态；切换账号后忽略旧读取结果', async () => {
  const h = await harness();
  try {
    h.enabled.value = false;
    h.fail(new ApiFailure(0, 'NETWORK', '网络中断'));
    await h.save();
    assert.equal(h.unconfirmed.value, true);
    h.state.enabled = false;
    h.state.revision = 2;
    await h.load();
    assert.equal(h.enabled.value, false);
    assert.equal(h.storage.size, 0);
    let resolve!: (value: any) => void;
    h.read(
      () =>
        new Promise((done) => {
          resolve = done;
        }),
    );
    const old = h.load();
    const resolveOld = resolve;
    h.current.value = { accountId: 'admin-b', username: 'bob', role: 'admin' };
    await vue.nextTick();
    const resolveCurrent = resolve;
    resolveCurrent({
      revision: 3,
      enabled: true,
      updatedAt: h.state.updatedAt,
    });
    await Promise.resolve();
    resolveOld({ revision: 1, enabled: false, updatedAt: h.state.updatedAt });
    await old;
    assert.equal(h.policy.value.revision, 3);
    assert.equal(h.enabled.value, true);
    // A non-owner cannot submit even if the local checkbox value changes.
    h.enabled.value = false;
    const count = h.calls.length;
    await h.save();
    assert.equal(h.calls.length, count);
  } finally {
    h.close();
  }
});

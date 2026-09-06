import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as loading from '../src/page-loading.ts';

test('工作台路由和懒加载错误显示恢复状态，保留当前页面且不自动刷新', async () => {
  const code = ts.transpileModule(
    await readFile(new URL('../src/main.ts', import.meta.url), 'utf8'),
    {
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2023,
      },
    },
  ).outputText;
  const listeners = new Map<string, () => void>();
  let routeError!: () => void;
  let afterEach!: (to: unknown, from: unknown, failure?: unknown) => void;
  let reloads = 0;
  const router = {
    onError: (callback: () => void) => {
      routeError = callback;
    },
    afterEach: (callback: typeof afterEach) => {
      afterEach = callback;
    },
  };
  const app = { use: () => app, mount: () => {} };
  try {
    loading.clearPageLoadFailure();
    runInNewContext(code, {
      exports: {},
      require: (name: string) =>
        name === 'vue'
          ? { createApp: () => app }
          : name === 'vue-router'
            ? { createRouter: () => router, createWebHistory: () => ({}) }
            : name === './page-loading'
              ? loading
              : {},
      window: {
        addEventListener: (name: string, callback: () => void) =>
          listeners.set(name, callback),
        location: {
          reload: () => {
            reloads++;
          },
        },
      },
    });
    routeError();
    assert.equal(loading.pageLoadFailed.value, true);
    afterEach({}, {}, new Error('navigation failed'));
    assert.equal(loading.pageLoadFailed.value, true);
    afterEach({}, {});
    assert.equal(loading.pageLoadFailed.value, false);
    listeners.get('vite:preloadError')!();
    assert.equal(loading.pageLoadFailed.value, true);
    assert.equal(reloads, 0);
  } finally {
    loading.clearPageLoadFailure();
  }
});

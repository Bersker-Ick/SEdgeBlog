import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createMemoryHistory, createRouter } from 'vue-router';
import { routes } from '../src/routes.ts';

test('未知后台路径显示缺页页面，不再静默跳到文章列表', async () => {
  const router = createRouter({ history: createMemoryHistory(), routes });
  const resolved = router.resolve('/posts/edited/somewhere-else');
  assert.equal(resolved.path, '/posts/edited/somewhere-else');
  assert.equal(resolved.matched.at(-1)?.path, '/:pathMatch(.*)*');
  const view = resolved.matched.at(-1)?.components.default;
  const source = await readFile(
    new URL('../src/views/NotFound.vue', import.meta.url),
    'utf8',
  );
  assert.ok(
    source.includes('页面不存在') && source.includes('to="/posts"'),
    '缺页页面要说明页面不存在并给出返回链接',
  );
  assert.equal(typeof view, 'function', '缺页路由必须懒加载一个真实视图');
});

test('登录前的未知路径不会渲染后台视图', async () => {
  // App.vue renders the login form from the session alone, so a stray address is
  // answered with Login and no route component is ever mounted.
  const app = await readFile(
    new URL('../src/App.vue', import.meta.url),
    'utf8',
  );
  assert.ok(
    /v-else-if="!session"[\s\S]*<Login/.test(app),
    '没有会话时必须先显示登录表单',
  );
  const catchAll = routes.at(-1)!;
  assert.equal(catchAll.redirect, undefined);
});

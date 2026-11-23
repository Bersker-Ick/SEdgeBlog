import test from 'node:test';
import assert from 'node:assert/strict';
import { createApp } from '../apps/server/src/app.ts';
import { openDb } from '../apps/server/src/db.ts';

// CVE-2026-126358 / GHSA-h7mg-cq63-vhpq：RegExpRouter 在带编码行终止符的路径上
// 跳过通配中间件，导致 `app.use('/api/*')` 里的鉴权与响应头对该请求不生效。
// hono 4.13.16 修复，本仓库锁在 4.13.20。这里断言的是「中间件确实跑了」，
// 不是「路由匹配了」——即使路径不合法返回 404，第一层中间件也必须先执行。
test('通配中间件对带编码行终止符的路径仍然生效', async () => {
  const db = openDb(':memory:');
  try {
    const app = createApp(db);
    const paths = [
      '/api/admin/accounts',
      '/api/admin/accounts%0A',
      '/api/admin/accounts%0D',
      '/api/admin/accounts%E2%80%A8',
      '/api/admin/accounts%E2%80%A9',
      '/api/not-a-route%0A',
    ];
    for (const path of paths) {
      const response = await app.fetch(
        new Request(`http://localhost:3000${path}`, {
          headers: { origin: 'http://localhost:3000' },
        }),
      );
      assert.equal(
        response.headers.get('cache-control'),
        'no-store',
        `${path} 缺少 /api/* 第一层中间件设置的 Cache-Control`,
      );
      assert.equal(
        response.headers.get('x-content-type-options'),
        'nosniff',
        `${path} 缺少 /api/* 第一层中间件设置的 X-Content-Type-Options`,
      );
      assert.notEqual(
        response.status,
        200,
        `${path} 未认证却返回 200，通配中间件可能被跳过`,
      );
    }
  } finally {
    db.close();
  }
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';

test('AI 摘要设置说明正文会被发送到所填地址', async () => {
  const plugins = await readFile(
    new URL('../src/views/Plugins.vue', import.meta.url),
    'utf8',
  );
  const endpoint = plugins.slice(
    plugins.indexOf(`v-if="active === 'ai'"`),
    plugins.indexOf(`v-if="active === 'ai'"`) + 900,
  );
  assert.match(endpoint, /服务地址/);
  assert.match(endpoint, /正文/);
  assert.match(endpoint, /发送/);
});

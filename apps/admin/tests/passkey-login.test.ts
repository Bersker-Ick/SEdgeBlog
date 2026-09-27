import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import type { PasskeyAuthenticationOptions } from '../src/passkeys.ts';

test('登录通行密钥用本地契约类型描述响应，不用 any 绕过', async () => {
  const login = await readFile(
    new URL('../src/components/Login.vue', import.meta.url),
    'utf8',
  );
  assert.equal(login.includes('send<any>'), false);
  assert.match(login, /import type \{ PasskeyAuthenticationOptions \}/);
  const options: PasskeyAuthenticationOptions = {
    challengeId: 'synthetic-challenge',
    options: { challenge: 'c2FtcGxl', rpId: 'blog.example', timeout: 60000 },
  };
  assert.equal(options.challengeId, 'synthetic-challenge');
  const local = await readFile(
    new URL('../src/passkeys.ts', import.meta.url),
    'utf8',
  );
  assert.match(local, /packages\/contracts/);
  assert.match(local, /迁入时需同步/);
});

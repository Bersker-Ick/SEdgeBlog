import test from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';
import {
  isPublicAddress,
  publicRequest,
} from '../apps/server/src/extension-network.ts';

test('自动抓取只允许公网地址，涵盖 IPv4/IPv6、映射和转换地址', () => {
  for (const address of [
    '0.0.0.0',
    '10.13.0.1',
    '100.64.0.1',
    '127.0.0.1',
    '169.254.169.254',
    '172.16.1.2',
    '172.31.255.255',
    '192.168.0.1',
    '192.0.0.1',
    '192.0.2.1',
    '198.18.1.1',
    '198.51.100.2',
    '203.0.113.2',
    '224.0.0.1',
    '255.255.255.255',
    '::',
    '::1',
    '::ffff:127.0.0.1',
    '::ffff:8.8.8.8',
    'fc00::1',
    'fe80::1',
    'ff02::1',
    '64:ff9b::7f00:1',
    '2002:7f00:1::',
    '2001::1',
    '2001:db8::1',
    '3fff::1',
    'invalid',
  ])
    assert.equal(isPublicAddress(address), false, address);
  for (const address of [
    '1.1.1.1',
    '8.8.8.8',
    '172.32.0.1',
    '2606:4700:4700::1111',
    '2001:4860:4860::8888',
  ])
    assert.equal(isPublicAddress(address), true, address);
});
test('生产抓取器拒绝回环别名、非HTTP、带凭据及非标准端口；本地服务实际收不到请求', async () => {
  let requests = 0;
  const server = createServer((_req, res) => {
    requests++;
    res.end('private');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  try {
    const port = (server.address() as any).port;
    for (const url of [
      `http://127.0.0.1:${port}/secret`,
      'http://127.0.0.1/',
      'http://2130706433/',
      'http://0x7f000001/',
      'http://127.1/',
      'http://[::1]/',
      'http://[::ffff:127.0.0.1]/',
      'http://localhost/',
      'file:///etc/passwd',
      'https://user:pass@example.com/',
      'https://example.com:8443/',
    ])
      await assert.rejects(publicRequest(url), { name: 'Error' }, url);
    assert.equal(requests, 0);
  } finally {
    server.close();
    await once(server, 'close');
  }
});

test('每次跳转重新校验DNS且连接使用已验证地址，混合私网解析不发请求', async () => {
  const { createPublicRequester } =
    await import('../apps/server/src/extension-network.ts');
  const { EventEmitter } = await import('node:events');
  const { PassThrough } = await import('node:stream');
  let lookups = 0,
    requests = 0;
  const destinations: any[] = [];
  const fakeLookup = async () => {
    lookups++;
    return [{ address: '8.8.8.8', family: 4 }];
  };
  const fakeRequest = (url: URL, options: any, onResponse: any) => {
    requests++;
    let pinned: any;
    options.lookup('example.test', { all: true }, (_err: any, value: any) => {
      pinned = value;
    });
    destinations.push({ url: url.href, pinned });
    const req = new EventEmitter() as any;
    req.destroy = (err: any) => {
      req.emit('error', err);
      req.emit('close');
    };
    req.end = () => {
      queueMicrotask(() => {
        const res = new PassThrough() as any;
        res.statusCode = 302;
        res.headers = { location: 'http://127.0.0.1/private' };
        onResponse(res);
        res.end();
        req.emit('close');
      });
    };
    return req;
  };
  const requester = createPublicRequester({
    lookup: fakeLookup as any,
    httpRequest: fakeRequest as any,
  });
  await assert.rejects(requester('http://example.test/rss'), /内部网络/);
  assert.equal(lookups, 1);
  assert.equal(requests, 1);
  assert.deepEqual(destinations[0].pinned, [{ address: '8.8.8.8', family: 4 }]);
  const mixed = createPublicRequester({
    lookup: (async () => [
      { address: '8.8.8.8', family: 4 },
      { address: '10.0.0.1', family: 4 },
    ]) as any,
    httpRequest: fakeRequest as any,
  });
  await assert.rejects(mixed('http://example.test/rss'), /内部网络/);
  assert.equal(requests, 1);
});

test('认证POST不跟随重定向，响应大小与压缩限制实际终止读取', async () => {
  const { createPublicRequester } =
    await import('../apps/server/src/extension-network.ts');
  const { EventEmitter } = await import('node:events');
  const { PassThrough } = await import('node:stream');
  let requests = 0;
  let state = 'redirect';
  const transport = (_url: any, _opts: any, onResponse: any) => {
    requests++;
    const req = new EventEmitter() as any;
    req.destroy = (e: any) => {
      req.emit('error', e);
      req.emit('close');
    };
    req.end = () =>
      queueMicrotask(() => {
        const res = new PassThrough() as any;
        res.statusCode = state === 'redirect' ? 302 : 200;
        res.headers =
          state === 'redirect'
            ? { location: 'https://other.example/' }
            : state === 'compressed'
              ? { 'content-encoding': 'gzip' }
              : {};
        onResponse(res);
        res.end(Buffer.alloc(200));
        req.emit('close');
      });
    return req;
  };
  const requester = createPublicRequester({
    lookup: (async () => [{ address: '8.8.8.8', family: 4 }]) as any,
    httpsRequest: transport as any,
  });
  await assert.rejects(
    requester('https://example.test/ai', {
      method: 'POST',
      headers: { Authorization: 'Bearer synthetic' },
    }),
  );
  assert.equal(requests, 1);
  state = 'large';
  await assert.rejects(
    requester('https://example.test/rss', { maxBytes: 100 }),
    /大小限制/,
  );
  state = 'compressed';
  await assert.rejects(requester('https://example.test/rss'));
});

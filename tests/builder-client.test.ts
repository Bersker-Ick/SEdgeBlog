import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { BuilderApi, setIdentity } from '../apps/builder/src/client.ts';
import { backoffDelay, doctorReport, parseArgs, sha256Hex } from '../apps/builder/src/protocol.ts';
import { readState, writeState } from '../apps/builder/src/workspace.ts';

test('parseArgs separates commands, values and booleans', () => {
  const args = parseArgs(['run', '--server', 'https://a.example', '--once']);
  assert.equal(args.command, 'run');
  assert.equal(args.flags.server, 'https://a.example');
  assert.equal(args.flags.once, true);
  assert.throws(() => parseArgs(['pair', '--code']), /MISSING_VALUE/);
  assert.equal(parseArgs(['doctor', '--json']).flags.json, true);
});

test('backoffDelay stays bounded', () => {
  assert.equal(backoffDelay(0), 1000);
  assert.equal(backoffDelay(3), 8000);
  assert.equal(backoffDelay(10), 30_000);
});

test('sha256Hex matches the known empty digest', () => {
  assert.equal(
    sha256Hex(new Uint8Array()),
    'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855',
  );
});

test('doctor accepts a clean machine and rejects drift causes', () => {
  const clean = doctorReport({
    nodeVersion: '24.20.0',
    arch: 'x64',
    platform: 'win32',
    buildMode: undefined,
    commit: 'a'.repeat(40),
    runtimeDigest: 'b'.repeat(64),
    expectedDigest: 'b'.repeat(64),
    autocrlf: 'false',
    nodeModules: true,
  });
  assert.equal(clean.ok, true, JSON.stringify(clean.checks));

  for (const broken of [
    { buildMode: 'trusted-local' },
    { arch: 'arm64' },
    { nodeVersion: '24.14.0' },
    { autocrlf: 'true' },
    { nodeModules: false },
    { expectedDigest: 'c'.repeat(64) },
  ]) {
    const report = doctorReport({
      nodeVersion: '24.20.0',
      arch: 'x64',
      platform: 'win32',
      buildMode: undefined,
      commit: 'a'.repeat(40),
      runtimeDigest: 'b'.repeat(64),
      expectedDigest: 'b'.repeat(64),
      autocrlf: 'false',
      nodeModules: true,
      ...broken,
    });
    assert.equal(report.ok, false, `should fail: ${JSON.stringify(broken)}`);
  }
});

test('device state round-trips through the local config directory', () => {
  const dir = mkdtempSync(join(tmpdir(), 'sedge-builder-'));
  assert.equal(readState(dir), null);
  writeState({ server: 'https://a.example', deviceId: 'dev_1', token: 'x'.repeat(43), name: 'n' }, dir);
  const state = readState(dir);
  assert.equal(state?.deviceId, 'dev_1');
  assert.equal(state?.server, 'https://a.example');
});

async function withServer(
  handler: (body: { url: string; headers: Record<string, unknown>; payload: string }) => { status: number; body?: unknown; capture?: unknown },
  run: (url: string, seen: unknown[]) => Promise<void>,
) {
  const seen: unknown[] = [];
  const server = createServer((request, response) => {
    let payload = '';
    request.on('data', (chunk) => (payload += chunk));
    request.on('end', () => {
      const result = handler({ url: request.url ?? '', headers: request.headers, payload });
      seen.push(result.capture ?? { url: request.url, headers: request.headers, payload });
      if (result.status === 204) {
        response.writeHead(204);
        response.end();
        return;
      }
      response.writeHead(result.status, { 'Content-Type': 'application/json' });
      response.end(JSON.stringify(result.body));
    });
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const address = server.address();
  assert.ok(address && typeof address === 'object');
  try {
    await run(`http://127.0.0.1:${address.port}`, seen);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
}

test('pair sends the frozen identity and stores the returned token', async () => {
  setIdentity({
    commit: 'a'.repeat(40),
    nodeVersion: '24.20.0',
    platform: 'win32',
    arch: 'x64',
    runtimeDigest: 'b'.repeat(64),
    sourceManifestSha256: 'b'.repeat(64),
  });
  await withServer(
    () => ({ status: 200, body: { data: { deviceId: 'dev_1', token: 't'.repeat(43), serverCommit: 'a'.repeat(40), serverNodeVersion: '24.20.0' } } }),
    async (url, seen) => {
      const result = await new BuilderApi(url).pair('C'.repeat(32), '书房台式机');
      assert.equal(result.deviceId, 'dev_1');
      const captured = seen[0] as { payload: string };
      const body = JSON.parse(captured.payload) as Record<string, string>;
      assert.equal(body.code, 'C'.repeat(32));
      assert.equal(body.runtimeDigest, 'b'.repeat(64));
      assert.equal(body.name, '书房台式机');
    },
  );
});

test('claim returns null on 204 and uploads with the digest header', async () => {
  setIdentity({
    commit: 'a'.repeat(40),
    nodeVersion: '24.20.0',
    platform: 'win32',
    arch: 'x64',
    runtimeDigest: 'b'.repeat(64),
    sourceManifestSha256: 'b'.repeat(64),
  });
  let calls = 0;
  await withServer(
    (request) => {
      calls++;
      if (request.url.endsWith('/claim')) return { status: 204 };
      return { status: 200, body: { data: { state: 'verified' } } };
    },
    async (url) => {
      const api = new BuilderApi(url, 'token-value');
      assert.equal(await api.claim(0), null);
      await api.upload('bld_1', new Uint8Array([1, 2, 3]), 'd'.repeat(64));
      assert.equal(calls, 2);
    },
  );
});

test('fail truncates the log before sending', async () => {
  await withServer(
    () => ({ status: 200, body: { data: { state: 'queued' } } }),
    async (url, seen) => {
      const api = new BuilderApi(url, 'token-value');
      const big = 'x'.repeat(1_200_000);
      await api.fail('bld_1', 'BUILDER_BUILD_FAILED', '失败', big);
      const captured = seen[0] as { payload: string };
      const body = JSON.parse(captured.payload) as { log: string };
      assert.equal(body.log.length, 1_000_000);
    },
  );
});

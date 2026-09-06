import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID, randomBytes, createHash } from 'node:crypto';
import {
  mkdtemp,
  mkdir,
  writeFile,
  readFile,
  stat,
  rm,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import { StorageConfigSchema } from '@sedge/contracts';
import {
  initStoragePolicies,
  storagePolicyPage,
  createStoragePolicy,
  patchStoragePolicy,
  defaultStoragePolicy,
  selectStoragePolicy,
  getStoragePolicyConfig,
  authorizeStorageBinding,
  legacyStorageBinding,
  validateStorageConfig,
  recordStorageWriteCapability,
} from '../apps/server/src/storage-policies.ts';
import {
  storageCredentials,
  storageSecretsPath,
  saveStorageCredentials,
} from '../apps/server/src/storage-secrets.ts';
import {
  allowedStorageAddress,
  validateStorageUrl,
  storageLookup,
} from '../apps/server/src/storage-network.ts';
import {
  objectStorage,
  type ObjectDriver,
} from '../apps/server/src/storage-object-driver.ts';
import { AssetObjectMismatch } from '../apps/server/src/asset-storage.ts';
import { probeStoragePolicy } from '../apps/server/src/storage-routes.ts';
async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-storage-'));
  await mkdir(join(root, 'data'));
  const db = openDb(join(root, 'data', 'blog.sqlite'));
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'unused');
  initAuthorization(db);
  db.prepare('INSERT INTO admins VALUES(?,?)').run('writer', 'unused');
  initAuthorization(db);
  db.prepare(
    "UPDATE account_profiles SET role='author' WHERE account_id=(SELECT id FROM account_ids WHERE username='writer')",
  ).run();
  return {
    root,
    db,
    owner: resolveActor(db, 'owner'),
    author: resolveActor(db, 'writer'),
    async close() {
      db.close();
      await rm(root, { recursive: true, force: true });
    },
  };
}
const local = (name = '本地随站') => ({
  operationId: randomUUID(),
  name,
  driver: 'local-bundle',
  config: {},
  allowedRoles: ['owner', 'admin', 'editor', 'author'],
  allowedKinds: ['image', 'audio', 'video', 'pdf'],
  enabled: true,
});
const cloud = (name = '外部素材') => ({
  ...local(name),
  driver: 's3',
  config: {
    bucket: 'fixture',
    region: 'us-east-1',
    endpoint: 'https://s3.example.com',
    publicBaseUrl: 'https://media.example.com',
    prefix: 'media',
    credentialRef: 'env:TEST',
  },
});
const envSave = (names: string[]) => {
  const old = Object.fromEntries(names.map((n) => [n, process.env[n]]));
  return () => {
    for (const n of names)
      if (old[n] === undefined) delete process.env[n];
      else process.env[n] = old[n];
  };
};
test('legacy binding is frozen at revision one while default and future locations can change', async () => {
  const f = await fixture();
  try {
    const initial = legacyStorageBinding(f.db),
      old = getStoragePolicyConfig(f.db, initial);
    const created = createStoragePolicy(f.db, f.owner, local());
    defaultStoragePolicy(f.db, f.owner, created.id, {
      operationId: randomUUID(),
      baseRevision: 1,
    });
    assert.equal(selectStoragePolicy(f.db, f.author).policyId, created.id);
    assert.deepEqual(legacyStorageBinding(f.db), initial);
    assert.deepEqual(getStoragePolicyConfig(f.db, initial), old);
    initStoragePolicies(f.db);
    assert.equal(storagePolicyPage(f.db, f.owner).defaultPolicyId, created.id);
  } finally {
    await f.close();
  }
});
test('policy edits enforce revisions, idempotency, roles, kinds and disable old task bindings', async () => {
  const f = await fixture();
  try {
    const input = local(),
      p = createStoragePolicy(f.db, f.owner, input);
    assert.equal(createStoragePolicy(f.db, f.owner, input).id, p.id);
    assert.throws(
      () => createStoragePolicy(f.db, f.owner, { ...input, name: 'different' }),
      /操作编号/,
    );
    assert.throws(() => createStoragePolicy(f.db, f.author, local()), /无权/);
    const binding = selectStoragePolicy(f.db, f.author, p.id, 'image');
    const patch = {
      operationId: randomUUID(),
      baseRevision: 1,
      name: p.name,
      config: p.config,
      allowedRoles: p.allowedRoles,
      allowedKinds: ['pdf'],
      enabled: true,
    };
    patchStoragePolicy(f.db, f.owner, p.id, patch);
    assert.throws(
      () => authorizeStorageBinding(f.db, f.author, binding, 'image'),
      /素材类型/,
    );
    assert.throws(
      () =>
        patchStoragePolicy(f.db, f.owner, p.id, {
          ...patch,
          operationId: randomUUID(),
        }),
      /已更新/,
    );
    patchStoragePolicy(f.db, f.owner, p.id, {
      ...patch,
      operationId: randomUUID(),
      baseRevision: 2,
      enabled: false,
    });
    assert.throws(
      () => authorizeStorageBinding(f.db, f.author, binding, 'pdf'),
      /不能使用/,
    );
    assert.equal(
      getStoragePolicyConfig(f.db, binding).publicBaseUrl,
      '/_media',
    );
  } finally {
    await f.close();
  }
});
test('cloud credentials are encrypted outside data, omitted from SQL and responses, and immutable across rotation', async () => {
  const restore = envSave([
      'SEDGE_STORAGE_SECRETS_FILE',
      'SEDGE_SECURITY_KEYRING_FILE',
    ]),
    f = await fixture();
  try {
    process.env.SEDGE_STORAGE_SECRETS_FILE = join(
      f.root,
      'keys',
      'storage.json',
    );
    process.env.SEDGE_SECURITY_KEYRING_FILE = join(f.root, 'keys.json');
    await writeFile(
      process.env.SEDGE_SECURITY_KEYRING_FILE,
      JSON.stringify({
        active: 'test',
        keys: { test: randomBytes(32).toString('base64') },
      }),
    );
    const secret = {
        accessKeyId: 'test-id-private',
        secretAccessKey: 'test-secret-private',
      },
      input = { ...cloud(), credentials: secret },
      p = createStoragePolicy(f.db, f.owner, input),
      binding = selectStoragePolicy(f.db, f.owner, p.id, undefined, {
        forProbe: true,
      });
    assert.deepEqual(storageCredentials(f.db, p.config!.credentialRef), secret);
    const bytes = await readFile(storageSecretsPath(f.db), 'utf8');
    assert.ok(!bytes.includes(secret.secretAccessKey));
    assert.equal((await stat(storageSecretsPath(f.db))).mode & 0o777, 0o600);
    const sql = JSON.stringify(
      f.db.prepare('SELECT * FROM storage_policy_revisions').all(),
    );
    assert.ok(!sql.includes(secret.secretAccessKey));
    assert.ok(
      !JSON.stringify(storagePolicyPage(f.db, f.owner)).includes(
        secret.secretAccessKey,
      ),
    );
    assert.equal(
      storagePolicyPage(f.db, f.author).items.find((x) => x.id === p.id)!
        .config,
      undefined,
    );
    const { driver: _driver, ...patchInput } = input;
    const changed = patchStoragePolicy(f.db, f.owner, p.id, {
      ...patchInput,
      operationId: randomUUID(),
      baseRevision: 1,
      credentials: { ...secret, secretAccessKey: 'rotated-private' },
    });
    assert.notEqual(changed.config!.credentialRef, p.config!.credentialRef);
    assert.equal(
      getStoragePolicyConfig(f.db, binding).credentialRef,
      p.config!.credentialRef,
    );
    assert.equal(
      storageCredentials(
        f.db,
        getStoragePolicyConfig(f.db, binding).credentialRef,
      ).secretAccessKey,
      secret.secretAccessKey,
    );
  } finally {
    restore();
    await f.close();
  }
});
test('secret writes require keyring; secret file cannot enter backup data tree', async () => {
  const restore = envSave([
      'SEDGE_STORAGE_SECRETS_FILE',
      'SEDGE_SECURITY_KEYRING_FILE',
    ]),
    f = await fixture();
  try {
    delete process.env.SEDGE_SECURITY_KEYRING_FILE;
    assert.throws(
      () =>
        saveStorageCredentials(f.db, {
          accessKeyId: 'a',
          secretAccessKey: 'b',
        }),
      /凭据不可用/,
    );
    process.env.SEDGE_STORAGE_SECRETS_FILE = join(
      f.root,
      'data',
      'secrets.json',
    );
    assert.throws(() => storageSecretsPath(f.db), /目录之外/);
  } finally {
    restore();
    await f.close();
  }
});
test('server environment references work without keyring and new unavailable cloud policy is rejected', async () => {
  const restore = envSave([
      'SEDGE_STORAGE_CREDENTIALS_TEST',
      'SEDGE_SECURITY_KEYRING_FILE',
    ]),
    f = await fixture();
  try {
    delete process.env.SEDGE_SECURITY_KEYRING_FILE;
    delete process.env.SEDGE_STORAGE_CREDENTIALS_TEST;
    assert.throws(() => createStoragePolicy(f.db, f.owner, cloud()), /凭据/);
    process.env.SEDGE_STORAGE_CREDENTIALS_TEST = JSON.stringify({
      accessKeyId: 'ref-id',
      secretAccessKey: 'ref-secret',
    });
    const p = createStoragePolicy(f.db, f.owner, cloud());
    const binding = selectStoragePolicy(f.db, f.owner, p.id, undefined, {
      forProbe: true,
    });
    assert.throws(() => selectStoragePolicy(f.db, f.author, p.id), /写入测试/);
    recordStorageWriteCapability(f.db, binding);
    assert.equal(selectStoragePolicy(f.db, f.author, p.id).driver, 's3');
    delete process.env.SEDGE_STORAGE_CREDENTIALS_TEST;
    assert.throws(() => selectStoragePolicy(f.db, f.author, p.id), /写入测试/);
    assert.equal(
      storagePolicyPage(f.db, f.author).items.find((x) => x.id === p.id)!
        .canUse,
      false,
    );
  } finally {
    restore();
    await f.close();
  }
});
test('storage URL and DNS checks reject private, credentialed, metadata and unsafe paths', async () => {
  for (const raw of [
    'https://127.0.0.1',
    'http://example.com',
    'https://u:p@example.com',
    'https://169.254.169.254',
    'https://[::1]',
  ])
    assert.throws(() => validateStorageUrl(raw));
  assert.throws(() =>
    validateStorageConfig(
      's3',
      StorageConfigSchema.parse({ ...cloud().config, prefix: '../outside' }),
    ),
  );
  const restore = envSave(['SEDGE_STORAGE_PRIVATE_CIDRS']);
  try {
    process.env.SEDGE_STORAGE_PRIVATE_CIDRS = '10.22.0.0/24';
    assert.equal(allowedStorageAddress('10.22.0.10', true), true);
    assert.equal(allowedStorageAddress('10.23.0.10', true), false);
    assert.equal(allowedStorageAddress('10.22.0.10', false), false);
    assert.equal(allowedStorageAddress('169.254.169.254', true), false);
    await assert.rejects(
      new Promise((resolve, reject) =>
        (storageLookup() as any)('localhost', {}, (error: any, address: any) =>
          error ? reject(error) : resolve(address),
        ),
      ),
      /不可用/,
    );
  } finally {
    restore();
  }
});
test('local probe reports local delivery and still requires management authorization', async () => {
  const f = await fixture();
  try {
    const p = createStoragePolicy(f.db, f.owner, local());
    assert.equal(
      (
        await probeStoragePolicy(f.db, f.owner, p.id, {
          operationId: randomUUID(),
          mode: 'read',
        })
      ).ok,
      true,
    );
    await assert.rejects(
      probeStoragePolicy(f.db, f.author, p.id, {
        operationId: randomUUID(),
        mode: 'read',
      }),
      /无权/,
    );
  } finally {
    await f.close();
  }
});
function driverFixture() {
  const objects = new Map<string, { bytes: Buffer; expected: any }>(),
    uploads = new Map<string, { expected: any; parts: Buffer[] }>();
  let partCalls = 0,
    loseComplete = false;
  const driver: ObjectDriver = {
    async check() {},
    async abort() {},
    async head(key) {
      const o = objects.get(key);
      return o ? o.expected : null;
    },
    async get(key) {
      return Readable.from([objects.get(key)!.bytes]);
    },
    async initiate(_key, expected) {
      const id = randomUUID();
      uploads.set(id, { expected, parts: [] });
      return id;
    },
    async part(_key, id, number, stream) {
      partCalls++;
      const parts = [];
      for await (const chunk of stream) parts.push(chunk);
      uploads.get(id)!.parts[number - 1] = Buffer.concat(parts);
      return `part-${number}`;
    },
    async complete(key, id) {
      if (objects.has(key)) throw Error('conditional conflict');
      const upload = uploads.get(id)!;
      objects.set(key, {
        bytes: Buffer.concat(upload.parts),
        expected: upload.expected,
      });
      if (loseComplete) {
        loseComplete = false;
        throw Error('lost completion response');
      }
    },
    async remove(key) {
      objects.delete(key);
    },
  };
  return {
    driver,
    objects,
    storage: objectStorage(
      'fixed',
      'media',
      'https://media.example.com',
      driver,
    ),
    partCalls: () => partCalls,
    lose: () => {
      loseComplete = true;
    },
  };
}
test('multipart resumes persisted parts, checks identity and reconciles unknown completion by SHA256', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-parts-')),
    f = driverFixture(),
    bytes = Buffer.alloc(6 * 1024 * 1024, 7),
    path = join(root, 'asset'),
    expected = {
      owner: 'job',
      sha256: createHash('sha256').update(bytes).digest('hex'),
      size: bytes.length,
      mime: 'video/mp4',
    };
  try {
    await writeFile(path, bytes);
    let saved: any;
    await assert.rejects(
      f.storage.write('media/test', path, expected, undefined, async (cp) => {
        saved = structuredClone(cp);
        if ((cp as any).parts.length === 1) throw Error('restart');
      }),
    );
    assert.equal(f.partCalls(), 1);
    f.lose();
    await assert.rejects(
      f.storage.write('media/test', path, expected, saved, async (cp) => {
        saved = structuredClone(cp);
      }),
    );
    assert.equal(f.partCalls(), 2);
    assert.equal(await f.storage.inspect('media/test', expected), true);
    await assert.rejects(
      f.storage.write('media/other', path, expected, saved, async () => {}),
      AssetObjectMismatch,
    );
    await assert.rejects(
      f.storage.inspect('elsewhere/test', expected),
      AssetObjectMismatch,
    );
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
test('object inspection distrusts ETag/metadata alone and cleanup refuses foreign bytes', async () => {
  const f = driverFixture(),
    bytes = Buffer.from('abc'),
    expected = {
      owner: 'job',
      sha256: createHash('sha256').update(bytes).digest('hex'),
      size: 3,
      mime: 'image/png',
    };
  assert.equal(await f.storage.inspect('media/test', expected), false);
  f.objects.set('media/test', { bytes: Buffer.from('bad'), expected });
  await assert.rejects(
    f.storage.inspect('media/test', expected),
    AssetObjectMismatch,
  );
  await assert.rejects(
    f.storage.removeOwned('media/test', expected),
    AssetObjectMismatch,
  );
  assert.ok(f.objects.has('media/test'));
  f.objects.set('media/test', { bytes, expected });
  await f.storage.removeOwned('media/test', expected);
  assert.equal(f.objects.size, 0);
});
test('S3 SDK uses pinned TLS, multipart conditional completion and independent full-object verification', async () => {
  const { execFileSync, execFile } = await import('node:child_process'),
    { promisify } = await import('node:util'),
    { createServer } = await import('node:https'),
    { once } = await import('node:events'),
    { pathToFileURL } = await import('node:url'),
    { resolve } = await import('node:path');
  const root = await mkdtemp(join(tmpdir(), 'sedge-s3-tls-')),
    cert = join(root, 'cert.pem'),
    key = join(root, 'key.pem');
  let server: ReturnType<typeof createServer> | undefined;
  const sockets = new Set<any>();
  try {
    execFileSync(
      'openssl',
      [
        'req',
        '-x509',
        '-newkey',
        'rsa:2048',
        '-sha256',
        '-nodes',
        '-keyout',
        key,
        '-out',
        cert,
        '-days',
        '1',
        '-subj',
        '/CN=localhost',
        '-addext',
        'subjectAltName=IP:127.0.0.1',
      ],
      { stdio: 'ignore' },
    );
    const bytes = Buffer.from('synthetic s3 bytes'),
      path = join(root, 'source');
    await writeFile(path, bytes);
    let uploaded = Buffer.alloc(0),
      metadata: Record<string, string> = {},
      exists = false,
      conditionalCount = 0;
    server = createServer(
      { key: await readFile(key), cert: await readFile(cert) },
      async (req, res) => {
        const url = new URL(req.url!, 'https://localhost');
        res.setHeader('content-type', 'application/xml');
        if (req.method === 'HEAD' && url.pathname === '/fixture/') {
          res.end();
          return;
        }
        if (req.method === 'POST' && url.searchParams.has('uploads')) {
          metadata = {
            'x-amz-meta-sedgeblog': String(req.headers['x-amz-meta-sedgeblog']),
            'x-amz-meta-sha256': String(req.headers['x-amz-meta-sha256']),
            'content-type': String(req.headers['content-type']),
          };
          res.end(
            '<InitiateMultipartUploadResult><Bucket>fixture</Bucket><Key>media/test</Key><UploadId>synthetic-upload</UploadId></InitiateMultipartUploadResult>',
          );
          return;
        }
        if (req.method === 'PUT') {
          const chunks = [];
          for await (const c of req) chunks.push(c);
          uploaded = Buffer.concat(chunks);
          res.setHeader('etag', '"synthetic-part"');
          res.end();
          return;
        }
        if (req.method === 'POST' && url.searchParams.has('uploadId')) {
          if (req.headers['if-none-match'] === '*') conditionalCount++;
          else {
            res.statusCode = 400;
            res.end('<Error><Code>MissingConditionalHeader</Code></Error>');
            return;
          }
          if (exists) {
            res.statusCode = 412;
            res.end('<Error><Code>PreconditionFailed</Code></Error>');
            return;
          }
          exists = true;
          res.end(
            '<CompleteMultipartUploadResult><Location>synthetic</Location><Bucket>fixture</Bucket><Key>media/test</Key><ETag>"irrelevant-etag"</ETag></CompleteMultipartUploadResult>',
          );
          return;
        }
        if (req.method === 'DELETE') {
          exists = false;
          res.statusCode = 204;
          res.end();
          return;
        }
        if (!exists) {
          res.statusCode = 404;
          res.end();
          return;
        }
        for (const [k, v] of Object.entries(metadata)) res.setHeader(k, v);
        res.setHeader('content-length', uploaded.length);
        res.end(req.method === 'HEAD' ? undefined : uploaded);
      },
    );
    server.on('connection', (socket) => {
      sockets.add(socket);
      socket.on('close', () => sockets.delete(socket));
    });
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const base = `https://127.0.0.1:${(server.address() as any).port}`,
      moduleUrl = (p: string) => pathToFileURL(resolve(p)).href;
    const code = `import assert from 'node:assert/strict';import {StorageConfigSchema} from '@sedge/contracts';import {cloudDriver} from ${JSON.stringify(moduleUrl('apps/server/src/storage-cloud-drivers.ts'))};import {objectStorage} from ${JSON.stringify(moduleUrl('apps/server/src/storage-object-driver.ts'))};const d=cloudDriver('s3',StorageConfigSchema.parse({bucket:'fixture',region:'us-east-1',endpoint:${JSON.stringify(base)},prefix:'media',publicBaseUrl:'https://media.example.com',forcePathStyle:true}),{accessKeyId:'synthetic-id',secretAccessKey:'synthetic-secret'});const s=objectStorage('fixed','media','https://media.example.com',d),e={owner:'synthetic',sha256:${JSON.stringify(createHash('sha256').update(bytes).digest('hex'))},size:${bytes.length},mime:'image/png'};await s.write('media/test',${JSON.stringify(path)},e,undefined,async()=>{});assert.equal(await s.inspect('media/test',e),true);await assert.rejects(s.write('media/test',${JSON.stringify(path)},e,undefined,async()=>{}));await s.removeOwned('media/test',e);assert.equal(await s.inspect('media/test',e),false);process.exit(0);`;
    await promisify(execFile)(
      process.execPath,
      ['--import', 'tsx', '--input-type=module', '--eval', code],
      {
        cwd: process.cwd(),
        timeout: 30000,
        env: {
          ...process.env,
          NODE_EXTRA_CA_CERTS: cert,
          SEDGE_STORAGE_PRIVATE_CIDRS: '127.0.0.1/32',
        },
      },
    );
    assert.equal(conditionalCount, 2);
    assert.deepEqual(uploaded, bytes);
    assert.equal(exists, false);
  } finally {
    for (const socket of sockets) socket.destroy();
    if (server) await new Promise<void>((r) => server!.close(() => r()));
    await rm(root, { recursive: true, force: true });
  }
});
test('S3 capability receipts expire for credential changes and old bindings recheck the current secret', async () => {
  const restore = envSave(['SEDGE_STORAGE_CREDENTIALS_TEST']),
    f = await fixture();
  try {
    process.env.SEDGE_STORAGE_CREDENTIALS_TEST = JSON.stringify({
      accessKeyId: 'before-id',
      secretAccessKey: 'before-secret',
    });
    const p = createStoragePolicy(f.db, f.owner, cloud()),
      binding = selectStoragePolicy(f.db, f.owner, p.id, undefined, {
        forProbe: true,
      });
    recordStorageWriteCapability(f.db, binding);
    authorizeStorageBinding(f.db, f.owner, binding, 'image');
    process.env.SEDGE_STORAGE_CREDENTIALS_TEST = JSON.stringify({
      accessKeyId: 'after-id',
      secretAccessKey: 'after-secret',
    });
    assert.throws(
      () => authorizeStorageBinding(f.db, f.owner, binding, 'image'),
      /写入测试/,
    );
    assert.equal(
      storagePolicyPage(f.db, f.owner).items.find((x) => x.id === p.id)!
        .requiresWriteProbe,
      true,
    );
    assert.throws(
      () => recordStorageWriteCapability(f.db, binding, 'old-fingerprint'),
      /凭据已更新/,
    );
  } finally {
    restore();
    await f.close();
  }
});
test('storage routes require fresh step-up after request body consumption and return configuration only to managers', async () => {
  const { createApp } = await import('../apps/server/src/app.ts'),
    { newSession } = await import('../apps/server/src/auth.ts');
  const f = await fixture();
  try {
    const ownerSession = newSession(f.db, 'owner'),
      authorSession = newSession(f.db, 'writer'),
      app = createApp(f.db);
    const headers = (s: any) => ({
      cookie: `sedge_session=${s.token}`,
      origin: 'http://localhost:3000',
      'x-csrf-token': s.csrfToken,
      'content-type': 'application/json',
    });
    const response = await app.request('/api/admin/storage-policies', {
      method: 'POST',
      headers: headers(ownerSession),
      body: JSON.stringify(local()),
    });
    assert.equal(response.status, 201);
    const denied = await app.request('/api/admin/storage-policies', {
      method: 'POST',
      headers: headers(authorSession),
      body: JSON.stringify(local()),
    });
    assert.equal(denied.status, 403);
    const list = await app.request('/api/admin/storage-policies', {
      headers: headers(authorSession),
    });
    assert.equal(list.status, 200);
    assert.ok(
      ((await list.json()) as any).data.items.every(
        (p: any) => !('config' in p),
      ),
    );
    const body = new ReadableStream(
      {
        pull(controller) {
          f.db
            .prepare('UPDATE session_security SET step_up_time=?')
            .run(new Date(Date.now() - 360000).toISOString());
          controller.enqueue(new TextEncoder().encode(JSON.stringify(local())));
          controller.close();
        },
      },
      { highWaterMark: 0 },
    );
    const expired = await app.fetch(
      new Request('http://localhost:3000/api/admin/storage-policies', {
        method: 'POST',
        headers: headers(ownerSession),
        body,
        duplex: 'half',
      } as RequestInit),
    );
    assert.equal(expired.status, 403);
    assert.equal(
      ((await expired.json()) as any).error.code,
      'STEP_UP_REQUIRED',
    );
  } finally {
    await f.close();
  }
});
test('write probe image is a strictly decodable PNG and restore preserves local storage while stopping external writers', async () => {
  const { storageProbeBytes } =
      await import('../apps/server/src/storage-routes.ts'),
    { default: sharp } = await import('sharp'),
    { resetStoragePoliciesAfterRestore } =
      await import('../apps/server/src/storage-policies.ts');
  const image = await sharp(storageProbeBytes(), { failOn: 'warning' })
    .png()
    .toBuffer();
  assert.ok(image.length > 0);
  const restore = envSave(['SEDGE_STORAGE_CREDENTIALS_TEST']),
    f = await fixture();
  try {
    process.env.SEDGE_STORAGE_CREDENTIALS_TEST = JSON.stringify({
      accessKeyId: 'restore-id',
      secretAccessKey: 'restore-secret',
    });
    const external = createStoragePolicy(f.db, f.owner, cloud()),
      localPolicy = createStoragePolicy(f.db, f.owner, local());
    const binding = selectStoragePolicy(f.db, f.owner, external.id, undefined, {
      forProbe: true,
    });
    recordStorageWriteCapability(f.db, binding);
    f.db
      .prepare(
        'INSERT INTO storage_policy_probes(actor_id,operation_id,request_hash,binding,object_key,expected,state,checkpoint) VALUES(?,?,?,?,?,?,?,?)',
      )
      .run(
        f.owner.accountId,
        randomUUID(),
        'test',
        JSON.stringify(binding),
        'media/owned-probe',
        '{}',
        'reserved',
        '{"uploadId":"preserve"}',
      );
    resetStoragePoliciesAfterRestore(f.db);
    const page = storagePolicyPage(f.db, f.owner);
    assert.equal(page.items.find((p) => p.id === external.id)!.enabled, false);
    assert.equal(
      page.items.find((p) => p.id === localPolicy.id)!.enabled,
      true,
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM storage_policy_capabilities')
          .get() as any
      ).n,
      0,
    );
    const probe = f.db
      .prepare('SELECT * FROM storage_policy_probes')
      .get() as any;
    assert.equal(probe.state, 'cleanup');
    assert.equal(probe.object_key, 'media/owned-probe');
    assert.equal(probe.checkpoint, '{"uploadId":"preserve"}');
    assert.equal(JSON.parse(probe.result).retrySameOperation, true);
  } finally {
    restore();
    await f.close();
  }
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';
import {
  StorageConfigSchema,
  type StoragePolicyPage,
} from '../../../packages/contracts/src/storage.ts';
import {
  usableStoragePolicies,
  initialStoragePolicy,
  storageStateText,
} from '../src/storage.ts';
import {
  capacityIsBlocked,
  unacknowledgedCapacity,
  capacityMediaLocation,
} from '../src/capacity.ts';
const policy = (
  id: string,
  driver: 'oss' | 'cos' | 's3' | 'local-bundle' = 'local-bundle',
) => ({
  id,
  name: id,
  driver,
  revision: 1,
  enabled: true,
  isDefault: id === 'local',
  allowedRoles: ['owner', 'admin', 'editor', 'author'] as const,
  allowedKinds: ['image', 'audio', 'video', 'pdf'] as const,
  credentialsConfigured: driver === 'local-bundle',
  config: StorageConfigSchema.parse({}),
  canUse: true,
});
const page = () =>
  ({
    items: [policy('local'), policy('cloud', 's3')],
    defaultPolicyId: 'local',
    canManage: true,
  }) as unknown as StoragePolicyPage;
async function harness(
  file: string,
  expose: string,
  props: Record<string, unknown> = {},
  readValue: any = page(),
) {
  const path = new URL(`../src/${file}`, import.meta.url),
    raw = await readFile(path, 'utf8'),
    source = file.endsWith('.vue')
      ? raw.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1]
      : raw;
  const code = ts.transpileModule(
    source + `\nObject.assign(exports,{${expose}});`,
    {
      compilerOptions: {
        target: ts.ScriptTarget.ES2023,
        module: ts.ModuleKind.CommonJS,
      },
    },
  ).outputText;
  const req = createRequire(path),
    exports: any = {},
    scope = vue.effectScope(),
    session = vue.ref({
      accountId: 'owner-id',
      username: 'owner',
      role: 'owner',
      csrfToken: 'synthetic-csrf',
    }),
    writes: any[] = [],
    reads: string[] = [],
    events: any[] = [];
  const hooks: {
    read?: (path: string) => any;
    write?: (p: string, m: string, b: any) => any;
    xhr?: (request: any) => void;
  } = {};
  const api = async (p: string) => {
    reads.push(p);
    return hooks.read ? hooks.read(p) : structuredClone(readValue);
  };
  const send = async (p: string, m: string, b: any) => {
    writes.push({ path: p, method: m, body: structuredClone(b) });
    return hooks.write
      ? hooks.write(p, m, b)
      : { ...policy('saved'), name: b?.name || 'saved' };
  };
  class ApiFailure extends Error {
    constructor(
      public status: number,
      public code: string,
      message: string,
      public details?: unknown,
    ) {
      super(message);
    }
  }
  const storage = new Map<string, string>();
  scope.run(() =>
    runInNewContext(code, {
      exports,
      require: (name: string) =>
        name === 'vue'
          ? {
              ...vue,
              onMounted: () => {},
              onUnmounted: () => {},
              useId: () => 'storage-selector',
            }
          : name.endsWith('/api') || name === './api'
            ? {
                api,
                send,
                session,
                ApiFailure,
                sizeText: (x: number) => String(x),
                dateText: (x: string) => x,
              }
            : name.endsWith('.vue')
              ? {}
              : req(name),
      defineProps: () => vue.reactive(props),
      withDefaults: (value: any, defaults: any) =>
        vue.reactive({ ...defaults, ...value }),
      defineEmits:
        () =>
        (...args: any[]) =>
          events.push(args),
      crypto,
      console,
      Error,
      Blob,
      File,
      FormData,
      AbortController,
      DOMException,
      TextEncoder,
      URLSearchParams,
      XMLHttpRequest: class {
        upload = {};
        headers: Record<string, string> = {};
        method = '';
        url = '';
        open(method: string, url: string) {
          this.method = method;
          this.url = url;
        }
        setRequestHeader(name: string, value: string) {
          this.headers[name] = value;
        }
        send(body: Blob) {
          queueMicrotask(() => hooks.xhr?.(Object.assign(this, { body })));
        }
      },
      location: { origin: 'http://localhost' },
      localStorage: {
        get length() {
          return storage.size;
        },
        key: (i: number) => [...storage.keys()][i] ?? null,
        getItem: (key: string) => storage.get(key) || null,
        setItem: (key: string, value: string) => storage.set(key, value),
        removeItem: (key: string) => storage.delete(key),
      },
    }),
  );
  return {
    ...exports,
    session,
    writes,
    reads,
    hooks,
    events,
    storage,
    close: () => scope.stop(),
    ApiFailure,
  };
}
test('storage selection uses authorized type-compatible positions and local ready means awaiting publication', () => {
  const data = page();
  data.items.push(
    { ...policy('hidden'), canUse: false } as any,
    { ...policy('disabled'), enabled: false } as any,
    { ...policy('images'), allowedKinds: ['image'] } as any,
  );
  assert.deepEqual(
    usableStoragePolicies(data, 'video').map((p) => p.id),
    ['local', 'cloud'],
  );
  assert.equal(initialStoragePolicy(data, 'image'), 'local');
  data.items[0]!.canUse = false;
  assert.equal(initialStoragePolicy(data, 'video'), 'cloud');
  assert.equal(
    storageStateText({ state: 'ready', deliveryMode: 'bundled' }),
    '已保存，待随站发布',
  );
  assert.equal(
    storageStateText({ url: '/_media/version/file.png' }),
    '已保存，待随站发布',
  );
});
test('storage manager sends write-only credentials without driver on patch and clears them after success', async () => {
  const h = await harness(
    'views/Storage.vue',
    'data,form,credentials,credentialsMode,edit,save,close',
  );
  try {
    h.data.value = page();
    const item = h.data.value.items[1];
    item.credentialsConfigured = true;
    item.config.credentialRef = 'synthetic-secret-ref';
    await h.edit(item);
    assert.equal(h.credentials.secretAccessKey, '');
    assert.equal(h.credentialsMode.value, 'keep');
    h.form.name = '新的显示名称';
    await h.save();
    assert.equal(h.writes[0].method, 'PATCH');
    assert.equal('driver' in h.writes[0].body, false);
    assert.equal('credentials' in h.writes[0].body, false);
    assert.equal(h.writes[0].body.config.credentialRef, 'synthetic-secret-ref');
    await h.edit(item);
    h.credentialsMode.value = 'replace';
    h.credentials.accessKeyId = 'synthetic-id';
    h.credentials.secretAccessKey = 'synthetic-secret';
    await h.save();
    assert.equal(
      h.writes[1].body.credentials.secretAccessKey,
      'synthetic-secret',
    );
    assert.equal(h.writes[1].body.config.credentialRef, '');
    assert.equal(h.credentials.secretAccessKey, '');
    assert.equal(h.storage.size, 0);
  } finally {
    h.close();
  }
});
test('storage manager rejects ordinary members and retries an uncertain unchanged save with the same operation', async () => {
  const h = await harness(
    'views/Storage.vue',
    'data,form,credentialsMode,edit,save',
  );
  try {
    h.data.value = { ...page(), canManage: false };
    await h.save();
    assert.equal(h.writes.length, 0);
    h.data.value = page();
    await h.edit(null);
    h.form.name = '本地素材';
    let fail = true;
    h.hooks.write = (_p, _m, b) => {
      if (fail) throw Error('uncertain');
      return { ...policy('local'), name: b.name };
    };
    await h.save();
    fail = false;
    await h.save();
    assert.equal(h.writes.length, 2);
    assert.equal(h.writes[0].body.operationId, h.writes[1].body.operationId);
  } finally {
    h.close();
  }
});
const report = (fingerprint = 'artifact-one') => ({
  targetId: 'edgeone',
  provider: 'edgeone',
  artifactSha256: 'a'.repeat(64),
  fingerprint,
  checkedAt: new Date().toISOString(),
  policyVersion: 'quota-1',
  totalBytes: 1000,
  fileCount: 2,
  largestFile: { path: 'index.html', bytes: 500 },
  issues: [
    {
      code: 'SHARED_QUOTA_UNKNOWN',
      severity: 'warning' as const,
      message: '无法确认剩余空间',
    },
  ],
  blocked: false,
  needsAcknowledgement: true,
});
test('capacity confirmation cannot override hard limits and sends only current unacknowledged fingerprints', async () => {
  const h = await harness(
    'components/ReleaseCapacity.vue',
    'data,accepted,update,acknowledge,blocked,pendingReports',
    { releaseId: 'release', canPublish: true },
  );
  try {
    h.update({
      reports: [
        {
          ...report(),
          blocked: true,
          issues: [
            { code: 'FILE_TOO_LARGE', severity: 'error', message: '文件超限' },
          ],
        },
      ],
      acknowledged: [],
    });
    h.accepted.value = true;
    await h.acknowledge();
    assert.equal(h.writes.length, 0);
    h.update({ reports: [report('old')], acknowledged: [] });
    h.accepted.value = true;
    h.update({ reports: [report('current')], acknowledged: [] });
    assert.equal(h.accepted.value, false);
    h.accepted.value = true;
    h.hooks.write = () => ({
      reports: [report('current')],
      acknowledged: ['current'],
    });
    await h.acknowledge();
    assert.deepEqual(h.writes[0].body.fingerprints, ['current']);
    assert.equal(h.pendingReports.value.length, 0);
  } finally {
    h.close();
  }
});
test('capacity response from an old artifact never confirms the replacement report', async () => {
  const h = await harness(
    'components/ReleaseCapacity.vue',
    'data,accepted,update,acknowledge',
    { releaseId: 'release', canPublish: true },
  );
  try {
    h.update({ reports: [report('old')], acknowledged: [] });
    h.accepted.value = true;
    let resolve: any;
    h.hooks.write = () => new Promise((r) => (resolve = r));
    const pending = h.acknowledge();
    h.update({ reports: [report('new')], acknowledged: [] });
    resolve({ reports: [report('old')], acknowledged: ['old'] });
    await pending;
    assert.equal(h.data.value.reports[0].fingerprint, 'new');
    assert.deepEqual(Array.from(h.data.value.acknowledged), []);
    assert.equal(
      capacityIsBlocked({
        reports: [
          {
            ...report(),
            blocked: false,
            issues: [{ code: 'hard', severity: 'error', message: '超限' }],
          },
        ],
        acknowledged: [],
      }),
      true,
    );
    assert.equal(
      unacknowledgedCapacity({
        reports: [report()],
        acknowledged: ['artifact-one'],
      }).length,
      0,
    );
    assert.equal(
      capacityMediaLocation(
        '_media/00000000-0000-4000-8000-000000000001/file.webp',
        'release',
      ).query.versionId,
      '00000000-0000-4000-8000-000000000001',
    );
  } finally {
    h.close();
  }
});
test('asset resumable upload keeps its original storage selection after failure and default change', async () => {
  const h = await harness('asset-upload.ts', 'transferAsset,pendingAssets');
  try {
    const file = new File([Buffer.from('synthetic image bytes')], 'test.png', {
      type: 'image/png',
    });
    let fail = true;
    h.hooks.write = () => {
      if (fail) throw Error('network unavailable');
      return { id: 'id', state: 'ready', receivedParts: [], partCount: 1 };
    };
    await assert.rejects(
      h.transferAsset(file, { storagePolicyId: 'original-policy' }),
    );
    const [record] = h.pendingAssets();
    assert.equal(record.storagePolicyId, 'original-policy');
    fail = false;
    await h.transferAsset(file, { record, storagePolicyId: 'changed-default' });
    assert.equal(h.writes[0].body.storagePolicyId, 'original-policy');
    assert.equal(h.writes[1].body.storagePolicyId, 'original-policy');
    assert.equal(h.writes[0].body.operationId, h.writes[1].body.operationId);
  } finally {
    h.close();
  }
});
test('asset XHR rejects malformed responses, preserves resumable state and clears expired sessions', async () => {
  for (const response of [
    { status: 404, body: '404 page not found', parseError: true },
    { status: 502, body: '<html>upstream unavailable</html>', parseError: true },
    { status: 200, body: 'not JSON', parseError: true },
    { status: 200, body: 'null', parseError: false },
    { status: 200, body: '{}', parseError: false },
    { status: 401, body: 'login expired', parseError: true },
  ]) {
    const h = await harness('asset-upload.ts', 'transferAsset,pendingAssets');
    try {
      const file = new File(['synthetic fragment'], 'test.png', { type: 'image/png' });
      h.hooks.write = () => ({ state: 'receiving', receivedParts: [], partCount: 1 });
      h.hooks.xhr = (xhr) => {
        assert.equal(xhr.method, 'PUT');
        assert.match(xhr.url, /^\/api\/admin\/assets\/uploads\/[^/]+\/parts\/0$/);
        assert.equal(xhr.headers['X-CSRF-Token'], 'synthetic-csrf');
        assert.equal(xhr.body.size, file.size);
        xhr.status = response.status;
        xhr.responseText = response.body;
        xhr.onload();
      };
      await assert.rejects(h.transferAsset(file), (error: any) => {
        assert.ok(error instanceof h.ApiFailure);
        assert.equal(error.status, response.status);
        assert.equal(error.code, 'ASSET_UPLOAD_INVALID_RESPONSE');
        assert.match(error.message, /继续上传/);
        assert.doesNotMatch(error.message, /JSON|Unexpected|404|html/);
        if (response.parseError) assert.equal(typeof error.details.cause, 'string');
        return true;
      });
      assert.equal(h.writes.length, 1, 'must not finalize an unconfirmed part');
      assert.equal(h.session.value === null, response.status === 401);
      const saved = JSON.parse([...h.storage.values()][0]);
      assert.equal(saved.state, 'failed');
      assert.match(saved.error, /继续上传/);
      assert.doesNotMatch(saved.error, /SyntaxError|Unexpected/);
    } finally {
      h.close();
    }
  }
});
test('asset XHR accepts JSON success and preserves structured failures', async () => {
  for (const success of [true, false]) {
    const h = await harness('asset-upload.ts', 'transferAsset,pendingAssets');
    try {
      h.hooks.write = (path: string) => path.endsWith('/complete')
        ? { state: 'ready', receivedParts: [], partCount: 1 }
        : { state: 'receiving', receivedParts: [], partCount: 1 };
      h.hooks.xhr = (xhr) => {
        xhr.status = success ? 200 : 409;
        xhr.responseText = JSON.stringify(success ? { data: { part: 0 } } : {
          error: { code: 'PART_CONFLICT', message: '分片冲突，请重新选择原文件。', details: { part: 0 } },
        });
        xhr.onload();
      };
      const pending = h.transferAsset(new File(['synthetic fragment'], 'test.png', { type: 'image/png' }));
      if (success) {
        assert.equal((await pending).state, 'ready');
        assert.equal(h.writes.length, 2);
        assert.equal(h.pendingAssets().length, 0);
      } else {
        await assert.rejects(pending, (error: any) => {
          assert.ok(error instanceof h.ApiFailure);
          assert.equal(error.code, 'PART_CONFLICT');
          assert.equal(error.details.part, 0);
          return true;
        });
        assert.equal(h.writes.length, 1);
      }
    } finally {
      h.close();
    }
  }
});
test('explicit transfer creates a new version job and does not mutate article content or call publish', async () => {
  const h = await harness(
    'components/AssetTransfer.vue',
    'storagePolicyId,ready,transfer',
    {
      asset: { id: 'source', canEdit: true },
      version: { id: 'version', state: 'ready' },
    },
  );
  try {
    h.storagePolicyId.value = 'cloud';
    h.ready.value = true;
    h.hooks.write = () => ({
      id: 'job',
      sourceId: 'source',
      versionId: 'new-version',
      state: 'processing',
    });
    await h.transfer();
    assert.equal(h.writes.length, 1);
    assert.equal(
      h.writes[0].path,
      '/admin/assets/source/versions/version/transfer',
    );
    assert.equal(h.writes[0].body.storagePolicyId, 'cloud');
    assert.equal(h.events[0][0], 'started');
  } finally {
    h.close();
  }
});

test('storage probes resume uncertain cleanup across page reload and start fresh after a completed failure', async () => {
  const h = await harness(
    'views/Storage.vue',
    'data,probe,pendingProbes,readPendingProbes,requiresWriteProbe',
  );
  try {
    h.data.value = page();
    const item = h.data.value.items[1];
    h.hooks.write = () => {
      throw Error('network interrupted');
    };
    await h.probe(item, 'write');
    const operationId = h.writes[0].body.operationId;
    assert.equal(h.storage.size, 1);
    h.pendingProbes.value = {};
    h.readPendingProbes([item]);
    assert.equal(h.pendingProbes.value[`${item.id}:write`], operationId);
    h.hooks.write = () => ({
      ok: false,
      message: '等待清理',
      retrySameOperation: true,
    });
    await h.probe(item, 'write');
    assert.equal(h.writes[1].body.operationId, operationId);
    assert.equal(h.storage.size, 1);
    h.hooks.write = () => ({ ok: false, message: '配置需要修正' });
    await h.probe(item, 'write');
    assert.equal(h.writes[2].body.operationId, operationId);
    assert.equal(h.storage.size, 0);
    await h.probe(item, 'write');
    assert.notEqual(h.writes[3].body.operationId, operationId);
    assert.equal(
      h.requiresWriteProbe({ ...item, requiresWriteProbe: true }),
      true,
    );
    assert.equal(h.requiresWriteProbe(item), false);
  } finally {
    h.close();
  }
});

test('transfer detail refresh closes ready and recoverable failure states without selecting or rewriting a version', async () => {
  const h = await harness(
    'components/AssetLibrary.vue',
    'detail,status,transferJob,chosenVersion,jobs,transferred,load,action',
    { kinds: ['image'] },
  );
  let job = {
    id: 'transfer-job',
    sourceId: 'asset',
    versionId: 'new-version',
    state: 'processing',
    canRetry: false,
    canReconcile: false,
    error: null,
  };
  const asset = () => ({
    id: 'asset',
    kind: 'image',
    canEdit: true,
    legacy: false,
    versions: [
      { id: 'old-version', state: 'ready', jobId: 'old-job' },
      { id: 'new-version', state: job.state, jobId: job.id },
    ],
  });
  try {
    h.detail.value = asset();
    h.chosenVersion.value = 'old-version';
    h.hooks.read = (path) =>
      path.startsWith('/admin/assets?')
        ? { items: [asset()] }
        : path.includes('/jobs/')
          ? structuredClone(job)
          : asset();
    await h.transferred(structuredClone(job));
    assert.match(h.status.value, /正在转存/);
    job = { ...job, state: 'ready' };
    await h.load();
    assert.equal(h.status.value, '转存完成，请选择新版本用于文章。');
    assert.equal(h.chosenVersion.value, 'old-version');
    assert.equal(h.jobs.value.length, 0);
    assert.equal(h.events.length, 0);
    assert.equal(h.writes.length, 0);
    job = { ...job, state: 'failed', canRetry: true };
    await h.transferred(structuredClone(job));
    assert.equal(h.status.value, '转存失败，可在下方重新处理。');
    assert.equal(h.jobs.value[0].canRetry, true);
    h.hooks.write = () => {
      job = { ...job, state: 'processing', canRetry: false };
      return job;
    };
    await h.action(structuredClone(job));
    assert.match(h.status.value, /正在转存/);
    assert.equal(h.writes[0].path, '/admin/assets/jobs/transfer-job/retry');
    job = { ...job, state: 'unknown', canReconcile: true };
    await h.load();
    assert.match(h.status.value, /待核对/);
    assert.equal(h.jobs.value[0].canReconcile, true);
    job = { ...job, state: 'ready', canReconcile: false };
    await h.load();
    assert.match(h.status.value, /转存完成/);
    assert.equal(h.chosenVersion.value, 'old-version');
    assert.equal(h.events.length, 0);
  } finally {
    h.close();
  }
});

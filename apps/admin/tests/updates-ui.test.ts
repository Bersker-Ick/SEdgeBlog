import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';
import { ApiFailure } from '../src/api.ts';
import { UpdateSourceProfileSchema } from '../../../packages/contracts/src/updates.ts';
import {
  compareUpdateVersions,
  updatePhase,
  updateTerminal,
} from '../src/update-state.ts';
async function harness(file: string, names: string) {
  const source = (
    await readFile(new URL(`../src/views/${file}.vue`, import.meta.url), 'utf8')
  ).match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
  const exports: any = {},
    calls: any[] = [],
    redirects: string[] = [];
  const hooks: {
    read?: (p: string) => any;
    write?: (p: string, b: any) => any;
    exchange?: () => boolean;
  } = {};
  const scope = vue.effectScope();
  scope.run(() =>
    runInNewContext(
      ts.transpileModule(source + `\nObject.assign(exports,{${names}});`, {
        compilerOptions: {
          module: ts.ModuleKind.CommonJS,
          target: ts.ScriptTarget.ES2023,
        },
      }).outputText,
      {
        exports,
        crypto: { randomUUID },
        setTimeout,
        clearTimeout,
        Date,
        JSON,
        fetch: async () => ({ ok: hooks.exchange?.() ?? true }),
        window: { location: { assign: (p: string) => redirects.push(p) } },
        require: (name: string) =>
          name === 'vue'
            ? { ...vue, onMounted: () => {}, onBeforeUnmount: () => {} }
            : name === 'vue-router'
              ? {
                  useRoute: () => ({ query: {} }),
                  useRouter: () => ({ replace: async () => {} }),
                }
              : name.endsWith('/api')
                ? {
                    session: vue.ref({ role: 'owner' }),
                    ApiFailure,
                    api: async (p: string) => hooks.read?.(p),
                    send: async (p: string, _m: string, b: any) => {
                      calls.push({ p, b: JSON.parse(JSON.stringify(b)) });
                      return hooks.write?.(p, b);
                    },
                  }
                : name.endsWith('/confirmation')
                  ? { confirmAction: async () => true }
                  : name.endsWith('/update-state')
                    ? { compareUpdateVersions, updatePhase, updateTerminal }
                    : name.endsWith('/updates')
                      ? { UpdateSourceProfileSchema }
                      : {},
      },
    ),
  );
  return { ...exports, calls, hooks, redirects, close: () => scope.stop() };
}
const plan = {
  planId: randomUUID(),
  digest: 'a'.repeat(64),
  releaseId: 'system-1',
  version: '1.1.0',
  baseGeneration: 'one',
  sourceProfileRevision: 1,
  expiresAt: '2099-01-01T00:00:00Z',
  blockers: [],
  changes: '修复',
  backupImpact: '备份',
  maintenance: '维护',
};
test('update versions compare numeric components and release candidates before the stable release', () => {
  for (const [newer, older] of [
    ['1.10.0', '1.9.9'],
    ['2.0.0', '1.99.99'],
    ['1.0.10', '1.0.9'],
    ['1.0.0-rc.10', '1.0.0-rc.2'],
    ['1.0.0', '1.0.0-rc.999'],
    ['1.0.1-rc.0', '1.0.0'],
    ['9007199254740993.0.0', '9007199254740992.0.0'],
  ]) {
    assert.equal(compareUpdateVersions(newer, older), 1);
    assert.equal(compareUpdateVersions(older, newer), -1);
  }
  assert.equal(compareUpdateVersions('1.2.3-rc.2', '1.2.3-rc.2'), 0);
  assert.equal(compareUpdateVersions('1.2.3', '1.2.3'), 0);
  assert.equal(compareUpdateVersions('1.2.3', 'development'), null);
  assert.equal(compareUpdateVersions('1.2.3-beta.1', '1.2.3'), null);
});
test('system update choices exclude old and equal versions, show newest first, and preserve the catalog', async () => {
  const h = await harness('Updates', 'available,state');
  try {
    const versions = [
      '1.0.0-rc.0',
      '1.0.0-rc.1',
      '1.0.0-rc.2',
      '1.0.0-rc.3',
      '1.0.0-rc.10',
      '1.0.0',
      '1.1.0',
    ];
    const releases = versions.map((version) => ({
      kind: 'system',
      status: 'available',
      version,
    }));
    h.state.value = {
      current: { version: '1.0.0-rc.2' },
      releases: [
        ...releases,
        { kind: 'theme', status: 'available', version: '9.0.0' },
        { kind: 'system', status: 'revoked', version: '8.0.0' },
      ],
    };
    assert.deepEqual(
      Array.from(h.available.value, (r: any) => r.version),
      ['1.1.0', '1.0.0', '1.0.0-rc.10', '1.0.0-rc.3'],
    );
    assert.deepEqual(
      h.state.value.releases
        .slice(0, versions.length)
        .map((r: any) => r.version),
      versions,
    );
    h.state.value.current.version = '1.0.0';
    assert.deepEqual(
      Array.from(h.available.value, (r: any) => r.version),
      ['1.1.0'],
    );
    for (const current of [{ version: 'development' }, undefined]) {
      h.state.value.current = current;
      assert.deepEqual(
        Array.from(h.available.value, (r: any) => r.version),
        versions.toReversed(),
      );
    }
  } finally {
    h.close();
  }
});
test('download failure offers the download retry while maintenance guidance is limited to failed installation or recovery', async () => {
  const h = await harness('Updates', 'operation,operationGuidance');
  try {
    h.operation.value = {
      kind: 'download',
      phase: 'failed',
      recoveryActions: ['retry-download'],
    };
    assert.match(
      h.operationGuidance.value,
      /检查更新来源.*下载更新.*本次记录重试/,
    );
    assert.doesNotMatch(h.operationGuidance.value, /维护|恢复步骤/);
    for (const kind of ['apply', 'recovery']) {
      for (const phase of ['failed', 'recovery_required']) {
        h.operation.value = {
          kind,
          phase,
          recoveryActions: ['resume-precommit-recovery'],
        };
        assert.match(h.operationGuidance.value, /维护入口中的恢复步骤/);
      }
    }
    for (const [kind, phase, recoveryActions] of [
      ['download', 'downloading', ['retry-download']],
      ['apply', 'succeeded', ['cleanup-operation-staging']],
      ['recovery', 'rolled_back', ['cleanup-operation-staging']],
      ['apply', 'failed', []],
      ['source-change', 'failed', ['retry']],
    ]) {
      h.operation.value = { kind, phase, recoveryActions };
      assert.equal(h.operationGuidance.value, '');
    }
  } finally {
    h.close();
  }
});
test('local storage and image import failures lead to host checks and read the original operation without downloading again', async () => {
  const h = await harness(
    'Updates',
    'operation,operationGuidance,pendingId,refreshOperation',
  );
  try {
    const operationId = randomUUID();
    h.pendingId.value = operationId;
    for (const [code, expected] of [
      ['LOCAL_STORAGE_UNAVAILABLE', /可用空间.*更新目录的读写状态/],
      ['LOCAL_IMAGE_IMPORT_FAILED', /Docker 服务.*镜像导入状态/],
    ] as const) {
      const failed = {
        operationId,
        kind: 'download',
        phase: 'failed',
        error: { code, message: '本地准备未完成' },
        recoveryActions: ['retry-download'],
      };
      h.operation.value = failed;
      assert.match(h.operationGuidance.value, expected);
      assert.match(h.operationGuidance.value, /刷新进度.*本次记录/);
      assert.doesNotMatch(h.operationGuidance.value, /来源|下载更新|恢复步骤/);
      h.hooks.read = (path: string) => {
        assert.equal(path, `/admin/updates/operations/${operationId}`);
        return failed;
      };
      await h.refreshOperation();
      assert.equal(h.operation.value.operationId, operationId);
      assert.equal(h.calls.length, 0);
    }
  } finally {
    h.close();
  }
});
test('download response loss retries the original operation instead of creating another download', async () => {
  const h = await harness('Updates', 'download,plan,error');
  try {
    h.plan.value = plan;
    h.hooks.write = () => {
      throw new ApiFailure(0, 'NETWORK', '断线');
    };
    await h.download();
    await h.download();
    assert.equal(h.calls.length, 2);
    assert.equal(h.calls[0].b.operationId, h.calls[1].b.operationId);
    assert.equal(h.calls[0].b.digest, plan.digest);
  } finally {
    h.close();
  }
});
test('installation first exchanges progress access and does not apply if the gateway is unavailable', async () => {
  const h = await harness('Updates', 'install,plan,verified,error');
  try {
    h.plan.value = plan;
    h.verified.value = true;
    h.hooks.write = () => ({ progressTicket: 'one-time' });
    h.hooks.exchange = () => false;
    await h.install();
    assert.equal(h.calls.length, 1);
    assert.match(h.calls[0].p, /progress-grants$/);
    assert.equal(h.redirects.length, 0);
    assert.ok(h.error.value);
  } finally {
    h.close();
  }
});
test('installation response loss opens independent progress for the same reserved operation', async () => {
  const h = await harness('Updates', 'install,plan,verified');
  try {
    h.plan.value = plan;
    h.verified.value = true;
    h.hooks.write = (p: string) => {
      if (p.endsWith('/apply')) throw new ApiFailure(0, 'NETWORK', '断线');
      return { progressTicket: 'one-time' };
    };
    await h.install();
    assert.equal(h.calls.length, 2);
    assert.equal(h.calls[0].b.operationId, h.calls[1].b.operationId);
    assert.deepEqual(h.redirects, ['/maintenance/updates/']);
  } finally {
    h.close();
  }
});
test('source editing clones reactive API data and invalidates prior probe on address edits', async () => {
  const h = await harness(
    'UpdateSources',
    'load,draft,baseUrl,probe,plan,candidate',
  );
  const endpoint = {
    id: 'primary',
    kind: 'sedge-static-v1',
    baseUrl: 'https://updates.example',
    redirectOrigins: [],
  };
  const profile = {
    id: 'main',
    name: '主来源',
    revision: 1,
    mode: 'sedge-static-v1',
    publisherId: 'sedge',
    enabled: true,
    metadata: [endpoint],
    artifacts: [endpoint],
    images: [],
    policy: {
      allowGithubFallback: false,
      timeoutSeconds: 30,
      maxDownloadBytes: 1024,
      maxProbeBytes: 1024,
    },
  };
  try {
    h.hooks.read = () => ({
      profiles: [profile],
      activeRevision: 1,
      probes: [],
    });
    await h.load();
    await vue.nextTick();
    h.probe.value = { probeId: randomUUID() };
    h.plan.value = plan;
    h.baseUrl.value = 'https://new.example';
    await vue.nextTick();
    assert.equal(h.probe.value, null);
    assert.equal(h.plan.value, null);
    const c = h.candidate();
    assert.equal(c.metadata[0].baseUrl, 'https://new.example');
    assert.equal(c.artifacts[0].baseUrl, 'https://new.example');
    assert.equal(profile.metadata[0].baseUrl, 'https://updates.example');
  } finally {
    h.close();
  }
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';
import { AgentUpdateScopeSchema } from '../../../packages/contracts/src/updates.ts';
async function harness(query: Record<string, string> = {}) {
  const redirects: string[] = [];
  const raw = await readFile(
    new URL('../src/views/AgentAccess.vue', import.meta.url),
    'utf8',
  );
  const source = raw.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
  const code = ts.transpileModule(
    source +
      '\nObject.assign(exports, {load,create,decide,reset,openForm,form,catalog,grants,plans,token,notice,error,busy,consent,consentGrant,compatibleGrants,authorizeClient,resumeOAuth,selectPreset,operationGroups,review,reviewAccess,preparePreviewAccess,updateScope,updateSources});',
    {
      compilerOptions: {
        target: ts.ScriptTarget.ES2023,
        module: ts.ModuleKind.CommonJS,
      },
    },
  ).outputText;
  const session = vue.ref<any>({ accountId: 'owner', role: 'owner' }),
    exports: any = {},
    writes: any[] = [];
  const catalog = {
    instanceId: 'test',
    operations: [{ name: 'content.save', title: '保存草稿', approval: 'none' }],
    availableTargets: [],
    availableStoragePolicies: [],
  };
  const hooks: {
    write?: (p: string, m: string, b: any) => any;
    read?: (p: string) => any;
  } = {};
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
  const scope = vue.effectScope();
  scope.run(() =>
    runInNewContext(code, {
      exports,
      require: (name: string) =>
        name === 'vue-router'
          ? { useRoute: () => ({ query }) }
          : name === 'vue'
            ? { ...vue, onMounted: () => {}, onUnmounted: () => {} }
            : name.endsWith('/api')
              ? {
                  session,
                  ApiFailure,
                  api: async (p: string) =>
                    hooks.read?.(p) ?? (p.endsWith('catalog') ? catalog : []),
                  send: async (p: string, m: string, b: any) => {
                    writes.push({
                      p,
                      m,
                      b:
                        b === undefined
                          ? undefined
                          : JSON.parse(JSON.stringify(b)),
                    });
                    return hooks.write?.(p, m, b);
                  },
                }
              : name.endsWith('/confirmation')
                ? { confirmAction: async () => true }
                : name.endsWith('/updates')
                  ? { AgentUpdateScopeSchema }
                  : {},
      URL,
      window: {
        location: {
          origin: 'https://blog.example',
          replace: (url: string) => redirects.push(url),
        },
        addEventListener() {},
        removeEventListener() {},
      },
      Date,
      Error,
      JSON,
    }),
  );
  await exports.load();
  return {
    ...exports,
    redirects,
    hooks,
    writes,
    session,
    ApiFailure,
    close: () => scope.stop(),
  };
}
test('grant creation preserves denied input and displays credential only after acknowledged write', async () => {
  const h = await harness();
  try {
    h.openForm();
    h.form.name = '写作';
    h.form.operations = ['content.save'];
    let resolve: any;
    h.hooks.write = () => new Promise((r) => (resolve = r));
    const pending = h.create();
    assert.equal(h.busy.value, true);
    assert.equal(h.token.value, '');
    assert.equal(h.grants.value.length, 0);
    resolve({ grant: { id: 'grant', name: '写作' }, token: 'synthetic-token' });
    await pending;
    assert.equal(h.token.value, 'synthetic-token');
    assert.equal(h.grants.value.length, 1);
    h.reset();
    assert.equal(h.token.value, '');
    await h.load();
    h.openForm();
    h.form.name = 'denied';
    h.form.operations = ['content.save'];
    h.hooks.write = () => {
      throw new h.ApiFailure(403, 'STEP_UP_REQUIRED', 'verify');
    };
    await h.create();
    assert.equal(h.error.value.code, 'STEP_UP_REQUIRED');
    assert.equal(h.form.name, 'denied');
    assert.equal(h.token.value, '');
  } finally {
    h.close();
  }
});
test('late credential response after logout never reappears', async () => {
  const h = await harness();
  try {
    h.openForm();
    h.form.name = 'test';
    h.form.operations = ['content.save'];
    let resolve: any;
    h.hooks.write = () => new Promise((r) => (resolve = r));
    const pending = h.create();
    h.session.value = null;
    await vue.nextTick();
    resolve({ grant: { id: 'late', name: 'late' }, token: 'synthetic-token' });
    await pending;
    assert.equal(h.token.value, '');
    assert.equal(h.grants.value.length, 0);
  } finally {
    h.close();
  }
});
test('approval sends reviewed digest only and conflict forces reload without success claim', async () => {
  const h = await harness();
  try {
    const p = {
      id: 'p',
      digest: 'reviewed',
      state: 'pending',
      expiresAt: new Date(Date.now() + 86400000).toISOString(),
    };
    h.plans.value = [p];
    h.hooks.write = () => {
      throw new h.ApiFailure(409, 'PLAN_STALE', 'stale');
    };
    await h.decide(p, 'approve');
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].b.digest, 'reviewed');
    assert.equal(h.notice.value, '');
    assert.equal(h.error.value.status, 409);
    assert.equal(h.plans.value.length, 0);
    await h.decide(p, 'approve');
    assert.equal(h.writes.length, 1);
  } finally {
    h.close();
  }
});
test('invalid selected scope and expiry cannot issue grant', async () => {
  const h = await harness();
  try {
    h.openForm();
    h.form.name = 'test';
    h.form.operations = ['content.save'];
    h.form.contentScope = 'selected';
    await h.create();
    assert.equal(h.writes.length, 0);
    h.form.contentIds = 'content-one';
    h.form.expiresAt = '2000-01-01';
    await h.create();
    assert.equal(h.writes.length, 0);
  } finally {
    h.close();
  }
});

test('OAuth consent excludes revoked and insufficient grants and requires an explicit selected grant', async () => {
  const h = await harness();
  try {
    h.consent.value = { id: 'consent', requestedOperations: ['content.save'] };
    h.grants.value = [
      {
        id: 'ok',
        operations: ['content.save'],
        expiresAt: new Date(Date.now() + 86400000).toISOString(),
      },
      {
        id: 'revoked',
        operations: ['content.save'],
        expiresAt: new Date(Date.now() + 86400000).toISOString(),
        revokedAt: new Date().toISOString(),
      },
      {
        id: 'missing',
        operations: ['content.read'],
        expiresAt: new Date(Date.now() + 86400000).toISOString(),
      },
    ];
    assert.equal(h.compatibleGrants.value.length, 1);
    assert.equal(h.compatibleGrants.value[0].id, 'ok');
    await h.authorizeClient();
    assert.equal(h.writes.length, 0);
    h.consentGrant.value = 'revoked';
    await h.authorizeClient();
    assert.equal(h.writes.length, 0);
    h.consentGrant.value = 'ok';
    h.hooks.write = () => {
      throw new h.ApiFailure(403, 'STEP_UP_REQUIRED', 'verify');
    };
    await h.authorizeClient();
    assert.equal(h.writes[0].b.grantId, 'ok');
    assert.equal(h.error.value.code, 'STEP_UP_REQUIRED');
  } finally {
    h.close();
  }
});

test('OAuth login continuation only redirects to same-origin authorize endpoint', async () => {
  const accepted = await harness({
    oauthAuthorize: '/oauth/authorize?client_id=test',
  });
  try {
    assert.equal(
      accepted.redirects[0],
      'https://blog.example/oauth/authorize?client_id=test',
    );
  } finally {
    accepted.close();
  }
  for (const requested of [
    'https://other.example/oauth/authorize',
    '/api/admin/settings',
    'javascript:alert(1)',
    'https://user@blog.example/oauth/authorize',
  ]) {
    const rejected = await harness({ oauthAuthorize: requested });
    try {
      assert.equal(rejected.redirects.length, 0);
      assert.match(rejected.error.value.message, /授权返回地址无效/);
    } finally {
      rejected.close();
    }
  }
});

test('task presets choose only their explicit workflow and preserve no previously selected deployment privilege', async () => {
  const h = await harness();
  try {
    h.catalog.value.operations = [
      'context.get',
      'content.save',
      'content.get',
      'release.deploy.plan',
      'diagnostics.create',
      'diagnostics.get',
      'repairs.plan',
      'alerts.list',
      'plans.execute',
    ].map((name) => ({
      name,
      title: name,
      approval: name.endsWith('.plan') ? 'required' : 'none',
    }));
    h.form.operations = ['release.deploy.plan'];
    h.selectPreset('readonly');
    assert.deepEqual(Array.from(h.form.operations), [
      'context.get',
      'content.get',
    ]);
    h.selectPreset('writing');
    assert.equal(h.form.operations.includes('content.save'), true);
    assert.equal(h.form.operations.includes('release.deploy.plan'), false);
    h.selectPreset('diagnostics');
    assert.equal(h.form.operations.includes('diagnostics.create'), true);
    assert.equal(h.form.operations.includes('repairs.plan'), false);
    assert.equal(h.form.operations.includes('plans.execute'), false);
  } finally {
    h.close();
  }
});
test('candidate preview access discards late ticket after logout and rejects unsafe entries', async () => {
  const h = await harness({
    candidate: '00000000-0000-4000-8000-000000000001',
  });
  try {
    h.review.value = { id: 'candidate', state: 'ready' };
    let finish: any;
    h.hooks.write = () => new Promise((resolve) => (finish = resolve));
    const pending = h.preparePreviewAccess();
    assert.equal(
      h.writes.at(-1).p,
      '/admin/agent-candidates/candidate/preview-access',
    );
    h.session.value = null;
    await vue.nextTick();
    finish({
      url: 'https://preview.example/__preview/enter?ticket=synthetic',
      expiresAt: 'future',
    });
    await pending;
    assert.equal(h.reviewAccess.value, null);
    h.session.value = { accountId: 'owner', role: 'owner' };
    await vue.nextTick();
    await h.load();
    h.review.value = { id: 'candidate', state: 'ready' };
    h.hooks.write = async () => ({
      url: 'https://user:password@preview.example/__preview/enter',
      expiresAt: 'future',
    });
    await h.preparePreviewAccess();
    assert.equal(h.reviewAccess.value, null);
    assert.match(String(h.error.value), /预览入口无效/);
    h.hooks.write = async () => ({
      url: 'https://preview.example/__preview/enter?ticket=synthetic',
      expiresAt: 'future',
    });
    await h.preparePreviewAccess();
    assert.match(h.reviewAccess.value.url, /__preview\/enter/);
  } finally {
    h.close();
  }
});

test('update preset grants only read and analysis and requires explicit source and budget scope', async () => {
  const h = await harness();
  try {
    h.catalog.value.operations = [
      'context.get',
      'capabilities.list',
      'updates.status',
      'updates.check',
      'updates.analyze',
      'updates.sources.list',
      'updates.download',
      'updates.apply.plan',
      'updates.repair.plan',
      'plans.execute',
    ].map((name) => ({ name, title: name, approval: 'none' }));
    h.selectPreset('updates');
    assert.ok(h.form.operations.includes('updates.status'));
    assert.ok(!h.form.operations.includes('updates.download'));
    assert.ok(!h.form.operations.includes('updates.apply.plan'));
    assert.ok(!h.form.operations.includes('plans.execute'));
    h.form.name = '更新检查';
    h.form.expiresAt = '2099-01-01';
    await h.create();
    assert.equal(h.writes.length, 0);
    h.updateScope.sourceIds = ['main'];
    h.updateScope.maxDownloadBytes = 0;
    h.updateScope.maxProbeBytes = 1024;
    h.hooks.write = (_p: string, _m: string, b: any) => ({
      token: 'new-private-token',
      grant: { id: 'grant-update', name: b.name },
    });
    await h.create();
    assert.equal(h.writes.length, 1);
    assert.deepEqual(h.writes[0].b.updateScope.sourceIds, ['main']);
    assert.equal(h.writes[0].b.updateScope.maxDownloadBytes, 0);
  } finally {
    h.close();
  }
});

import test from 'node:test';
import assert from 'node:assert/strict';
import * as vue from 'vue';
import { createPublicationQueue } from '../src/publication-queue.ts';
import { bindPublicationQueue } from '../src/publication-bindings.ts';
import { publicationStore } from '../src/publication-operations.ts';
import { releaseStatus, needsAttention } from '../src/release-status.ts';

class ApiFailure extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
  ) {
    super(message);
  }
}
function storage() {
  const data = new Map<string, string>();
  return {
    get length() {
      return data.size;
    },
    key: (index: number) => [...data.keys()][index] ?? null,
    getItem: (key: string) => data.get(key) || null,
    setItem: (key: string, value: string) => {
      data.set(key, value);
    },
    removeItem: (key: string) => {
      data.delete(key);
    },
  };
}
function harness(owner = 'account-alice') {
  const store = storage();
  const writes: any[] = [];
  const reads: string[] = [];
  let ids = 0;
  let failure: unknown = null;
  let receipt: any = null;
  const receiptMissing = { status: 404 };
  const session = vue.ref({ accountId: owner, username: owner });
  const queue = bindPublicationQueue({
    storage: store,
    send: async (path: string, method: string, body: any) => {
      writes.push({ path, method, body });
      if (failure) throw failure;
      return {
        operationId: body.operationId,
        releaseId: 'release-1',
        generation: 1,
        resolved: true,
      };
    },
    api: async (path: string) => {
      reads.push(path);
      if (failure && (failure as ApiFailure).status >= 500) throw failure;
      if (receiptMissing) {
        if (receipt) return receipt;
        throw new ApiFailure(404, 'OPERATION_NOT_FOUND', '没有回执');
      }
      return receipt;
    },
    session,
    ApiFailure,
    newOperationId: () => `operation-${++ids}`,
  });
  return {
    store,
    writes,
    reads,
    session,
    queue,
    fail: (value: unknown) => (failure = value),
    setReceipt: (value: any) => (receipt = value),
  };
}

test('发布操作号在发出前落盘，成功后清除，账号之间互相隔离', async () => {
  const h = harness();
  const receipt = await h.queue.queue(
    { selections: [{ id: 'a', revision: 1 }] },
    'content:a:1',
  );
  assert.equal(receipt.resolved, true);
  assert.equal(h.writes.length, 1);
  assert.equal(h.writes[0].path, '/admin/publish');
  assert.equal(h.writes[0].body.operationId, 'operation-1');
  assert.equal(h.queue.pending().length, 0);
  // A second account never sees the first account's pending work.
  const other = storage();
  other.setItem(
    'sedge-publish-v1:account-bob',
    other.getItem('sedge-publish-v1:account-alice') || '[]',
  );
  assert.equal(
    publicationStore(other, 'account-bob').read().length,
    0,
    'a different account must not inherit pending operations',
  );
});

test('响应丢失时用原操作号找回回执，不换新操作号重新发布', async () => {
  const h = harness();
  h.fail(new ApiFailure(0, 'NETWORK', '连接中断'));
  await assert.rejects(
    h.queue.queue({ selections: [{ id: 'a', revision: 1 }] }, 'content:a:1'),
    /发布结果尚未确认/,
  );
  assert.equal(h.writes.length, 1, 'the publish request was sent once');
  assert.equal(h.reads.length, 1, 'the receipt was read instead of resending');
  assert.equal(h.reads[0], '/admin/publish-operations/operation-1');
  assert.equal(h.queue.pending().length, 1, 'the operation stays pending');
  // The receipt turns up later; resolving it must not publish again.
  h.setReceipt({
    operationId: 'operation-1',
    releaseId: 'release-9',
    generation: 9,
    resolved: true,
  });
  const found = await h.queue.readReceipt('operation-1');
  assert.equal(found.releaseId, 'release-9');
  h.queue.forget('operation-1');
  assert.equal(h.queue.pending().length, 0);
  assert.equal(h.writes.length, 1, 'resolving a receipt must not publish');
});

test('服务端拒绝发布时原样报错，不当作未知结果', async () => {
  const h = harness();
  h.fail(new ApiFailure(409, 'OVERRIDE_REASON_REQUIRED', '请填写覆盖原因'));
  await assert.rejects(
    h.queue.queue({ selections: [{ id: 'a', revision: 1 }] }, 'content:a:1'),
    (error: any) => error.code === 'OVERRIDE_REASON_REQUIRED',
  );
  assert.equal(h.reads.length, 0, 'a rejected request needs no receipt lookup');
  assert.equal(h.queue.pending().length, 1, 'the author can retry the same id');
});

test('服务不可用时保持待核对，回执确实不存在时提示先核对发布记录', async () => {
  const h = harness();
  h.fail(new ApiFailure(503, 'UNAVAILABLE', '服务暂不可用'));
  await assert.rejects(
    h.queue.queue({ selections: [] }, 'settings'),
    /服务暂不可用/,
  );
  assert.equal(h.writes.length, 1, 'an unknown result is never resent');
  assert.equal(h.queue.pending()[0].context, 'settings');
  // The server answers but holds no receipt: that is a definite "not committed".
  h.fail(null);
  assert.equal(await h.queue.readReceipt('operation-1'), null);
});

test('下载错误体保留结构化错误码并能中止传输，界面据此给出验证入口', async () => {
  const module = await import('../src/api.ts');
  const originalFetch = globalThis.fetch;
  const created: { download: string; click: () => void }[] = [];
  const globals = globalThis as any;
  const originalCreate = URL.createObjectURL;
  globals.document = {
    createElement: () => {
      const a: any = {
        download: '',
        click() {
          created.push(a);
        },
      };
      return a;
    },
  };
  URL.createObjectURL = () => 'blob:synthetic';
  URL.revokeObjectURL = () => {};
  try {
    // A step-up challenge answers with a JSON body, not a file.
    globals.fetch = async () => ({
      ok: false,
      status: 403,
      json: async () => ({
        error: { code: 'STEP_UP_REQUIRED', message: '请先验证身份' },
      }),
    });
    module.session.value = { username: 'alice', csrfToken: 'synthetic' };
    await assert.rejects(
      module.download('/admin/backups/b1', 'backup.sqlite'),
      (error: any) =>
        error instanceof module.ApiFailure &&
        error.status === 403 &&
        error.code === 'STEP_UP_REQUIRED',
    );
    // A 403 is not a sign-out, so the session survives for the verification.
    assert.equal(module.session.value?.username, 'alice');
    // Permission and missing-file problems keep their own distinct codes.
    for (const [status, code] of [
      [403, 'FORBIDDEN'],
      [404, 'NOT_FOUND'],
      [500, 'INTERNAL'],
    ] as const) {
      globals.fetch = async () => ({
        ok: false,
        status,
        json: async () => ({ error: { code, message: '失败' } }),
      });
      await assert.rejects(
        module.download('/admin/backups/b1', 'backup.sqlite'),
        (error: any) => error.code === code,
      );
    }
    // A body that is not JSON still produces a usable failure.
    globals.fetch = async () => ({
      ok: false,
      status: 502,
      json: async () => {
        throw new Error('not json');
      },
    });
    await assert.rejects(
      module.download('/admin/backups/b1', 'backup.sqlite'),
      (error: any) => error instanceof module.ApiFailure,
    );
    // A streamed body reports progress and reaches the download once.
    const chunks = [
      new TextEncoder().encode('one'),
      new TextEncoder().encode('two'),
    ];
    const progress: number[] = [];
    globals.fetch = async () => ({
      ok: true,
      status: 200,
      headers: new Map([['content-length', '6']]) as any,
      body: {
        getReader() {
          let index = 0;
          return {
            read: async () =>
              index < chunks.length
                ? { done: false, value: chunks[index++] }
                : { done: true, value: undefined },
          };
        },
      },
      blob: async () => new Blob(chunks),
    });
    await module.download('/admin/backups/b1', 'backup.sqlite', {
      onProgress: ({ received, total }) => {
        progress.push(received);
        assert.equal(total, 6);
      },
    });
    assert.deepEqual(progress, [0, 3, 6]);
    assert.equal(created.length, 1);
    assert.equal(created[0].download, 'backup.sqlite');
    // A cancelled transfer throws the abort instead of completing.
    const controller = new AbortController();
    controller.abort();
    globals.fetch = async () => {
      throw new DOMException('aborted', 'AbortError');
    };
    await assert.rejects(
      module.download('/admin/backups/b1', 'backup.sqlite', {
        signal: controller.signal,
      }),
      (error: any) => error.name === 'AbortError',
    );
  } finally {
    globals.fetch = originalFetch;
    delete globals.document;
    URL.createObjectURL = originalCreate;
  }
});

test('发布状态只把仍在推进的目标算作进行中', () => {
  const item = (states: string[], release: Record<string, any> = {}) => ({
    id: 'r',
    generation: 1,
    createdAt: '2026-09-26T00:00:00.000Z',
    state: 'built',
    error: null,
    revoked: false,
    theme: null,
    cleanup: [],
    deployments: states.map((state, index) => ({
      id: `d${index}`,
      target: 'target',
      state,
      url: null,
      error: null,
    })),
    ...release,
  });
  // The mixed terminal case the audit reproduced: nothing is still running.
  assert.equal(
    releaseStatus(item(['succeeded', 'superseded'])),
    '已结束，部分目标已被后续发布替代',
  );
  assert.equal(
    releaseStatus(item(['superseded', 'superseded'])),
    '已结束，部分目标已被后续发布替代',
  );
  assert.equal(releaseStatus(item(['succeeded', 'succeeded'])), '发布完成');
  assert.equal(releaseStatus(item(['queued', 'uploading'])), '正在发布');
  assert.equal(releaseStatus(item(['succeeded', 'verifying'])), '正在发布');
  assert.equal(
    releaseStatus(item(['succeeded', 'unknown'])),
    '需要核对发布结果',
  );
  assert.equal(
    releaseStatus(item(['succeeded', 'blocked'])),
    '需要重新确认发布',
  );
  assert.equal(
    releaseStatus(item(['succeeded', 'failed'])),
    '部分目标发布失败',
  );
  assert.equal(releaseStatus(item([])), '已生成页面，尚未上线');
  assert.equal(releaseStatus(item([], { state: 'failed' })), '构建失败');
  assert.equal(releaseStatus(item([], { state: 'queued' })), '排队中');
  assert.equal(releaseStatus(item([], { state: 'building' })), '正在生成页面');
  // No state combination without an active target may read as ongoing.
  const terminal = ['succeeded', 'superseded', 'failed', 'unknown', 'blocked'];
  for (const a of terminal)
    for (const b of terminal)
      assert.notEqual(
        releaseStatus(item([a, b])),
        '正在发布',
        `${a}+${b} must not be reported as publishing`,
      );
  assert.equal(needsAttention(item(['succeeded', 'superseded'])), false);
  assert.equal(needsAttention(item(['succeeded', 'unknown'])), true);
  assert.equal(
    needsAttention(
      item(['succeeded'], { cleanup: [{ state: 'waiting' } as any] }),
    ),
    true,
  );
});

test('发布队列依赖全部注入，可在无浏览器全局下复用同一实现', () => {
  const queue = createPublicationQueue({
    storage: storage(),
    send: async () => ({}) as any,
    api: async () => null as any,
    owner: () => 'x',
    newOperationId: () => 'fixed',
    isUnknownResult: (error) => (error as any)?.status === 0,
    isNotFound: (error) => (error as any)?.status === 404,
  });
  assert.equal(typeof queue.queue, 'function');
  assert.equal(typeof queue.pending, 'function');
  assert.equal(typeof queue.forget, 'function');
});

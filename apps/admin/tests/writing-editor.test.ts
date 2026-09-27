import { codeEditorHarness } from './helpers/code-editor.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile, mkdtemp, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { runInNewContext } from 'node:vm';
import { createRequire } from 'node:module';
import ts from 'typescript';
import * as vue from 'vue';
import { openDb } from '../../../apps/server/src/db.ts';
import { initAuthorization } from '../../../apps/server/src/authorization.ts';
import { saveContent, getContent } from '../../../apps/server/src/content.ts';
import {
  saveWriting,
  writingReceipt,
} from '../../../apps/server/src/writing.ts';
import { listPlugins } from '../../../apps/server/src/extensions.ts';
import { ContentInputSchema } from '@sedge/contracts';
import * as drafts from '../src/writing-draft.ts';
import { bindPublicationQueue } from '../src/publication-bindings.ts';
const require = createRequire(
  new URL('../src/views/Editor.vue', import.meta.url),
);
const source = (
  await readFile(new URL('../src/views/Editor.vue', import.meta.url), 'utf8')
).match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
const code = ts.transpileModule(
  source +
    `\nObject.assign(exports,{content,record,ready,saving,dirty,owner,recovery,pendingSave,saveConflict,autoPaused,autosaveBlocked,load,save,restoreRecovery,scheduleAutosave,uploads,uploadFiles,runUpload,selectedFiles,editor,publish,publishReason,chosenRevision,uploadStoragePolicyId,toggleMedia,insert,message,CodeEditor,VisualEditor,editorMode,editorSwitching,editorLoadError,switchEditor});`,
  {
    compilerOptions: {
      target: ts.ScriptTarget.ES2023,
      module: ts.ModuleKind.CommonJS,
    },
  },
).outputText;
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
    data,
  };
}
const post = (path = '/editor') =>
  ContentInputSchema.parse({
    kind: 'post',
    format: 'markdown',
    title: '原标题',
    path,
    body: '原正文',
  });
async function fixture() {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-editor-'));
  const db = openDb(join(directory, 'test.sqlite'));
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'alice',
    'unused-test-password',
  );
  initAuthorization(db);
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'bob',
    'unused-test-password',
  );
  initAuthorization(db);
  return {
    db,
    directory,
    close: async () => {
      db.close();
      await rm(directory, { recursive: true, force: true });
    },
  };
}
async function harness(
  db: ReturnType<typeof openDb>,
  id?: string,
  local = storage(),
  tab = 'test-tab',
) {
  const props = vue.reactive<{ kind: string; id?: string }>({
    kind: 'post',
    id,
  });
  const session = vue.ref<any>({
      username: 'alice',
      accountId: 'account-alice',
      csrfToken: 'synthetic',
    }),
    scope = vue.effectScope(),
    sessionStorage = storage();
  sessionStorage.setItem('sedge-writing-tab', tab);
  const timers = new Map<number, () => void>();
  let timerId = 0,
    sends = 0;
  const hook: {
    send?: () => Promise<void>;
    afterSend?: (result: any) => Promise<void>;
    upload?: (file: File, options: any) => Promise<any>;
    publish?: (request: unknown) => Promise<unknown>;
    componentError?: string;
  } = {};
  const exports: any = {};
  const api = async (path: string) => {
    if (path === '/admin/writing/plugins') return listPlugins(db);
    if (path.startsWith('/admin/writing/operations/'))
      return writingReceipt(
        db,
        session.value.username,
        path.split('/').at(-1)!,
      );
    if (path.endsWith('/revisions'))
      return db
        .prepare(
          'SELECT revision,created_at createdAt,value FROM revisions WHERE content_id=? ORDER BY revision DESC',
        )
        .all(path.split('/')[3])
        .map((r: any) => ({
          revision: r.revision,
          createdAt: r.createdAt,
          content: JSON.parse(r.value),
        }));
    if (path.startsWith('/admin/contents/'))
      return getContent(db, path.split('/')[3]);
    throw Error('unexpected read ' + path);
  };
  const send = async (path: string, method: string, body: any) => {
    if (path === '/admin/publish') return hook.publish?.(body);
    assert.equal(path, '/admin/writing/save');
    sends++;
    await hook.send?.();
    try {
      const result = saveWriting(db, session.value.username, body);
      await hook.afterSend?.(result);
      return result;
    } catch (e: any) {
      if (e instanceof ApiFailure) throw e;
      throw new ApiFailure(e.status || 500, e.code || 'SERVER', e.message);
    }
  };
  scope.run(() =>
    runInNewContext(code, {
      exports,
      require: (name: string) =>
        name === 'vue'
          ? { ...vue, onMounted: () => {}, onBeforeUnmount: () => {} }
          : name === 'vue-router'
            ? {
                useRouter: () => ({
                  replace: async (path: string) => {
                    props.id = path.split('/').at(-1);
                    await vue.nextTick();
                  },
                }),
                onBeforeRouteLeave: () => {},
                onBeforeRouteUpdate: () => {},
              }
            : name === '../api'
              ? {
                  api,
                  send,
                  session,
                  ApiFailure,
                  dateText: (x: string) => x,
                  downloadLocal: () => {},
                }
              : name === '../confirmation'
                ? { confirmAction: async () => true }
                : name === '../writing-draft'
                  ? drafts
                  : name === '../publication-bindings'
                    ? {
                        bindPublicationQueue: (deps: any) =>
                          bindPublicationQueue({ ...deps, storage: local }),
                      }
                  : name === '../media-upload'
                    ? {
                        uploadMediaFile: (file: File, options: any) =>
                          hook.upload!(file, options),
                        discardMediaUpload: async () => {},
                        retryMediaUpload: async () => {
                          throw Error('unexpected retry');
                        },
                      }
                    : name.endsWith('.vue')
                      ? (() => {
                          if (
                            hook.componentError &&
                            name.endsWith(hook.componentError)
                          )
                            throw Error(
                              'Failed to fetch dynamically imported module',
                            );
                          return {};
                        })()
                      : require(name),
      defineProps: () => props,
      localStorage: local,
      sessionStorage,
      crypto,
      TextEncoder,
      window: {},
      console,
      setTimeout: (callback: () => void) => {
        const id = ++timerId;
        timers.set(id, callback);
        return id;
      },
      clearTimeout: (id: number) => timers.delete(id),
    }),
  );
  const settle = async () => {
    for (let i = 0; i < 10; i++) await vue.nextTick();
  };
  await settle();
  exports.uploadStoragePolicyId.value = 'synthetic-storage-policy';
  return {
    state: exports,
    props,
    session,
    local,
    timers,
    hook,
    settle,
    recoveryDraft: (owner: string) => {
      const prefix = `sedge-writing-v1:${encodeURIComponent(owner)}:`;
      const key = [...local.data.keys()].find((entry) =>
        entry.startsWith(prefix),
      );
      return key
        ? drafts.readRecovery(
            local,
            owner,
            decodeURIComponent(key.slice(prefix.length)),
          )
        : null;
    },
    fire: async () => {
      const tasks = [...timers.values()];
      timers.clear();
      tasks.forEach((f) => f());
      await settle();
    },
    sends: () => sends,
    close: () => scope.stop(),
  };
}
test('自动保存保留请求过程中继续输入，随后保存下一修订', async () => {
  const f = await fixture();
  const c = saveContent(f.db, post());
  const h = await harness(f.db, c.id);
  try {
    let release!: () => void;
    h.hook.send = () =>
      new Promise<void>((resolve) => {
        release = resolve;
      });
    h.state.content.value.body = '第一段编辑';
    await h.settle();
    await h.fire();
    assert.equal(h.state.saving.value, true);
    h.state.content.value.body = '第一段编辑\n请求中继续输入';
    await h.settle();
    release();
    await h.settle();
    assert.equal(getContent(f.db, c.id).content.body, '第一段编辑');
    assert.equal(h.state.content.value.body, '第一段编辑\n请求中继续输入');
    assert.equal(h.state.content.value.baseRevision, 2);
    delete h.hook.send;
    await h.fire();
    assert.equal(
      getContent(f.db, c.id).content.body,
      '第一段编辑\n请求中继续输入',
    );
    assert.equal(getContent(f.db, c.id).revision, 3);
  } finally {
    h.close();
    await f.close();
  }
});
test('未知新建结果重试先核对回执，不重复新建；网络错误暂停自动重试', async () => {
  const f = await fixture();
  const h = await harness(f.db);
  try {
    h.hook.afterSend = async () => {
      throw new ApiFailure(0, 'NETWORK', 'synthetic lost response');
    };
    h.state.content.value.title = '新建文章';
    h.state.content.value.body = '正文';
    await h.settle();
    await h.fire();
    assert.equal(h.state.autoPaused.value, true);
    assert.equal(h.state.pendingSave.value !== null, true);
    assert.equal(h.sends(), 1);
    await h.fire();
    assert.equal(h.sends(), 1);
    delete h.hook.afterSend;
    await h.state.save(false);
    await h.settle();
    assert.equal(h.sends(), 1);
    assert(h.state.record.value.id);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM contents').get() as any).n,
      1,
    );
  } finally {
    h.close();
    await f.close();
  }
});
test('旧标签页遇冲突暂停并保留编辑；恢复旧副本也不会覆盖较新服务器', async () => {
  const f = await fixture();
  const c = saveContent(f.db, post());
  const h = await harness(f.db, c.id);
  try {
    h.state.content.value.body = '本页未保存';
    await h.settle();
    saveContent(
      f.db,
      { ...c.content, body: '另一页最新正文', baseRevision: 1 },
      c.id,
    );
    await h.fire();
    assert.equal(h.state.saveConflict.value, true);
    assert.equal(h.state.autoPaused.value, true);
    assert.equal(h.state.content.value.body, '本页未保存');
    assert.equal(getContent(f.db, c.id).content.body, '另一页最新正文');
    const recovered = await harness(f.db, c.id, h.local);
    try {
      assert(recovered.state.recovery.value);
      await recovered.fire();
      assert.equal(recovered.sends(), 0);
      await recovered.state.restoreRecovery();
      await recovered.fire();
      assert.equal(recovered.state.saveConflict.value, true);
      assert.equal(recovered.sends(), 0);
      assert.equal(recovered.state.content.value.body, '本页未保存');
    } finally {
      recovered.close();
    }
  } finally {
    h.close();
    await f.close();
  }
});
test('保存中切换内容或账号，旧请求结果不能写入新编辑器', async () => {
  const f = await fixture();
  const a = saveContent(f.db, post('/a')),
    b = saveContent(f.db, post('/b'));
  const h = await harness(f.db, a.id);
  try {
    let release!: () => void;
    h.hook.send = () =>
      new Promise<void>((resolve) => {
        release = resolve;
      });
    h.state.content.value.title = '保存中的A';
    await h.settle();
    await h.fire();
    h.props.id = b.id;
    await h.settle();
    release();
    await h.settle();
    assert.equal(h.state.record.value.id, b.id);
    assert.equal(h.state.content.value.path, '/b');
    assert.equal(getContent(f.db, b.id).revision, 1);
    h.state.content.value.body = 'alice的未保存内容';
    await h.settle();
    h.session.value = {
      username: 'bob',
      accountId: 'account-bob',
      csrfToken: 'synthetic',
    };
    await h.settle();
    await h.fire();
    assert.equal(h.state.owner.value, 'account-bob');
    assert.equal(h.state.recovery.value, null);
    assert.equal(h.state.content.value.body, '原正文');
  } finally {
    h.close();
    await f.close();
  }
});

test('选择多张图片全部进入独立上传队列，失败保留原操作，成功才插入永久地址', async () => {
  const f = await fixture(),
    c = saveContent(f.db, post()),
    h = await harness(f.db, c.id);
  try {
    const inserted: string[] = [],
      requests: {
        id: string;
        name: string;
        storagePolicyId: string;
        resolve: (v: any) => void;
        reject: (e: Error) => void;
      }[] = [];
    h.state.editor.value = {
      capture: () => ({ from: 1, to: 1 }),
      track: (anchor: any) => anchor,
      release: () => {},
      insertAt: (_anchor: any, text: string) => {
        inserted.push(text);
        return true;
      },
    };
    h.hook.upload = (file, options) =>
      new Promise((resolve, reject) =>
        requests.push({
          id: options.operationId,
          name: file.name,
          storagePolicyId: options.storagePolicyId,
          resolve,
          reject,
        }),
      );
    h.state.selectedFiles([
      new File(['a'], 'a.png', { type: 'image/png' }),
      new File(['b'], 'b.png', { type: 'image/png' }),
    ]);
    await h.settle();
    assert.equal(requests.length, 2);
    assert.equal(requests[0].storagePolicyId, 'synthetic-storage-policy');
    assert.equal(requests[1].storagePolicyId, 'synthetic-storage-policy');
    assert.notEqual(requests[0].id, requests[1].id);
    assert.equal(inserted.length, 0);
    requests[0].resolve({
      url: 'https://images.example/a.png',
      name: 'a.png',
      alt: '第一张',
    });
    requests[1].reject(new Error('synthetic upload failure'));
    await h.settle();
    assert.equal(inserted.length, 1);
    assert(inserted[0].includes('https://images.example/a.png'));
    assert.equal(h.state.uploads.value.length, 1);
    assert.equal(h.state.uploads.value[0].state, 'failed');
    h.state.uploadStoragePolicyId.value = 'changed-storage-policy';
    void h.state.runUpload(h.state.uploads.value[0]);
    await h.settle();
    assert.equal(requests[2].id, requests[1].id);
    assert.equal(requests[2].storagePolicyId, requests[1].storagePolicyId);
    requests[2].resolve({ url: 'https://images.example/b.png', name: 'b.png' });
    await h.settle();
    assert.equal(inserted.length, 2);
    assert.equal(h.state.uploads.value.length, 0);
  } finally {
    h.close();
    await f.close();
  }
});

test('关闭标签页后新标签页发现遗留编辑，明确恢复前不写入，旧修订恢复后仍暂停', async () => {
  const f = await fixture(),
    c = saveContent(f.db, post()),
    local = storage(),
    original = await harness(f.db, c.id, local, 'closed-tab');
  try {
    original.state.content.value.body = '关闭前未保存的段落';
    await original.settle();
    original.close();
    saveContent(
      f.db,
      { ...c.content, body: '服务器已更新', baseRevision: 1 },
      c.id,
    );
    const reopened = await harness(f.db, c.id, local, 'new-tab-after-crash');
    try {
      assert(reopened.state.recovery.value);
      assert.equal(
        reopened.state.recovery.value.content.body,
        '关闭前未保存的段落',
      );
      assert.equal(reopened.state.content.value.body, '服务器已更新');
      await reopened.fire();
      assert.equal(reopened.sends(), 0);
      await reopened.state.restoreRecovery();
      await reopened.fire();
      assert.equal(reopened.state.content.value.body, '关闭前未保存的段落');
      assert.equal(reopened.state.saveConflict.value, true);
      assert.equal(reopened.sends(), 0);
      assert.equal(getContent(f.db, c.id).content.body, '服务器已更新');
    } finally {
      reopened.close();
    }
  } finally {
    original.close();
    await f.close();
  }
});

test('遗留未知请求的回执早于服务器新修订时，核对成功也必须保留编辑并暂停', async () => {
  const f = await fixture(),
    local = storage(),
    original = await harness(f.db, undefined, local, 'closed-pending-tab');
  try {
    original.hook.afterSend = async () => {
      throw new ApiFailure(0, 'NETWORK', 'synthetic response loss');
    };
    original.state.content.value.title = '待核对的新文章';
    original.state.content.value.body = '关闭前的正文';
    await original.settle();
    await original.fire();
    const row = f.db.prepare('SELECT id FROM contents').get() as { id: string },
      saved = getContent(f.db, row.id);
    saveContent(
      f.db,
      {
        ...saved.content,
        body: '其他标签页的后续更新',
        baseRevision: saved.revision,
      },
      row.id,
    );
    original.close();
    const reopened = await harness(f.db, undefined, local, 'new-pending-tab');
    try {
      assert(reopened.state.recovery.value);
      await reopened.state.restoreRecovery();
      await reopened.fire();
      assert.equal(reopened.state.saveConflict.value, true);
      assert.equal(reopened.state.autoPaused.value, true);
      assert.equal(reopened.state.content.value.body, '关闭前的正文');
      assert.equal(reopened.state.record.value.revision, 2);
      assert.equal(reopened.state.pendingSave.value, null);
      assert.equal(reopened.sends(), 0);
      assert.equal(reopened.props.id, row.id);
      assert.equal(
        getContent(f.db, row.id).content.body,
        '其他标签页的后续更新',
      );
    } finally {
      reopened.close();
    }
  } finally {
    original.close();
    await f.close();
  }
});

test('多图上传逆序完成仍按选择顺序插入，等待期间输入保持真实CodeMirror锚点映射', async () => {
  const f = await fixture(),
    c = saveContent(f.db, post()),
    h = await harness(f.db, c.id),
    cm = codeEditorHarness(
      h.state.content.value.body,
      { anchor: 1 },
      (body) => {
        h.state.content.value.body = body;
      },
    );
  try {
    h.state.editor.value = cm;
    const requests: { resolve: (item: any) => void }[] = [];
    h.hook.upload = () => new Promise((resolve) => requests.push({ resolve }));
    h.state.selectedFiles([
      new File(['1'], 'first.png', { type: 'image/png' }),
      new File(['2'], 'second.png', { type: 'image/png' }),
    ]);
    await h.settle();
    requests[1].resolve({
      url: 'https://images.example/second.png',
      name: 'second.png',
    });
    await h.settle();
    assert.equal(h.state.content.value.body, '原正文');
    assert.equal(h.state.uploads.value[1].state, 'ready');
    cm.getView().dispatch({ changes: { from: 0, insert: '前置' } });
    await h.settle();
    const stored = h.recoveryDraft('account-alice')!;
    assert.equal(
      (stored.uploads![0] as any).batchId,
      (stored.uploads![1] as any).batchId,
    );
    assert.equal((stored.uploads![0] as any).order, 0);
    assert.equal((stored.uploads![1] as any).order, 1);
    requests[0].resolve({
      url: 'https://images.example/first.png',
      name: 'first.png',
    });
    await h.settle();
    const body = h.state.content.value.body;
    assert(body.startsWith('前置原\n![first.png]'));
    assert(body.indexOf('first.png') < body.indexOf('second.png'));
    assert(body.endsWith('正文'));
    assert.equal(h.state.uploads.value.length, 0);
  } finally {
    cm.close();
    h.close();
    await f.close();
  }
});

test('前一张上传失败时后一张暂不插入，原操作重试成功后按原顺序插入', async () => {
  const f = await fixture(),
    c = saveContent(f.db, post()),
    h = await harness(f.db, c.id);
  try {
    const inserted: string[] = [],
      requests: {
        id: string;
        resolve: (item: any) => void;
        reject: (error: Error) => void;
      }[] = [];
    h.state.editor.value = {
      capture: () => ({ from: 1, to: 1 }),
      track: (x: any) => x,
      release: () => {},
      insertAt: (_a: any, text: string) => {
        inserted.push(text);
        return true;
      },
    };
    h.hook.upload = (_file, options) =>
      new Promise((resolve, reject) =>
        requests.push({ id: options.operationId, resolve, reject }),
      );
    h.state.selectedFiles([
      new File(['1'], 'first.png', { type: 'image/png' }),
      new File(['2'], 'second.png', { type: 'image/png' }),
    ]);
    await h.settle();
    requests[0].reject(Error('synthetic failure'));
    requests[1].resolve({
      url: 'https://images.example/second.png',
      name: 'second.png',
    });
    await h.settle();
    assert.equal(inserted.length, 0);
    void h.state.runUpload(h.state.uploads.value[0]);
    await h.settle();
    assert.equal(requests[2].id, requests[0].id);
    requests[2].resolve({
      url: 'https://images.example/first.png',
      name: 'first.png',
    });
    await h.settle();
    assert.equal(inserted.length, 2);
    assert(inserted[0].includes('first.png'));
    assert(inserted[1].includes('second.png'));
  } finally {
    h.close();
    await f.close();
  }
});

test('单篇发布按角色限制并提交选中修订的覆盖审核原因', async () => {
  const f = await fixture();
  const c = saveContent(f.db, post());
  const h = await harness(f.db, c.id);
  try {
    const requests: any[] = [];
    h.hook.publish = async (request) => {
      requests.push(request);
      return {};
    };
    h.session.value.role = 'author';
    await h.state.publish();
    assert.equal(requests.length, 0);
    h.session.value.role = 'admin';
    h.state.publishReason.value = '  已复查本次修正  ';
    await h.state.publish();
    assert.equal(requests.length, 1);
    assert.equal(requests[0].reason, '已复查本次修正');
    assert.equal(requests[0].selections[0].revision, c.revision);
  } finally {
    h.close();
    await f.close();
  }
});

test('媒体库插入位置失效时保留正文并说明重新选择位置，释放旧锚点', async () => {
  const f = await fixture();
  const c = saveContent(f.db, post());
  const h = await harness(f.db, c.id);
  try {
    const anchor = { from: 2, to: 2, mode: 'source', valid: false };
    const released: unknown[] = [];
    h.state.editor.value = {
      capture: () => anchor,
      insertAt: () => false,
      release: (value: unknown) => released.push(value),
    };
    h.state.toggleMedia();
    await h.state.insert({
      url: 'https://images.example/review.png',
      name: '图片',
    });
    assert.equal(h.state.content.value.body, c.content.body);
    assert.match(h.state.message.value, /原插入位置已改变/);
    assert.deepEqual(released, [anchor]);
  } finally {
    h.close();
    await f.close();
  }
});

test('旧标签页的可视化代码包失效时退出切换锁，返回源码且草稿仍可保存', async () => {
  const f = await fixture();
  const c = saveContent(f.db, post());
  const h = await harness(f.db, c.id);
  try {
    h.state.content.value.body = '不可丢失的最新草稿';
    await h.state.switchEditor('visual');
    assert.equal(h.state.editorSwitching.value, true);
    h.hook.componentError = 'VisualEditor.vue';
    await assert.rejects(
      h.state.VisualEditor.__asyncLoader(),
      /dynamically imported module/,
    );
    assert.equal(h.state.editorSwitching.value, false);
    assert.equal(h.state.editorMode.value, 'source');
    assert.equal(h.state.content.value.body, '不可丢失的最新草稿');
    assert.match(h.state.editorLoadError.value, /草稿仍保留/);
    await h.state.save(false);
    assert.equal(getContent(f.db, c.id).content.body, '不可丢失的最新草稿');
  } finally {
    h.close();
    await f.close();
  }
});

test('源码代码包失效时保留模型并释放保存锁，不要求加载编辑器才能保存草稿', async () => {
  const f = await fixture();
  const c = saveContent(f.db, post());
  const h = await harness(f.db, c.id);
  try {
    h.state.content.value.body = '源码加载失败前的恢复副本';
    h.state.editorSwitching.value = true;
    h.hook.componentError = 'CodeEditor.vue';
    await assert.rejects(
      h.state.CodeEditor.__asyncLoader(),
      /dynamically imported module/,
    );
    assert.equal(h.state.editorSwitching.value, false);
    assert.match(h.state.editorLoadError.value, /重新加载页面/);
    await h.state.save(false);
    assert.equal(
      getContent(f.db, c.id).content.body,
      '源码加载失败前的恢复副本',
    );
  } finally {
    h.close();
    await f.close();
  }
});

test('必填项未完成时自动保存停下并持续提示未完成的字段，补全后自动恢复', async () => {
  const f = await fixture();
  const c = saveContent(f.db, post());
  const h = await harness(f.db, c.id);
  try {
    h.state.content.value.title = '';
    h.state.content.value.path = '';
    await h.settle();
    assert.equal(h.state.autosaveBlocked.value.join('、'), '标题、公开路径');
    await h.fire();
    assert.equal(h.sends(), 0);
    assert.equal(h.state.saving.value, false);
    // The paused state stays visible while the author keeps typing.
    h.state.content.value.body = '还没写完的正文';
    await h.settle();
    assert.equal(h.state.autosaveBlocked.value.join('、'), '标题、公开路径');
    assert.equal(h.state.message.value.includes('已保存'), false);
    h.state.content.value.title = '补全后的标题';
    await h.settle();
    assert.equal(h.state.autosaveBlocked.value.join('、'), '公开路径');
    h.state.content.value.path = '/completed';
    await h.settle();
    assert.equal(h.state.autosaveBlocked.value.length, 0);
    await h.fire();
    assert.equal(h.sends(), 1);
    assert.match(h.state.message.value, /已保存/);
    assert.equal(
      getContent(f.db, c.id).content.body,
      '还没写完的正文',
    );
    const view = await readFile(
      new URL('../src/views/Editor.vue', import.meta.url),
      'utf8',
    );
    assert.match(
      view,
      /v-if="autosaveBlocked\.length"[\s\S]{0,200}自动保存已暂停/,
      '暂停状态要在页面上持续可见',
    );
  } finally {
    h.close();
    await f.close();
  }
});

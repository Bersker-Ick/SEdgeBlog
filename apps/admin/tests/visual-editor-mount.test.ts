import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';

async function harness() {
  const path = new URL('../src/components/VisualEditor.vue', import.meta.url);
  const source = (await readFile(path, 'utf8')).match(
    /<script setup lang="ts">([\s\S]*?)<\/script>/,
  )![1];
  const require = createRequire(path);
  const props = vue.reactive({
    modelValue: '最初正文',
    format: 'markdown',
    disabled: false,
  });
  const exported: any = {},
    events: string[] = [];
  const scope = vue.effectScope();
  let mounted!: () => Promise<void>, unmount!: () => void;
  let resolve!: (adapter: any) => void;
  const created = new Promise((done) => {
    resolve = done;
  });
  let document = props.modelValue,
    disabled = false,
    destroyed = false;
  const adapter = {
    getDocument: () => ({ body: document, format: 'markdown' }),
    applyDocument: (value: { body: string }) => {
      document = value.body;
    },
    setDisabled: (value: boolean) => {
      disabled = value;
    },
    destroy: () => {
      destroyed = true;
    },
  };
  scope.run(() =>
    runInNewContext(
      ts.transpileModule(source + '\nexports.host = host;', {
        compilerOptions: {
          module: ts.ModuleKind.CommonJS,
          target: ts.ScriptTarget.ES2023,
        },
      }).outputText,
      {
        exports: exported,
        require: (name: string) =>
          name === 'vue'
            ? {
                ...vue,
                onMounted: (callback: any) => {
                  mounted = callback;
                },
                onBeforeUnmount: (callback: any) => {
                  unmount = callback;
                },
              }
            : name === '../editor/milkdown'
              ? { createVisualEditor: () => created }
              : require(name),
        defineProps: () => props,
        defineEmits: () => (event: string) => events.push(event),
        defineExpose: () => {},
      },
    ),
  );
  exported.host.value = {};
  const mounting = mounted();
  return {
    props,
    events,
    document: () => document,
    disabled: () => disabled,
    destroyed: () => destroyed,
    unmount,
    resolve: async () => {
      resolve(adapter);
      await mounting;
    },
    close: () => scope.stop(),
  };
}

test('可视化编辑器异步初始化期间恢复的正文和禁用状态在 ready 前同步', async () => {
  const h = await harness();
  try {
    h.props.modelValue = '恢复副本中的最新正文';
    h.props.disabled = true;
    await vue.nextTick();
    await h.resolve();
    assert.equal(h.document(), '恢复副本中的最新正文');
    assert.equal(h.disabled(), true);
    assert.deepEqual(h.events, ['ready']);
    h.props.modelValue = '之后选择的模板';
    h.props.disabled = false;
    await vue.nextTick();
    assert.equal(h.document(), '之后选择的模板');
    assert.equal(h.disabled(), false);
  } finally {
    h.close();
  }
});

test('可视化编辑器在初始化期间卸载时释放迟到实例且不触发 ready', async () => {
  const h = await harness();
  try {
    h.unmount();
    await h.resolve();
    assert.equal(h.destroyed(), true);
    assert.equal(h.events.length, 0);
  } finally {
    h.close();
  }
});

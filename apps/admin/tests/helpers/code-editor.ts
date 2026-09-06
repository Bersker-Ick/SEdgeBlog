import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';
import { EditorState } from '@codemirror/state';
const source = (
  await readFile(
    new URL('../../src/components/CodeEditor.vue', import.meta.url),
    'utf8',
  )
).match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
const code = ts.transpileModule(
  source +
    '\nObject.assign(exports,{host,mount,capture,insertAt,track,release,getView:()=>view});',
  {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2023,
    },
  },
).outputText;
const require = createRequire(
  new URL('../../src/components/CodeEditor.vue', import.meta.url),
);
export function codeEditorHarness(
  doc: string,
  selection: { anchor: number; head?: number },
  onChange?: (body: string) => void,
) {
  const props = vue.reactive({
      modelValue: doc,
      format: 'markdown',
      disabled: false,
    }),
    exports: any = {},
    scope = vue.effectScope();
  class View {
    static editable = { of: () => [] };
    static contentAttributes = { of: () => [] };
    static lineWrapping = [];
    static domEventHandlers = (handlers: unknown) => ({ handlers });
    static updateListener = { of: (update: unknown) => ({ update }) };
    static theme = () => [];
    state: EditorState;
    scrollDOM = { scrollTop: 0 };
    listener: (x: any) => void;
    constructor(options: any) {
      this.state = EditorState.create({ doc: options.doc, selection });
      this.listener = options.extensions.find((x: any) => x?.update).update;
    }
    dispatch(spec: any) {
      if (!spec.changes) return;
      const tx = this.state.update(spec);
      this.state = tx.state;
      this.listener({
        docChanged: tx.docChanged,
        changes: tx.changes,
        state: this.state,
      });
    }
    focus() {}
    destroy() {}
  }
  scope.run(() =>
    runInNewContext(code, {
      exports,
      require: (name: string) =>
        name === 'vue'
          ? { ...vue, onMounted: () => {}, onBeforeUnmount: () => {} }
          : name === 'codemirror'
            ? { EditorView: View, basicSetup: [] }
            : require(name),
      defineProps: () => props,
      defineEmits: () => (event: string, value: string) => {
        if (event === 'update:modelValue') {
          props.modelValue = value;
          onChange?.(value);
        }
      },
      defineExpose: () => {},
      crypto,
      queueMicrotask,
      console,
    }),
  );
  exports.host.value = {};
  exports.mount();
  return { ...exports, props, close: () => scope.stop() };
}

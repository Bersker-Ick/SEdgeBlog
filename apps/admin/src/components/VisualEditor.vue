<script setup lang="ts">
import {
  ref,
  computed,
  onMounted,
  onBeforeUnmount,
  watch,
  nextTick,
} from 'vue';
import katex from 'katex';
import {
  createVisualEditor,
  type VisualAdapter,
  type VisualSelection,
} from '../editor/milkdown';
import type { EditorAdapter, InsertionAnchor } from '../editor/adapter';
import type { EditorDocument } from '../../../../packages/contracts/src/editor.ts';
const props = defineProps<{
  modelValue: string;
  format: 'markdown' | 'html';
  disabled?: boolean;
}>();
const emit = defineEmits<{
  'update:modelValue': [value: string];
  upload: [files: File[], anchor: InsertionAnchor];
  composition: [active: boolean];
  source: [position?: number];
  ready: [];
  failed: [];
}>();
const host = ref<HTMLElement>(),
  toolbar = ref<HTMLElement>(),
  error = ref(''),
  loading = ref(true),
  slashOpen = ref(false),
  linkOpen = ref(false),
  linkUrl = ref(''),
  linkError = ref(''),
  formulaOpen = ref(false),
  formulaValue = ref(''),
  formulaBlock = ref(false),
  formulaPosition = ref<number | undefined>();
const selection = ref<VisualSelection>({
  block: 'paragraph',
  level: 0,
  codeLanguage: '',
  inTable: false,
  canMoveUp: false,
  canMoveDown: false,
});
let adapter: VisualAdapter | undefined,
  disposed = false;
const formulaPreview = computed(() =>
  katex.renderToString(formulaValue.value, {
    displayMode: formulaBlock.value,
    throwOnError: false,
    trust: false,
  }),
);
const blockValue = computed(() =>
  selection.value.block === 'heading'
    ? `h${selection.value.level}`
    : selection.value.block === 'code_block'
      ? 'code'
      : selection.value.block === 'blockquote'
        ? 'quote'
        : 'paragraph',
);
function command(name: string, value?: unknown) {
  if (slashOpen.value) {
    adapter?.clearSlash();
    slashOpen.value = false;
  }
  adapter?.command(name, value);
}
function block(event: Event) {
  const value = (event.target as HTMLSelectElement).value;
  if (value.startsWith('h')) command('heading', Number(value.slice(1)));
  else command(value);
}
function openLink() {
  linkOpen.value = true;
  linkUrl.value = '';
  linkError.value = '';
  nextTick(() =>
    toolbar.value?.querySelector<HTMLInputElement>('[data-link-url]')?.focus(),
  );
}
function applyLink() {
  let url: URL;
  try {
    url = new URL(linkUrl.value, location.origin);
  } catch {
    linkError.value = '请输入有效链接';
    return;
  }
  if (
    !['http:', 'https:', 'mailto:'].includes(url.protocol) ||
    url.username ||
    url.password
  ) {
    linkError.value = '请使用网页或邮件地址';
    return;
  }
  command('link', { href: linkUrl.value, title: null });
  linkOpen.value = false;
}
function openFormula(block: boolean, value = '', position?: number) {
  if (slashOpen.value) {
    adapter?.clearSlash();
    slashOpen.value = false;
  }
  formulaValue.value = value;
  formulaBlock.value = block;
  formulaPosition.value = position;
  formulaOpen.value = true;
  nextTick(() =>
    toolbar.value
      ?.querySelector<HTMLTextAreaElement>('[data-formula]')
      ?.focus(),
  );
}
function applyFormula() {
  if (!formulaValue.value.trim()) return;
  adapter?.formula(
    formulaValue.value,
    formulaBlock.value,
    formulaPosition.value,
  );
  formulaOpen.value = false;
}
const slashItems = [
  { label: '段落', name: 'paragraph' },
  { label: '二级标题', name: 'heading', value: 2 },
  { label: '无序列表', name: 'bullet' },
  { label: '有序列表', name: 'ordered' },
  { label: '任务列表', name: 'task' },
  { label: '引用', name: 'quote' },
  { label: '代码', name: 'code' },
  { label: '表格', name: 'table', value: { row: 3, col: 3 } },
];
function menuKey(event: KeyboardEvent) {
  const buttons = Array.from(
    (event.currentTarget as HTMLElement).querySelectorAll<HTMLButtonElement>(
      'button',
    ),
  );
  const current = buttons.indexOf(document.activeElement as HTMLButtonElement);
  if (event.key === 'Escape') {
    slashOpen.value = false;
    adapter?.focus();
    event.preventDefault();
  }
  if (['ArrowDown', 'ArrowUp'].includes(event.key)) {
    event.preventDefault();
    buttons[
      (current + (event.key === 'ArrowDown' ? 1 : buttons.length - 1)) %
        buttons.length
    ]?.focus();
  }
}
onMounted(async () => {
  if (!host.value) return;
  try {
    const result = await createVisualEditor(host.value, {
      body: props.modelValue,
      disabled: props.disabled,
      onChange: (value) => {
        error.value = '';
        emit('update:modelValue', value);
      },
      onError: (message) => {
        error.value = message;
      },
      onComposition: (active) => emit('composition', active),
      onUpload: (files, anchor) => emit('upload', files, anchor),
      onSource: (position) => emit('source', position),
      onSelection: (value) => (selection.value = value),
      onFormula: (value, block, position) =>
        openFormula(block, value, position),
      onSlash: () => {
        slashOpen.value = true;
        nextTick(() =>
          toolbar.value
            ?.querySelector<HTMLButtonElement>('[role=menu] button')
            ?.focus(),
        );
      },
    });
    if (disposed) {
      result.destroy();
      return;
    }
    adapter = result;
    // Mounting Milkdown is asynchronous. Recovery/template changes and access
    // changes received before it resolves must apply before the editor is ready.
    adapter.applyDocument({ body: props.modelValue, format: 'markdown' });
    adapter.setDisabled(!!props.disabled);
    emit('ready');
  } catch (cause) {
    adapter?.destroy();
    adapter = undefined;
    error.value =
      cause instanceof Error
        ? cause.message
        : '可视化编辑未能加载，请使用源码继续';
    emit('failed');
  } finally {
    loading.value = false;
  }
});
watch(
  () => props.modelValue,
  (value) => {
    if (adapter && adapter.getDocument().body !== value)
      adapter.applyDocument({ body: value, format: 'markdown' });
  },
);
watch(
  () => props.disabled,
  (value) => adapter?.setDisabled(!!value),
);
onBeforeUnmount(() => {
  disposed = true;
  adapter?.destroy();
});
const exposed: EditorAdapter = {
  getDocument: () =>
    adapter?.getDocument() || { body: props.modelValue, format: props.format },
  applyDocument: (doc) => adapter?.applyDocument(doc),
  focus: (position) => adapter?.focus(position),
  captureInsertion: (position) =>
    adapter?.capture(position) || {
      from: 0,
      to: 0,
      valid: false,
      mode: 'visual',
    },
  capture: (position) =>
    adapter?.capture(position) || {
      from: 0,
      to: 0,
      valid: false,
      mode: 'visual',
    },
  track: (anchor) => adapter?.track(anchor) || anchor,
  insertUploadedAsset: (anchor, text) =>
    adapter?.insertAt(anchor, text) || false,
  insertAt: (anchor, text) => adapter?.insertAt(anchor, text) || false,
  cancelInsertion: (anchor) => adapter?.release(anchor),
  release: (anchor) => adapter?.release(anchor),
  onChange: (listener) => adapter?.onChange(listener) || (() => {}),
  destroy: () => adapter?.destroy(),
  insert: (text) => adapter?.insert(text),
  exportInsertion: (anchor) => adapter?.exportInsertion(anchor),
  importInsertion: (anchor) => adapter?.importInsertion(anchor),
};
defineExpose(exposed);
</script>
<template>
  <div class="visual-editor">
    <div ref="toolbar" class="visual-toolbar">
      <fieldset :disabled="disabled || loading">
        <legend class="sr-only">正文格式工具</legend>
        <div class="format-tools" role="toolbar" aria-label="正文格式">
          <label class="sr-only" for="visual-block-type">段落样式</label
          ><select id="visual-block-type" :value="blockValue" @change="block">
            <option value="paragraph">段落</option>
            <option v-for="level in 6" :key="level" :value="`h${level}`">
              {{ level }} 级标题
            </option>
            <option value="quote">引用</option>
            <option value="code">代码</option></select
          ><button type="button" @mousedown.prevent @click="command('bold')">
            <strong>粗体</strong></button
          ><button type="button" @mousedown.prevent @click="command('italic')">
            <em>斜体</em></button
          ><button type="button" @mousedown.prevent @click="command('strike')">
            <s>删除线</s></button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('inlineCode')"
          >
            行内代码</button
          ><button type="button" @mousedown.prevent @click="openLink">
            链接</button
          ><button type="button" @mousedown.prevent @click="command('bullet')">
            无序列表</button
          ><button type="button" @mousedown.prevent @click="command('ordered')">
            有序列表</button
          ><button type="button" @mousedown.prevent @click="command('task')">
            任务列表</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('table', { row: 3, col: 3 })"
          >
            表格</button
          ><button type="button" @mousedown.prevent @click="openFormula(false)">
            行内公式</button
          ><button type="button" @mousedown.prevent @click="openFormula(true)">
            块公式</button
          ><button type="button" @mousedown.prevent @click="command('undo')">
            撤销</button
          ><button type="button" @mousedown.prevent @click="command('redo')">
            重做
          </button>
        </div>
        <div class="block-tools">
          <button
            type="button"
            :disabled="!selection.canMoveUp"
            title="Alt + Shift + ↑"
            @mousedown.prevent
            @click="adapter?.moveBlock(-1)"
          >
            上移段落</button
          ><button
            type="button"
            :disabled="!selection.canMoveDown"
            title="Alt + Shift + ↓"
            @mousedown.prevent
            @click="adapter?.moveBlock(1)"
          >
            下移段落</button
          ><span class="muted">段首输入 / 可插入内容</span
          ><label v-if="selection.block === 'code_block'"
            >代码语言<input
              :value="selection.codeLanguage"
              aria-label="代码语言"
              placeholder="例如 javascript"
              @change="
                command(
                  'codeLanguage',
                  ($event.target as HTMLInputElement).value,
                )
              "
          /></label>
        </div>
        <div
          v-if="selection.inTable"
          class="table-tools"
          role="toolbar"
          aria-label="表格操作"
        >
          <button type="button" @mousedown.prevent @click="command('addRow')">
            添加行</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('addColumn')"
          >
            添加列</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('deleteCells')"
          >
            删除所选行列</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('align', 'left')"
          >
            左对齐</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('align', 'center')"
          >
            居中</button
          ><button
            type="button"
            @mousedown.prevent
            @click="command('align', 'right')"
          >
            右对齐
          </button>
        </div>
        <div
          v-if="slashOpen"
          class="slash-menu"
          role="menu"
          aria-label="插入内容"
          @keydown="menuKey"
        >
          <button
            v-for="item in slashItems"
            :key="item.name"
            type="button"
            role="menuitem"
            @click="command(item.name, item.value)"
          >
            {{ item.label }}</button
          ><button type="button" role="menuitem" @click="openFormula(true)">
            公式</button
          ><button
            type="button"
            role="menuitem"
            @click="
              slashOpen = false;
              adapter?.focus();
            "
          >
            关闭菜单
          </button>
        </div>
        <div v-if="linkOpen" class="inline-tool">
          <label
            >链接地址<input
              v-model="linkUrl"
              data-link-url
              placeholder="https://…"
              @keydown.enter.prevent="applyLink" /></label
          ><button type="button" @click="applyLink">应用链接</button
          ><button
            type="button"
            @click="
              linkOpen = false;
              adapter?.focus();
            "
          >
            取消
          </button>
          <p v-if="linkError" role="alert">{{ linkError }}</p>
        </div>
        <div v-if="formulaOpen" class="formula-tool">
          <label
            >{{ formulaBlock ? '块公式' : '行内公式'
            }}<textarea
              v-model="formulaValue"
              data-formula
              rows="3"
              placeholder="例如 \frac{a}{b}"
            />
          </label>
          <div class="formula-preview" v-html="formulaPreview" />
          <div class="actions">
            <button type="button" @click="applyFormula">应用公式</button
            ><button
              type="button"
              @click="
                formulaOpen = false;
                adapter?.focus();
              "
            >
              取消
            </button>
          </div>
        </div>
      </fieldset>
    </div>
    <p v-if="loading" role="status">正在打开编辑器…</p>
    <div v-if="error" class="notice" role="alert">
      {{ error }}
      <button type="button" @click="emit('source')">打开源码</button>
    </div>
    <div ref="host" class="visual-document" />
  </div>
</template>
<style scoped>
.visual-editor {
  min-width: 0;
}
.visual-toolbar {
  padding: 0.65rem 0.75rem;
  border-bottom: 1px solid var(--line, #dce2dc);
  background: var(--surface, #fff);
}
fieldset {
  padding: 0;
  margin: 0;
  border: 0;
  min-width: 0;
}
.format-tools,
.block-tools,
.table-tools {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.35rem;
}
.format-tools button,
.format-tools select,
.block-tools button,
.table-tools button {
  min-height: 38px;
  padding: 0.35rem 0.6rem;
  font-size: 0.83rem;
}
.block-tools {
  margin-top: 0.45rem;
}
.block-tools .muted {
  font-size: 0.78rem;
}
.block-tools label {
  display: flex;
  align-items: center;
  gap: 0.4rem;
  margin-left: auto;
  font-size: 0.85rem;
}
.block-tools input {
  width: 140px;
}
.table-tools {
  margin-top: 0.5rem;
}
.inline-tool {
  display: flex;
  align-items: end;
  gap: 0.5rem;
  flex-wrap: wrap;
  padding: 0.75rem 0;
}
.inline-tool label {
  flex: 1;
  display: grid;
  gap: 0.3rem;
}
.formula-tool {
  display: grid;
  gap: 0.6rem;
  padding: 0.8rem 0;
}
.formula-tool label {
  display: grid;
  gap: 0.3rem;
}
.formula-preview {
  overflow: auto;
}
.slash-menu {
  display: flex;
  flex-wrap: wrap;
  gap: 0.4rem;
  padding: 0.75rem 0;
}
.visual-document {
  min-height: 520px;
  overflow: auto;
}
.visual-document :deep(.ProseMirror) {
  padding: 1.3rem 1.5rem 1.3rem 2.5rem;
  outline: none;
  min-height: 520px;
  line-height: 1.8;
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}
.visual-document :deep(.ProseMirror:focus-visible) {
  outline: 2px solid var(--accent, #286044);
  outline-offset: -2px;
}
.visual-document :deep(p) {
  margin: 0.6rem 0;
}
.visual-document :deep(h1),
.visual-document :deep(h2),
.visual-document :deep(h3) {
  line-height: 1.4;
  margin: 1.25rem 0 0.7rem;
}
.visual-document :deep(blockquote) {
  border-left: 3px solid var(--line, #dce2dc);
  margin: 1rem 0;
  padding-left: 1rem;
  color: var(--muted, #59675d);
}
.visual-document :deep(pre) {
  white-space: pre;
  overflow: auto;
  background: var(--surface-soft, #f3f5f1);
  padding: 0.9rem;
  border-radius: 4px;
  line-height: 1.6;
  font-family: ui-monospace, SFMono-Regular, monospace;
}
.visual-document :deep(code) {
  font-family: ui-monospace, SFMono-Regular, monospace;
  background: var(--surface-soft, #f3f5f1);
}
.visual-document :deep(img) {
  max-width: 100%;
  height: auto;
}
.visual-document :deep(table) {
  border-collapse: collapse;
  width: 100%;
  table-layout: fixed;
}
.visual-document :deep(td),
.visual-document :deep(th) {
  border: 1px solid var(--line, #ccd5cc);
  padding: 0.4rem;
  min-width: 70px;
  vertical-align: top;
}
.visual-document :deep(.selectedCell) {
  background: var(--accent-soft, #e9f0e8);
}
.visual-document :deep(.visual-source-block) {
  border-block: 1px solid var(--line, #dce2dc);
  padding: 0.8rem 0;
  margin: 1rem 0;
  white-space: normal;
}
.visual-document :deep(.visual-source-block pre) {
  font-size: 0.82rem;
  max-height: 220px;
  margin: 0.4rem 0;
}
.visual-document :deep(.visual-source-block strong) {
  font-size: 0.82rem;
  color: var(--muted, #59675d);
}
.visual-document :deep(.visual-media-preview video),
.visual-document :deep(.visual-media-preview audio) {
  display: block;
  max-width: 100%;
  max-height: 420px;
  margin-block: 12px;
}
.visual-document :deep(.visual-math-inline),
.visual-document :deep(.visual-math-block) {
  cursor: pointer;
}
.visual-document :deep(.visual-math-block) {
  overflow: auto;
  padding: 1rem 0;
}
.visual-document :deep(.visual-block-handle) {
  position: absolute;
  margin-left: -2rem;
  margin-top: 0.55rem;
  width: 24px;
  min-height: 32px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--muted, #59675d);
  cursor: grab;
}
.visual-document :deep(.ProseMirror-selectednode) {
  outline: 2px solid var(--accent, #286044);
  outline-offset: 2px;
}
.visual-document :deep(li[data-item-type='task']) {
  display: flex;
  gap: 0.5rem;
  list-style: none;
}
.visual-document :deep(li[data-item-type='task'] > input) {
  flex: none;
  margin-top: 0.8rem;
  width: 18px;
  height: 18px;
}
.visual-document :deep(li[data-item-type='task'] > div) {
  flex: 1;
  min-width: 0;
}
.visual-document :deep(li[data-item-type='task'][data-checked='true'] > div) {
  text-decoration: line-through;
  color: var(--muted, #59675d);
}
@media (max-width: 700px) {
  .format-tools button,
  .format-tools select,
  .block-tools button,
  .table-tools button {
    min-height: 44px;
  }
  .visual-document :deep(.ProseMirror) {
    padding: 1rem 1rem 1rem 2rem;
  }
  .visual-toolbar {
    padding: 0.5rem;
  }
  .visual-document :deep(.visual-block-handle) {
    margin-left: -1.7rem;
  }
  .block-tools .muted {
    display: none;
  }
}
</style>

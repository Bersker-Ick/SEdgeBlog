<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount, watch } from 'vue';
import { EditorView, basicSetup } from 'codemirror';
import { Compartment, EditorState } from '@codemirror/state';
import { markdown } from '@codemirror/lang-markdown';
import { html } from '@codemirror/lang-html';
const props = defineProps<{
  modelValue: string;
  format: 'markdown' | 'html';
  disabled?: boolean;
}>();
const emit = defineEmits<{ 'update:modelValue': [value: string] }>();
const host = ref<HTMLElement>();
let view: EditorView | undefined;
const language = new Compartment(),
  editing = new Compartment(),
  attributes = new Compartment();
const editExtensions = () => [
  EditorView.editable.of(!props.disabled),
  EditorState.readOnly.of(!!props.disabled),
];
const contentAttributes = () =>
  EditorView.contentAttributes.of({
    'aria-label': props.format === 'html' ? 'HTML 正文' : 'Markdown 正文',
    spellcheck: 'false',
  });
function mount() {
  const selection = view?.state.selection.main;
  const scrollTop = view?.scrollDOM.scrollTop || 0;
  view?.destroy();
  if (!host.value) return;
  view = new EditorView({
    doc: props.modelValue,
    selection: selection
      ? {
          anchor: Math.min(selection.anchor, props.modelValue.length),
          head: Math.min(selection.head, props.modelValue.length),
        }
      : undefined,
    parent: host.value,
    extensions: [
      basicSetup,
      language.of(props.format === 'markdown' ? markdown() : html()),
      EditorView.lineWrapping,
      editing.of(editExtensions()),
      attributes.of(contentAttributes()),
      EditorView.updateListener.of((update) => {
        if (update.docChanged)
          emit('update:modelValue', update.state.doc.toString());
      }),
      EditorView.theme({
        '&': { fontSize: '15px', height: '100%' },
        '.cm-content': {
          fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
          padding: '18px 0',
        },
        '.cm-line': { padding: '0 16px' },
        '.cm-gutters': {
          backgroundColor: '#f5f6f3',
          border: 'none',
          color: '#69736b',
        },
        '.cm-scroller': { overflow: 'auto', minHeight: '520px' },
      }),
    ],
  });
  view.scrollDOM.scrollTop = scrollTop;
}
watch(
  () => props.modelValue,
  (value) => {
    if (view && view.state.doc.toString() !== value)
      view.dispatch({
        changes: { from: 0, to: view.state.doc.length, insert: value },
      });
  },
);
watch(
  () => props.format,
  () =>
    view?.dispatch({
      effects: [
        language.reconfigure(props.format === 'markdown' ? markdown() : html()),
        attributes.reconfigure(contentAttributes()),
      ],
    }),
);
watch(
  () => props.disabled,
  () => view?.dispatch({ effects: editing.reconfigure(editExtensions()) }),
);
function insert(text: string) {
  if (!view || props.disabled) return;
  const selection = view.state.selection.main;
  view.dispatch({
    changes: { from: selection.from, to: selection.to, insert: text },
    selection: { anchor: selection.from + text.length },
  });
  view.focus();
}
defineExpose({ insert });
onMounted(mount);
onBeforeUnmount(() => view?.destroy());
</script>
<template><div ref="host" class="code-editor" /></template>

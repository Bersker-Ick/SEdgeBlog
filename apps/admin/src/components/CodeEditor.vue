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
export interface InsertionAnchor {
  from: number;
  to: number;
}
const emit = defineEmits<{
  'update:modelValue': [value: string];
  upload: [files: File[], anchor: InsertionAnchor];
}>();
const anchors = new Set<InsertionAnchor>();
function capture(position?: number): InsertionAnchor {
  const selection = view?.state.selection.main;
  const anchor = {
    from: position ?? selection?.from ?? 0,
    to: position ?? selection?.from ?? 0,
  };
  anchors.add(anchor);
  return anchor;
}
function track(anchor: InsertionAnchor) {
  anchors.add(anchor);
  return anchor;
}
function insertAt(anchor: InsertionAnchor, text: string) {
  if (!view || props.disabled) return false;
  const from = Math.min(anchor.from, view.state.doc.length),
    to = Math.min(Math.max(from, anchor.to), view.state.doc.length);
  anchors.delete(anchor);
  view.dispatch({
    changes: { from, to, insert: text },
    selection: { anchor: from + text.length },
  });
  view.focus();
  return true;
}
function files(event: ClipboardEvent | DragEvent) {
  return [
    ...(event instanceof ClipboardEvent
      ? event.clipboardData?.files || []
      : event.dataTransfer?.files || []),
  ].filter((file) => file.type.startsWith('image/'));
}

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
      EditorView.domEventHandlers({
        paste(event) {
          const selected = files(event);
          if (!selected.length || props.disabled) return false;
          event.preventDefault();
          emit('upload', selected, capture());
          return true;
        },
        drop(event, editor) {
          const selected = files(event);
          if (!selected.length || props.disabled) return false;
          event.preventDefault();
          const position = editor.posAtCoords({
            x: event.clientX,
            y: event.clientY,
          });
          emit('upload', selected, capture(position ?? undefined));
          return true;
        },
        dragover(event) {
          if (event.dataTransfer?.types.includes('Files') && !props.disabled) {
            event.preventDefault();
            return true;
          }
          return false;
        },
      }),
      language.of(props.format === 'markdown' ? markdown() : html()),
      EditorView.lineWrapping,
      editing.of(editExtensions()),
      attributes.of(contentAttributes()),
      EditorView.updateListener.of((update) => {
        if (update.docChanged) {
          for (const anchor of anchors) {
            anchor.from = update.changes.mapPos(anchor.from, 1);
            anchor.to = update.changes.mapPos(anchor.to, 1);
          }
          emit('update:modelValue', update.state.doc.toString());
        }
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
function release(anchor: InsertionAnchor) {
  anchors.delete(anchor);
}
defineExpose({ insert, capture, track, insertAt, release });
onMounted(mount);
onBeforeUnmount(() => view?.destroy());
</script>
<template><div ref="host" class="code-editor" /></template>

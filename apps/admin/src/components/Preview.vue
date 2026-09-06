<script setup lang="ts">
import { ref, computed, watch, onBeforeUnmount } from 'vue';
import { api, session } from '../api';
import { preparePreviewMedia, type PreparedPreview } from '../preview-media';
import ErrorMessage from './ErrorMessage.vue';
import katexCss from 'katex/dist/katex.min.css?inline';
const props = defineProps<{
  body: string;
  format: 'markdown' | 'html';
  title?: string;
}>();
const html = ref(''),
  warnings = ref<string[]>([]),
  busy = ref(false),
  error = ref<unknown>(null);
let timer: ReturnType<typeof setTimeout>,
  controller: AbortController | undefined,
  sequence = 0;
let prepared: PreparedPreview | undefined;
function escape(value: string) {
  return value.replace(
    /[&<>"']/g,
    (c) =>
      ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[
        c
      ]!,
  );
}
const document = computed(
  () =>
    `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src https: http: data:; media-src https: http:; style-src 'unsafe-inline'; font-src https: http: data:;"><base target="_blank"><style>${katexCss}\n:root{color-scheme:light}body{margin:0;padding:28px;color:#253229;background:#fff;font:16px/1.85 system-ui,sans-serif;overflow-wrap:anywhere}h1,h2,h3{line-height:1.4;font-family:serif}h1{font-size:27px;margin:0 0 30px}h2{font-size:23px;margin-top:36px}img,video{max-width:100%;height:auto}pre{overflow:auto;padding:16px;background:#f3f5f2}code{font-family:ui-monospace,monospace;font-size:.88em}blockquote{margin:20px 0;padding-left:20px;border-left:3px solid #236957;color:#536158}a{color:#236957}table{border-collapse:collapse;display:block;max-width:100%;overflow:auto}td,th{border:1px solid #dce1db;padding:8px 12px}.katex-display{overflow:auto;padding:8px 0}iframe{max-width:100%}</style></head><body>${props.title ? `<h1>${escape(props.title)}</h1>` : ''}${html.value}</body></html>`,
);
async function render() {
  const current = ++sequence;
  controller?.abort();
  controller = new AbortController();
  const signal = controller.signal;
  busy.value = true;
  error.value = null;
  try {
    const result = await api<{
      html: string;
      warnings: string[];
      siteUrl?: string;
    }>('/admin/preview', {
      method: 'POST',
      body: JSON.stringify({ body: props.body, format: props.format }),
      signal,
    });
    if (current !== sequence) return;
    const next = await preparePreviewMedia(result.html, {
      signal,
      siteUrl: result.siteUrl,
    });
    if (current !== sequence) {
      next.dispose();
      return;
    }
    prepared?.dispose();
    prepared = next;
    html.value = next.html;
    warnings.value = result.warnings;
  } catch (e) {
    if (
      current === sequence &&
      !(e instanceof DOMException && e.name === 'AbortError')
    )
      error.value = e;
  } finally {
    if (current === sequence) busy.value = false;
  }
}
watch(
  () => [props.body, props.format],
  () => {
    clearTimeout(timer);
    timer = setTimeout(render, 400);
  },
  { immediate: true },
);
watch(
  () => session.value?.accountId || session.value?.username,
  () => {
    sequence++;
    controller?.abort();
    clearTimeout(timer);
    prepared?.dispose();
    prepared = undefined;
    html.value = '';
    warnings.value = [];
    if (session.value) timer = setTimeout(render, 400);
  },
);
onBeforeUnmount(() => {
  clearTimeout(timer);
  controller?.abort();
  prepared?.dispose();
});
</script>
<template>
  <div class="preview-panel">
    <div class="panel-heading">
      <span>预览</span
      ><span class="muted" role="status">{{ busy ? '正在更新…' : '' }}</span>
    </div>
    <ErrorMessage :error="error" /><button v-if="error" @click="render">
      重新预览
    </button>
    <details v-if="warnings.length" class="preview-warnings">
      <summary>有 {{ warnings.length }} 项正文格式需要留意</summary>
      <ul>
        <li v-for="warning in warnings" :key="warning">{{ warning }}</li>
      </ul>
    </details>
    <iframe
      title="正文预览"
      :srcdoc="document"
      sandbox="allow-popups allow-popups-to-escape-sandbox"
      referrerpolicy="no-referrer"
    />
  </div>
</template>

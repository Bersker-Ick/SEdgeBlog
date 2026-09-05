<script setup lang="ts">
import { ref, onMounted } from 'vue';
import { api, sizeText } from '../api';
import ErrorMessage from './ErrorMessage.vue';
export interface MediaItem {
  id: string;
  url: string;
  originalUrl: string;
  name: string;
  mime: string;
  size: number;
  createdAt: string;
}
defineProps<{ selectable?: boolean }>();
const emit = defineEmits<{ select: [item: MediaItem] }>();
const items = ref<MediaItem[]>([]),
  busy = ref(false),
  error = ref<unknown>(null),
  status = ref('');
async function load() {
  busy.value = true;
  error.value = null;
  try {
    items.value = await api('/admin/media');
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function upload(event: Event) {
  const input = event.target as HTMLInputElement;
  const file = input.files?.[0];
  if (!file) return;
  const form = new FormData();
  form.set('file', file);
  busy.value = true;
  error.value = null;
  status.value = '';
  try {
    const result = await api<MediaItem>('/admin/media', {
      method: 'POST',
      body: form,
    });
    items.value.unshift(result);
    status.value = `已上传 ${result.name}`;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
    input.value = '';
  }
}
async function copy(item: MediaItem) {
  try {
    await navigator.clipboard.writeText(item.url);
    status.value = '图片地址已复制';
  } catch {
    status.value = '无法自动复制，请展开地址后手动复制。';
  }
}
onMounted(load);
</script>
<template>
  <div>
    <div class="toolbar">
      <label class="upload-control"
        >上传图片<input
          type="file"
          accept="image/jpeg,image/png,image/webp,image/gif"
          :disabled="busy"
          @change="upload" /></label
      ><button @click="load" :disabled="busy">刷新</button
      ><span role="status" class="muted">{{
        busy ? '正在处理…' : status
      }}</span>
    </div>
    <ErrorMessage :error="error" />
    <p v-if="!busy && !error && !items.length" class="empty">
      还没有上传的图片。支持 15 MB 以内的 PNG、JPEG、GIF、WebP 图片。
    </p>
    <ul class="media-grid">
      <li v-for="item in items" :key="item.id">
        <a :href="item.url" target="_blank" rel="noopener noreferrer"
          ><img
            :src="item.url"
            :alt="item.name"
            loading="lazy"
            referrerpolicy="no-referrer" /></a
        ><strong>{{ item.name }}</strong
        ><small>{{ sizeText(item.size) }}</small>
        <div class="actions">
          <button v-if="selectable" @click="emit('select', item)">
            插入正文</button
          ><button @click="copy(item)">复制地址</button>
        </div>
        <details>
          <summary>文件地址</summary>
          <a :href="item.url" target="_blank" rel="noopener noreferrer">{{
            item.url
          }}</a>
        </details>
      </li>
    </ul>
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue';
import { api, send, dateText, ApiFailure } from '../api';
import ErrorMessage from './ErrorMessage.vue';

interface PushItem {
  engine: string;
  state: string;
  attempts: number;
  statusCode: number;
  submitted: number;
  message: string;
  truncated: boolean;
  urlCount: number;
  updatedAt: string;
}
const props = defineProps<{ releaseId: string }>();
const items = ref<PushItem[] | null>(null),
  loading = ref(false),
  busy = ref<string | null>(null),
  error = ref<unknown>(null),
  message = ref('');
const NAMES: Record<string, string> = {
  baidu: '百度',
  indexnow: '必应 / IndexNow',
  google: 'Google',
};
const STATES: Record<string, string> = {
  queued: '等待推送',
  sending: '正在推送',
  succeeded: '已推送',
  failed: '失败',
  skipped: '已跳过',
};
async function load() {
  loading.value = true;
  error.value = null;
  try {
    items.value = await api<PushItem[]>(
      `/admin/releases/${props.releaseId}/search-push`,
    );
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
function opened(event: Event) {
  const target = event.target as HTMLDetailsElement;
  if (target.open && items.value === null && !loading.value) void load();
}
async function retry(engine: string) {
  busy.value = engine;
  error.value = null;
  message.value = '';
  try {
    items.value = await send<PushItem[]>(
      `/admin/releases/${props.releaseId}/search-push/retry`,
      'POST',
      { engine },
    );
    message.value = '已重新排队，稍后刷新查看结果。';
  } catch (e) {
    error.value =
      e instanceof ApiFailure ? e : new Error('重试请求没有成功，请稍后再试。');
  } finally {
    busy.value = null;
  }
}
</script>

<template>
  <details class="release-search-push" @toggle="opened">
    <summary>搜索推送</summary>
    <ErrorMessage :error="error" />
    <p v-if="message" class="notice" role="status">{{ message }}</p>
    <p v-if="loading" class="muted" role="status">正在读取推送结果…</p>
    <p v-else-if="items && !items.length" class="muted">
      这次发布没有推送记录：可能推送已关闭，或本次没有新增与变更的地址。
    </p>
    <ul v-else-if="items">
      <li v-for="item in items" :key="item.engine">
        <p>
          <strong>{{ NAMES[item.engine] || item.engine }}</strong>
          · {{ STATES[item.state] || item.state }}
          <span v-if="item.state === 'succeeded'">
            · 提交 {{ item.submitted }}/{{ item.urlCount }} 条</span
          >
          <span v-else-if="item.urlCount"> · 共 {{ item.urlCount }} 条</span>
          <span v-if="item.statusCode"> · HTTP {{ item.statusCode }}</span>
        </p>
        <p class="muted">
          {{ item.message || '暂无说明' }}
          <template v-if="item.attempts">
            · 尝试 {{ item.attempts }} 次</template
          >
          <template v-if="item.updatedAt">
            · {{ dateText(item.updatedAt) }}</template
          >
        </p>
        <p v-if="item.truncated" class="muted">
          本次变更超过单次上限，只推送了最新的一批。
        </p>
        <button
          v-if="['failed', 'skipped'].includes(item.state)"
          type="button"
          :disabled="busy !== null"
          @click="retry(item.engine)"
        >
          {{ busy === item.engine ? '正在排队…' : '重试' }}
        </button>
      </li>
    </ul>
  </details>
</template>

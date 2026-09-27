<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, onBeforeUnmount } from 'vue';
import type { ThemeState } from '../../../../packages/contracts/src/themes';
import { api, send, dateText, session, ApiFailure } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import { publicationPermissions } from '../publication-permissions';
import type { PublicationReceipt } from '../publication-queue';
import { bindPublicationQueue } from '../publication-bindings';
import PublishReason from '../components/PublishReason.vue';
import ReleaseRow from '../components/ReleaseRow.vue';
import { needsAttention, type ReleaseItem } from '../release-status';

const permissions = computed(() => publicationPermissions(session.value?.role));
const publishReason = ref('');
const capacities = ref<Record<string, { blocked: boolean; pending: boolean }>>(
  {},
);
interface ReleasePage {
  items: ReleaseItem[];
  nextCursor: number | null;
  hasMore: boolean;
}
const themeNames = ref<Record<string, string>>({});
const items = ref<ReleaseItem[]>([]),
  loading = ref(false),
  busy = ref<string | null>(null),
  error = ref<unknown>(null),
  message = ref('');
const nextCursor = ref<number | null>(null),
  older = ref<ReleaseItem[]>([]),
  attentionOnly = ref(false);
// At most one list request is in flight, and a slow response can never overwrite
// a newer one: every load carries a sequence number and the newest one wins.
let inFlight: AbortController | null = null,
  loadSequence = 0;
let timer: ReturnType<typeof setTimeout> | undefined;
const publications = bindPublicationQueue({
  storage: localStorage,
  send,
  api,
  session,
  ApiFailure,
  newOperationId: () => crypto.randomUUID(),
});
const owner = () => session.value?.accountId || session.value?.username || '';

async function load(silent = false) {
  if (inFlight) return;
  const controller = new AbortController();
  inFlight = controller;
  const sequence = ++loadSequence;
  if (!silent) loading.value = true;
  try {
    const page = await api<ReleasePage>(
      `/admin/releases?limit=25${attentionOnly.value ? '&attention=1' : ''}`,
      { signal: controller.signal },
    );
    if (sequence !== loadSequence) return;
    items.value = page.items;
    nextCursor.value = page.nextCursor;
    if (!silent) error.value = null;
  } catch (e) {
    if (e instanceof DOMException && e.name === 'AbortError') return;
    if (sequence !== loadSequence) return;
    error.value = e;
  } finally {
    if (inFlight === controller) inFlight = null;
    if (sequence === loadSequence) loading.value = false;
  }
}
async function loadOlder() {
  if (nextCursor.value === null) return;
  loading.value = true;
  try {
    const page = await api<ReleasePage>(
      `/admin/releases?limit=25&before=${nextCursor.value}`,
    );
    older.value = [...older.value, ...page.items];
    nextCursor.value = page.nextCursor;
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function toggleAttention() {
  attentionOnly.value = !attentionOnly.value;
  older.value = [];
  await load();
}
async function action(item: ReleaseItem, kind: 'retry' | 'rollback') {
  if (!permissions.value.override || busy.value) return;
  if (
    kind === 'rollback' &&
    !(await confirmAction(
      '恢复这次发布的文章版本？系统会创建新的发布任务，当前外观、草稿、设置与互动仍会保留。',
    ))
  )
    return;
  busy.value = item.id;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/releases/${item.id}/${kind}`, 'POST', {
      reason: publishReason.value.trim(),
    });
    publishReason.value = '';
    message.value =
      kind === 'rollback'
        ? '恢复已加入发布队列。'
        : '已请求继续处理，请查看更新后的发布状态。';
    await load(true);
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = null;
  }
}
const pending = ref(publications.pending()),
  pendingBusy = ref<string | null>(null);
// An unknown publish result is resolved by re-reading the original receipt.
// It never resends the publish request, so no duplicate release is created.
async function resolvePending(operationId: string) {
  pendingBusy.value = operationId;
  error.value = null;
  try {
    const receipt: PublicationReceipt | null =
      await publications.readReceipt(operationId);
    if (receipt) {
      publications.forget(operationId);
      pending.value = publications.pending();
      message.value = `操作 ${operationId} 已有结果：第 ${receipt.generation} 次发布。`;
      await load(true);
    } else
      message.value =
        '服务器没有这次发布的回执，说明它没有提交成功。请先查看发布记录，确认后再决定是否重新发布。';
  } catch (e) {
    error.value = e;
  } finally {
    pendingBusy.value = null;
  }
}
onMounted(() => {
  void load();
  pending.value = publications.pending();
  if (permissions.value.manageSite)
    void api<ThemeState>('/admin/themes')
      .then((state) => {
        themeNames.value = Object.fromEntries(
          state.themes.map((theme) => [
            theme.packageDigest,
            theme.manifest.name,
          ]),
        );
      })
      .catch(() => {});
  // The next poll is scheduled only after the current one settles, so a slow
  // response can never stack up behind itself.
  const poll = async () => {
    if (!document.hidden && !busy.value && session.value) await load(true);
    timer = setTimeout(poll, 5000);
  };
  timer = setTimeout(poll, 5000);
});
onBeforeUnmount(() => {
  clearTimeout(timer);
  inFlight?.abort();
  inFlight = null;
});
</script>
<template>
  <header class="page-header">
    <h1>发布记录</h1>
    <button @click="load()" :disabled="loading">
      {{ loading ? '正在刷新…' : '刷新状态' }}
    </button>
    <button @click="toggleAttention" :aria-pressed="attentionOnly">
      {{ attentionOnly ? '显示全部发布' : '只看待处理' }}
    </button>
  </header>
  <ErrorMessage :error="error" />
  <section v-if="pending.length" class="form-section">
    <h2>待核对的发布操作</h2>
    <p class="muted">
      这些操作的结果尚未确认。核对只会重新读取原操作的回执，不会重新发布。
    </p>
    <ul>
      <li v-for="item in pending" :key="item.operationId">
        <code>{{ item.operationId }}</code> · {{ item.context }} ·
        {{ dateText(item.createdAt) }}
        <button
          @click="resolvePending(item.operationId)"
          :disabled="pendingBusy === item.operationId"
        >
          {{ pendingBusy === item.operationId ? '正在核对…' : '核对这次发布' }}
        </button>
      </li>
    </ul>
  </section>
  <PublishReason
    v-if="permissions.override"
    v-model="publishReason"
    :disabled="busy !== null"
    :required="
      error instanceof ApiFailure && error.code === 'OVERRIDE_REASON_REQUIRED'
    "
  />
  <p v-if="message" class="notice" role="status">{{ message }}</p>
  <p v-if="loading && !items.length" class="empty" role="status">
    正在读取发布记录…
  </p>
  <div v-else-if="!error && !items.length" class="empty">
    <h2>{{ attentionOnly ? '没有待处理的发布' : '还没有发布记录' }}</h2>
    <p v-if="!attentionOnly">保存文章后，选择一个版本开始发布。</p>
    <RouterLink class="button" to="/posts">查看文章</RouterLink>
  </div>
  <ol v-else class="release-list">
    <li v-for="item in items" :key="item.id">
      <ReleaseRow
        :item="item"
        :theme-names="themeNames"
        :can-override="permissions.override"
        :busy="busy !== null"
        :capacity="capacities[item.id]"
        @retry="action($event, 'retry')"
        @rollback="action($event, 'rollback')"
        @changed="load(true)"
        @capacity="capacities[item.id] = $event"
      />
    </li>
  </ol>
  <section v-if="nextCursor !== null || older.length" class="form-section">
    <h2>更早的发布</h2>
    <p class="muted">
      列表按代次分页读取，更早的发布不会被丢弃；仍有未完成事项的发布会标注出来。
    </p>
    <ol class="release-list">
      <li v-for="item in older" :key="item.id">
        <ReleaseRow
          :item="item"
          :theme-names="themeNames"
          :can-override="permissions.override"
          :busy="busy !== null"
          :capacity="capacities[item.id]"
          @retry="action($event, 'retry')"
          @rollback="action($event, 'rollback')"
          @changed="load(true)"
          @capacity="capacities[item.id] = $event"
        />
        <p v-if="needsAttention(item)" class="notice">
          这一条仍有未完成事项：
          {{
            item.cleanup?.some((task) => task.state !== 'deleted')
              ? '历史副本待清理；'
              : ''
          }}{{
            item.deployments.some((d) => d.state === 'unknown')
              ? '发布结果待核对；'
              : ''
          }}{{
            item.deployments.some((d) =>
              ['failed', 'blocked'].includes(d.state),
            )
              ? '目标未完成'
              : ''
          }}
        </p>
      </li>
    </ol>
    <button v-if="nextCursor !== null" @click="loadOlder" :disabled="loading">
      再加载更早的发布
    </button>
  </section>
</template>

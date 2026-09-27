<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount } from 'vue';
import { onBeforeRouteLeave } from 'vue-router';
import type {
  FeedSource,
  PluginState,
} from '../../../../packages/contracts/src/extensions';
import { api, send, dateText, ApiFailure, downloadLocal } from '../api';
import { confirmAction } from '../confirmation';
import ErrorMessage from '../components/ErrorMessage.vue';
const sources = ref<FeedSource[]>([]),
  plugin = ref<PluginState | null>(null),
  loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null),
  message = ref(''),
  query = ref('');
const editing = ref(false),
  selected = ref<FeedSource | null>(null),
  form = ref({ title: '', url: '', enabled: true }),
  baseline = ref(''),
  unknownCreate = ref(false);
const dirty = computed(
    () => editing.value && JSON.stringify(form.value) !== baseline.value,
  ),
  filtered = computed(() =>
    sources.value.filter((x) =>
      `${x.title} ${x.url}`.toLowerCase().includes(query.value.toLowerCase()),
    ),
  );
async function load() {
  loading.value = true;
  error.value = null;
  try {
    const result = await Promise.all([
      api<FeedSource[]>('/admin/feeds'),
      api<PluginState[]>('/admin/plugins'),
    ]);
    sources.value = result[0];
    plugin.value = result[1].find((x) => x.id === 'feeds') || null;
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function edit(source?: FeedSource) {
  if (dirty.value && !(await confirmAction('放弃尚未保存的订阅源修改？')))
    return;
  selected.value = source || null;
  form.value = source
    ? { title: source.title, url: source.url, enabled: source.enabled }
    : { title: '', url: '', enabled: true };
  baseline.value = JSON.stringify(form.value);
  unknownCreate.value = false;
  editing.value = true;
}
async function close() {
  if (!dirty.value || (await confirmAction('放弃尚未保存的订阅源修改？')))
    editing.value = false;
}
async function save() {
  if (!plugin.value?.enabled || unknownCreate.value) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(
      selected.value ? `/admin/feeds/${selected.value.id}` : '/admin/feeds',
      selected.value ? 'PUT' : 'POST',
      {
        ...form.value,
        ...(selected.value ? { baseRevision: selected.value.revision } : {}),
      },
    );
    editing.value = false;
    message.value = '订阅源已保存。抓取后发布网站，读者才能看到新的动态。';
    await load();
  } catch (e) {
    error.value = e;
    if (!selected.value && e instanceof ApiFailure && e.status === 0)
      unknownCreate.value = true;
  } finally {
    busy.value = false;
  }
}
async function remove(source: FeedSource) {
  if (
    !(await confirmAction(
      `删除“${source.title}”订阅源及其后续动态？公开页面将在下次发布后更新。`,
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/feeds/${source.id}`, 'DELETE');
    if (selected.value?.id === source.id) editing.value = false;
    await load();
    message.value = '订阅源已删除，更新公开页面后生效。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function refresh(source: FeedSource) {
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/feeds/${source.id}/refresh`, 'POST');
    message.value = `已安排抓取“${source.title}”，可在任务记录查看结果。`;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value) {
    event.preventDefault();
    event.returnValue = '';
  }
}
onBeforeRouteLeave(
  () => !dirty.value || confirmAction('订阅源修改尚未保存，确定离开？'),
);
onMounted(() => {
  void load();
  window.addEventListener('beforeunload', beforeUnload);
});
onBeforeUnmount(() => window.removeEventListener('beforeunload', beforeUnload));
</script>
<template>
  <header class="page-header">
    <h1>订阅源</h1>
    <button
      class="primary"
      :disabled="busy || !plugin?.enabled"
      @click="edit()"
    >
      添加订阅源
    </button>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">
    {{ message }}
    <RouterLink to="/plugins?plugin=feeds&tab=jobs">查看抓取任务</RouterLink>
  </p>
  <p v-if="plugin && !plugin.enabled" class="notice">
    订阅动态已停用，现有来源保留。<RouterLink to="/plugins?plugin=feeds"
      >启用订阅动态</RouterLink
    >后可继续维护。
  </p>
  <form v-if="editing" class="form-section" @submit.prevent="save">
    <h2>{{ selected ? '编辑订阅源' : '添加订阅源' }}</h2>
    <fieldset :disabled="busy || !plugin?.enabled">
      <div class="form-grid">
        <label
          >名称<input v-model="form.title" required maxlength="100" /></label
        ><label
          >RSS 或 Atom 地址<input
            v-model="form.url"
            required
            type="url"
            maxlength="2000"
            placeholder="https://example.com/feed.xml" /></label
        ><label class="checkbox-label"
          ><input v-model="form.enabled" type="checkbox" />定期更新此来源</label
        >
      </div>
      <p v-if="unknownCreate" class="notice">
        新建结果尚未核对。先刷新列表查找刚才的来源，避免重复添加。<button
          type="button"
          @click="
            downloadLocal('订阅源草稿.json', JSON.stringify(form, null, 2))
          "
        >
          下载草稿
        </button>
      </p>
      <div class="actions">
        <button class="primary" :disabled="unknownCreate">保存订阅源</button
        ><button type="button" @click="close">取消</button
        ><button v-if="error" type="button" @click="load">刷新列表核对</button>
      </div>
    </fieldset>
  </form>
  <div class="toolbar">
    <label class="search"
      >搜索订阅源<input
        v-model="query"
        type="search"
        placeholder="名称或地址" /></label
    ><button :disabled="loading || busy" @click="load">
      {{ loading ? '正在读取…' : '刷新状态' }}</button
    ><RouterLink to="/settings">更新公开页面</RouterLink>
  </div>
  <p v-if="loading && !sources.length" role="status">正在读取订阅源…</p>
  <p v-else-if="!filtered.length && !error" class="empty">
    {{
      query
        ? '没有符合条件的订阅源。'
        : '还没有订阅源，添加你想持续阅读的网站 RSS 或 Atom 地址。'
    }}
  </p>
  <ul class="business-list">
    <li v-for="source in filtered" :key="source.id">
      <div class="ordered-heading">
        <div>
          <h2>{{ source.title }}</h2>
          <a :href="source.url" target="_blank" rel="noopener noreferrer"
            >查看订阅地址</a
          >
        </div>
        <span class="status">{{ source.enabled ? '定期更新' : '已暂停' }}</span>
      </div>
      <p class="muted">
        {{ source.entryCount }} 条动态 ·
        {{
          source.lastFetchedAt
            ? '上次更新 ' + dateText(source.lastFetchedAt)
            : '尚未抓取'
        }}<template v-if="source.enabled && source.nextFetchAt">
          · 下次更新 {{ dateText(source.nextFetchAt) }}</template
        >
      </p>
      <div v-if="source.error" class="notice">
        此来源上次更新未完成，可以检查地址后重新抓取。
        <details>
          <summary>失败详情</summary>
          {{ source.error }}
        </details>
      </div>
      <div class="actions">
        <button :disabled="busy || !plugin?.enabled" @click="edit(source)">
          编辑</button
        ><button
          :disabled="busy || !plugin?.enabled || !source.enabled"
          @click="refresh(source)"
        >
          立即抓取</button
        ><button
          class="danger-text"
          :disabled="busy || !plugin?.enabled"
          @click="remove(source)"
        >
          删除
        </button>
      </div>
    </li>
  </ul>
</template>

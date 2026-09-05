<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, watch } from 'vue';
import { useRouter } from 'vue-router';
import type { AdminContent } from '../../../../packages/contracts/src/index';
import { api, send, dateText } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
const props = defineProps<{ kind: 'post' | 'page' }>();
const router = useRouter(),
  items = ref<AdminContent[]>([]),
  query = ref(''),
  filter = ref('all'),
  selected = ref<string[]>([]);
const loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
const section = computed(() => (props.kind === 'post' ? 'posts' : 'pages'));
const title = computed(() => (props.kind === 'post' ? '文章' : '独立页面'));
function status(item: AdminContent) {
  return item.withdrawn
    ? '已撤回'
    : item.publishedRevision === null
      ? '草稿'
      : item.publishedRevision !== item.revision
        ? '有未发布修改'
        : '已选定发布';
}
const filtered = computed(() =>
  items.value.filter(
    (x) =>
      x.content.kind === props.kind &&
      (!query.value ||
        `${x.content.title} ${x.content.path} ${x.content.tags.join(' ')}`
          .toLowerCase()
          .includes(query.value.toLowerCase())) &&
      (filter.value === 'all' ||
        (filter.value === 'draft' &&
          x.publishedRevision === null &&
          !x.withdrawn) ||
        (filter.value === 'changed' &&
          x.publishedRevision !== null &&
          x.publishedRevision !== x.revision &&
          !x.withdrawn) ||
        (filter.value === 'published' &&
          x.publishedRevision !== null &&
          !x.withdrawn) ||
        (filter.value === 'withdrawn' && x.withdrawn)),
  ),
);
const allSelected = computed(
  () =>
    filtered.value.length > 0 &&
    filtered.value.every((x) => selected.value.includes(x.id)),
);
function selectAll() {
  selected.value = allSelected.value ? [] : filtered.value.map((x) => x.id);
}
async function load() {
  loading.value = true;
  error.value = null;
  try {
    items.value = await api('/admin/contents');
    selected.value = [];
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function publish() {
  if (
    !(await confirmAction(
      `发布选中的 ${selected.value.length} 篇${title.value}？仅使用已保存的版本。`,
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  try {
    await send('/admin/publish', 'POST', {
      selections: items.value
        .filter((x) => selected.value.includes(x.id))
        .map((x) => ({ id: x.id, revision: x.revision })),
    });
    await router.push('/releases');
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
watch(
  () => props.kind,
  () => {
    query.value = '';
    filter.value = 'all';
    selected.value = [];
  },
);
watch([query, filter], () => {
  selected.value = [];
});
onMounted(load);
</script>
<template>
  <header class="page-header">
    <h1>{{ title }}</h1>
    <RouterLink class="button primary" :to="`/${section}/new`">{{
      kind === 'post' ? '写文章' : '新建页面'
    }}</RouterLink>
  </header>
  <ErrorMessage :error="error" />
  <div class="toolbar">
    <label class="search"
      >搜索<input
        v-model="query"
        type="search"
        placeholder="标题、路径或标签" /></label
    ><label
      >状态<select v-model="filter">
        <option value="all">全部</option>
        <option value="draft">草稿</option>
        <option value="changed">有未发布修改</option>
        <option value="published">已选定发布</option>
        <option value="withdrawn">已撤回</option>
      </select></label
    ><button @click="load" :disabled="loading">
      {{ loading ? '正在刷新…' : '刷新' }}
    </button>
  </div>
  <div v-if="selected.length" class="selection-bar">
    <span>已选择 {{ selected.length }} 篇</span
    ><button @click="publish" :disabled="busy">
      {{ busy ? '正在提交…' : '发布所选' }}</button
    ><button @click="selected = []">取消选择</button>
  </div>
  <p v-if="loading" role="status" class="empty">正在读取{{ title }}…</p>
  <div v-else-if="!filtered.length" class="empty">
    <h2>
      {{ query || filter !== 'all' ? '没有符合条件的内容' : `还没有${title}` }}
    </h2>
    <p>
      {{
        query || filter !== 'all'
          ? '试试其他关键词，或切换状态筛选。'
          : '从一段想法开始，写下值得分享的内容。'
      }}
    </p>
    <RouterLink
      v-if="!query && filter === 'all'"
      class="button"
      :to="`/${section}/new`"
      >{{ kind === 'post' ? '开始写作' : '创建页面' }}</RouterLink
    >
  </div>
  <div v-else class="table-wrap">
    <table>
      <thead>
        <tr>
          <th class="check-cell">
            <input
              type="checkbox"
              :checked="allSelected"
              aria-label="选择全部筛选结果"
              @change="selectAll"
            />
          </th>
          <th>标题</th>
          <th>状态</th>
          <th>最后修改</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="item in filtered" :key="item.id">
          <td class="check-cell">
            <input
              type="checkbox"
              v-model="selected"
              :value="item.id"
              :aria-label="`选择 ${item.content.title}`"
            />
          </td>
          <td>
            <RouterLink class="content-title" :to="`/${section}/${item.id}`">{{
              item.content.title
            }}</RouterLink
            ><small>{{ item.content.path }}</small>
          </td>
          <td>
            <span
              :class="[
                'status',
                { 'status-warn': item.publishedRevision !== item.revision },
              ]"
              >{{ status(item) }}</span
            >
          </td>
          <td class="date-cell">{{ dateText(item.updatedAt) }}</td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

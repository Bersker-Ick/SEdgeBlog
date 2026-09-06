<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, watch } from 'vue';
import { useRouter } from 'vue-router';
import type {
  AdminContent,
  ContentInput,
  PluginState,
} from '../../../../packages/contracts/src/index';
import { api, send, dateText } from '../api';
import { ContentFeaturesSchema } from '../../../../packages/contracts/src/index';
import ErrorMessage from '../components/ErrorMessage.vue';
import { contentMeta } from '../content-meta';
const props = defineProps<{ kind: ContentInput['kind'] }>();
const router = useRouter(),
  items = ref<AdminContent[]>([]),
  query = ref(''),
  filter = ref('all'),
  selected = ref<string[]>([]);
const loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
const meta = computed(() => contentMeta[props.kind]);
const section = computed(() => meta.value.section);
const title = computed(() => meta.value.title);
const destinationGroup = ref(''),
  message = ref('');
const group = ref(''),
  plugins = ref<PluginState[]>([]);
const disabled = computed(
  () =>
    !!meta.value.plugin &&
    !plugins.value.find((x) => x.id === meta.value.plugin)?.enabled,
);
const groups = computed(() => [
  ...new Set(
    items.value
      .filter((x) => x.content.kind === 'link')
      .map((x) => x.content.features?.link?.group || '朋友'),
  ),
]);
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
      (!group.value || x.content.features?.link?.group === group.value) &&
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
    filtered.value.some((x) => !x.withdrawn) &&
    filtered.value
      .filter((x) => !x.withdrawn)
      .every((x) => selected.value.includes(x.id)),
);
function selectAll() {
  selected.value = allSelected.value
    ? []
    : filtered.value.filter((x) => !x.withdrawn).map((x) => x.id);
}
async function load() {
  loading.value = true;
  error.value = null;
  try {
    const result = await Promise.all([
      api<AdminContent[]>('/admin/contents'),
      api<PluginState[]>('/admin/plugins'),
    ]);
    items.value = result[0];
    plugins.value = result[1];
    selected.value = [];
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function moveGroup() {
  const name = destinationGroup.value.trim();
  if (busy.value || disabled.value || !name || name.length > 80) return;
  const targets = items.value.filter(
    (item) => selected.value.includes(item.id) && !item.withdrawn,
  );
  if (
    !(await confirmAction(
      `将选中的 ${targets.length} 条友链移至“${name}”分组？将保存为新草稿，发布后才会更新网站。`,
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  let completed = 0;
  try {
    for (const item of targets) {
      const features = ContentFeaturesSchema.parse({
        ...item.content.features,
        link: { ...item.content.features?.link, group: name },
      });
      const saved = await send<AdminContent>(
        `/admin/contents/${item.id}`,
        'PUT',
        { ...item.content, features, baseRevision: item.revision },
      );
      items.value = items.value.map((x) => (x.id === saved.id ? saved : x));
      selected.value = selected.value.filter((id) => id !== saved.id);
      completed++;
    }
  } catch (e) {
    error.value = e;
  } finally {
    message.value = `已保存 ${completed} 条友链的新分组。${completed < targets.length ? '其余内容尚未确认，请刷新列表核对后继续。' : '发布这些草稿后，读者才能看到更改。'}`;
    busy.value = false;
  }
}
async function publish() {
  if (busy.value || disabled.value || !selected.value.length) return;
  if (
    !(await confirmAction(
      `发布选中的 ${selected.value.length} 项${title.value}？仅使用已保存的版本。`,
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
    group.value = '';
    filter.value = 'all';
    selected.value = [];
  },
);
watch([query, filter, group], () => {
  selected.value = [];
});
onMounted(load);
</script>
<template>
  <header class="page-header">
    <h1>{{ title }}</h1>
    <RouterLink class="button primary" :to="`/${section}/new`">{{
      meta.create
    }}</RouterLink>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">{{ message }}</p>
  <p v-if="disabled" class="notice">
    {{ title }}功能尚未启用，现有内容保留。<RouterLink
      :to="`/plugins?plugin=${meta.plugin}`"
      >启用功能</RouterLink
    >后可保存和发布。
  </p>
  <div class="toolbar">
    <label v-if="kind === 'link'"
      >分组<select v-model="group" :disabled="busy">
        <option value="">全部分组</option>
        <option v-for="name in groups" :key="name" :value="name">
          {{ name }}
        </option>
      </select></label
    >
    <label class="search"
      >搜索<input
        v-model="query"
        :disabled="busy"
        type="search"
        placeholder="标题、路径或标签" /></label
    ><label
      >状态<select v-model="filter" :disabled="busy">
        <option value="all">全部</option>
        <option value="draft">草稿</option>
        <option value="changed">有未发布修改</option>
        <option value="published">已选定发布</option>
        <option value="withdrawn">已撤回</option>
      </select></label
    ><button @click="load" :disabled="loading || busy">
      {{ loading ? '正在刷新…' : '刷新' }}
    </button>
  </div>
  <div v-if="selected.length" class="selection-bar">
    <span>已选择 {{ selected.length }} 项</span
    ><button @click="publish" :disabled="busy || disabled">
      {{ busy ? '正在提交…' : '发布所选' }}</button
    ><button :disabled="busy" @click="selected = []">取消选择</button
    ><template v-if="kind === 'link'"
      ><label
        >移至分组<input
          v-model="destinationGroup"
          maxlength="80"
          list="friend-group-list"
          :disabled="busy" /></label
      ><datalist id="friend-group-list">
        <option v-for="name in groups" :key="name" :value="name" /></datalist
      ><button
        :disabled="busy || disabled || !destinationGroup.trim()"
        @click="moveGroup"
      >
        保存分组
      </button></template
    >
  </div>
  <p v-if="loading" role="status" class="empty">正在读取{{ title }}…</p>
  <div v-else-if="!filtered.length && !error" class="empty">
    <h2>
      {{
        query || group || filter !== 'all'
          ? '没有符合条件的内容'
          : `还没有${title}`
      }}
    </h2>
    <p>
      {{
        query || group || filter !== 'all'
          ? '试试其他关键词，或切换状态筛选。'
          : kind === 'link'
            ? '添加朋友的网站地址，并按分组整理。'
            : kind === 'album'
              ? '创建相册，添加图片并安排阅读顺序。'
              : '从一段想法开始，写下值得分享的内容。'
      }}
    </p>
    <RouterLink
      v-if="!query && !group && filter === 'all'"
      class="button"
      :to="`/${section}/new`"
      >{{ meta.create }}</RouterLink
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
              :disabled="busy || disabled"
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
              :disabled="busy || item.withdrawn || disabled"
              :aria-label="`选择 ${item.content.title}`"
            />
          </td>
          <td>
            <RouterLink class="content-title" :to="`/${section}/${item.id}`">{{
              item.content.title
            }}</RouterLink
            ><small v-if="kind === 'link'"
              >{{ item.content.features?.link?.group || '朋友' }} ·
              {{ item.content.features?.link?.url }}</small
            ><small v-else-if="kind === 'album'"
              >{{ item.content.features?.photos?.length || 0 }} 张图片</small
            ><small v-else>{{ item.content.path }}</small>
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

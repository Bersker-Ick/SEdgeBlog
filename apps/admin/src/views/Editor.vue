<script setup lang="ts">
import { confirmAction } from '../confirmation';
import {
  ref,
  computed,
  watch,
  nextTick,
  onMounted,
  onBeforeUnmount,
} from 'vue';
import { useRouter, onBeforeRouteLeave, onBeforeRouteUpdate } from 'vue-router';
import {
  ContentInputSchema,
  ContentFeaturesSchema,
  type PluginState,
  type ExtensionJob,
  type ContentInput,
  type AdminContent,
} from '../../../../packages/contracts/src/index';
import { api, send, ApiFailure, dateText, downloadLocal } from '../api';
import CodeEditor from '../components/CodeEditor.vue';
import Preview from '../components/Preview.vue';
import MediaPicker, { type MediaItem } from '../components/MediaPicker.vue';
import ErrorMessage from '../components/ErrorMessage.vue';
import ContentFeaturesEditor from '../components/ContentFeatures.vue';
import { contentMeta } from '../content-meta';
interface Revision {
  revision: number;
  createdAt: string;
  content: ContentInput;
}
function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value));
}
const props = defineProps<{ kind: ContentInput['kind']; id?: string }>(),
  router = useRouter();
const empty = (): ContentInput => ({
  title: '',
  path: `/${contentMeta[props.kind].prefix}/${Date.now().toString(36)}`,
  features: {
    ...ContentFeaturesSchema.parse({}),
    ...(props.kind === 'link'
      ? { link: { url: '', group: '朋友', logo: '' } }
      : {}),
  },
  kind: props.kind,
  format: 'markdown',
  body: '',
  excerpt: '',
  tags: [],
  categories: [],
  cover: '',
  publishedAt: null,
  commentEnabled: true,
  license: 'CC BY-NC-SA 4.0',
});
const content = ref<ContentInput>(empty()),
  record = ref<AdminContent | null>(null),
  baseline = ref(''),
  revisions = ref<Revision[]>([]);
const loading = ref(false),
  busy = ref(false),
  ready = ref(false),
  error = ref<unknown>(null),
  message = ref(''),
  showMedia = ref(false),
  mobilePanel = ref('edit');
const fieldErrors = ref<Record<string, string>>({});
const chosenRevision = ref(0),
  historical = ref<ContentInput | null>(null),
  createUnknown = ref(false),
  editor = ref<InstanceType<typeof CodeEditor>>();
let allowNavigation = false,
  skipNextLoad = false,
  loadVersion = 0;
const meta = computed(() => contentMeta[props.kind]);
const section = computed(() => meta.value.section);
const plugins = ref<PluginState[]>([]),
  aiJob = ref<ExtensionJob | null>(null),
  aiRevision = ref(0);
const pluginDisabled = computed(
  () =>
    !!meta.value.plugin &&
    !plugins.value.find((x) => x.id === meta.value.plugin)?.enabled,
);
const ai = computed(() => plugins.value.find((x) => x.id === 'ai'));
let aiTimer: ReturnType<typeof setTimeout> | undefined;
async function pollAi() {
  if (!aiJob.value || !['queued', 'running'].includes(aiJob.value.state))
    return;
  const jobId = aiJob.value.id;
  try {
    const jobs = await api<ExtensionJob[]>('/admin/extension-jobs');
    if (aiJob.value?.id !== jobId) return;
    aiJob.value = jobs.find((x) => x.id === jobId) || aiJob.value;
  } catch (e) {
    error.value = e;
    return;
  }
  if (aiJob.value && ['queued', 'running'].includes(aiJob.value.state))
    aiTimer = setTimeout(pollAi, 4000);
}
async function summarize() {
  if (
    !record.value ||
    dirty.value ||
    busy.value ||
    !ai.value?.enabled ||
    !ai.value.configured
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    const revision = record.value.revision;
    const result = await send<{ jobId: string }>(
      `/admin/contents/${record.value.id}/summarize`,
      'POST',
      { revision },
    );
    aiRevision.value = revision;
    aiJob.value = {
      id: result.jobId,
      pluginId: 'ai',
      kind: 'summarize',
      state: 'queued',
      attempts: 0,
      createdAt: new Date().toISOString(),
      error: null,
      contentId: record.value.id,
    };
    void pollAi();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
const dirty = computed(
  () => ready.value && JSON.stringify(content.value) !== baseline.value,
);
const tagsText = ref(''),
  categoriesText = ref('');
const tags = computed({
  get: () => tagsText.value,
  set: (v: string) => {
    tagsText.value = v;
    content.value.tags = v
      .split(/[,，]/)
      .map((s) => s.trim())
      .filter(Boolean);
  },
});
const categories = computed({
  get: () => categoriesText.value,
  set: (v: string) => {
    categoriesText.value = v;
    content.value.categories = v
      .split(/[,，]/)
      .map((s) => s.trim())
      .filter(Boolean);
  },
});
function syncTaxonomy() {
  tagsText.value = content.value.tags.join(', ');
  categoriesText.value = content.value.categories.join(', ');
}
const publishDate = computed({
  get: () => {
    if (!content.value.publishedAt) return '';
    const d = new Date(content.value.publishedAt);
    return new Date(d.getTime() - d.getTimezoneOffset() * 60000)
      .toISOString()
      .slice(0, 16);
  },
  set: (value: string) => {
    content.value.publishedAt = value ? new Date(value).toISOString() : null;
  },
});
async function load() {
  if (skipNextLoad) {
    skipNextLoad = false;
    return;
  }
  const version = ++loadVersion,
    id = props.id;
  loading.value = true;
  ready.value = false;
  record.value = null;
  error.value = null;
  message.value = '';
  historical.value = null;
  createUnknown.value = false;
  aiJob.value = null;
  clearTimeout(aiTimer);
  void api<PluginState[]>('/admin/plugins')
    .then((value) => {
      if (version === loadVersion) plugins.value = value;
    })
    .catch((e) => {
      if (version === loadVersion) error.value = e;
    });
  try {
    const [loaded, history] = id
      ? await Promise.all([
          api<AdminContent>(`/admin/contents/${id}`),
          api<Revision[]>(`/admin/contents/${id}/revisions`),
        ])
      : [null, []];
    if (version !== loadVersion) return;
    record.value = loaded;
    content.value = loaded
      ? { ...clone(loaded.content), baseRevision: loaded.revision }
      : empty();
    content.value.features = {
      ...ContentFeaturesSchema.parse({}),
      ...content.value.features,
    };
    if (props.kind === 'link' && !content.value.features.link)
      content.value.features.link = { url: '', group: '朋友', logo: '' };
    chosenRevision.value = loaded?.revision || 0;
    revisions.value = history;
    syncTaxonomy();
    baseline.value = JSON.stringify(content.value);
    ready.value = true;
  } catch (e) {
    if (version === loadVersion) error.value = e;
  } finally {
    if (version === loadVersion) loading.value = false;
  }
}
async function save() {
  if (busy.value || createUnknown.value || pluginDisabled.value) return;
  fieldErrors.value = {};
  const result = ContentInputSchema.safeParse(content.value);
  if (!result.success) {
    const names: Record<string, string> = {
      title: '请输入标题，不超过 240 个字符。',
      path: '请输入以 / 开头的内容路径，仅使用文字、数字、短横线或下划线，并避开系统路径。',
      body: '正文不能超过 200 万个字符。',
      cover: '封面须使用 HTTP 或 HTTPS 图片地址。',
      tags: '最多 30 个标签，每个不超过 60 个字符。',
      categories: '最多 10 个分类，每个不超过 60 个字符。',
      excerpt: '摘要不能超过 1000 个字符。',
      license: '内容许可不能超过 200 个字符。',
    };
    for (const issue of result.error.issues) {
      const field = String(issue.path[0]);
      fieldErrors.value[field] =
        names[field] ||
        (field === 'features'
          ? `请检查${issue.path.slice(1).join(' · ')}：${issue.message}`
          : '请检查此项内容。');
    }
    error.value = new ApiFailure(
      400,
      'VALIDATION',
      Object.values(fieldErrors.value).join(' '),
      result.error.flatten(),
    );
    return;
  }
  busy.value = true;
  error.value = null;
  message.value = '';
  const submitted = clone(result.data),
    localAtSubmission = JSON.stringify(content.value);
  try {
    const saved = await send<AdminContent>(
      record.value ? `/admin/contents/${record.value.id}` : '/admin/contents',
      record.value ? 'PUT' : 'POST',
      submitted,
    );
    const wasNew = !record.value,
      changedDuringSave = JSON.stringify(content.value) !== localAtSubmission;
    record.value = saved;
    const savedDraft = {
      ...clone(saved.content),
      baseRevision: saved.revision,
    };
    if (changedDuringSave)
      content.value = { ...content.value, baseRevision: saved.revision };
    else {
      content.value = savedDraft;
      syncTaxonomy();
    }
    baseline.value = JSON.stringify(savedDraft);
    chosenRevision.value = saved.revision;
    message.value = changedDuringSave
      ? '提交时的草稿已保存，之后添加的内容仍未保存。'
      : '草稿已保存';
    if (wasNew) {
      skipNextLoad = true;
      allowNavigation = true;
      await router.replace(`/${section.value}/${saved.id}`);
      allowNavigation = false;
    }
    revisions.value = await api(`/admin/contents/${saved.id}/revisions`);
  } catch (e) {
    error.value = e;
    if (!record.value && e instanceof ApiFailure && e.status === 0)
      createUnknown.value = true;
  } finally {
    busy.value = false;
  }
}
async function publish() {
  if (
    busy.value ||
    !ready.value ||
    !record.value ||
    record.value.withdrawn ||
    pluginDisabled.value
  )
    return;
  const detail = dirty.value ? '当前未保存的修改不会包含在本次发布中。' : '';
  if (!(await confirmAction(`发布选中的已保存版本？${detail}`))) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  const revision = chosenRevision.value;
  try {
    await send('/admin/publish', 'POST', {
      selections: [{ id: record.value.id, revision }],
    });
    message.value = '已加入发布队列，可在发布记录查看进度。';
    record.value.publishedRevision = revision;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function withdraw() {
  if (
    !record.value ||
    !(await confirmAction(
      '撤回这篇内容？系统将生成清理发布，包含它的历史版本将禁止回滚。',
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/contents/${record.value.id}/withdraw`, 'POST');
    message.value = '撤回已加入发布队列，请查看发布记录确认各站点结果。';
    record.value.withdrawn = true;
    record.value.publishedRevision = null;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function restore(revision: Revision) {
  if (
    dirty.value &&
    !(await confirmAction('用这个历史版本替换当前未保存的编辑？'))
  )
    return;
  content.value = {
    ...clone(revision.content),
    baseRevision: record.value!.revision,
  };
  content.value.features = {
    ...ContentFeaturesSchema.parse({}),
    ...content.value.features,
  };
  if (props.kind === 'link' && !content.value.features.link)
    content.value.features.link = { url: '', group: '朋友', logo: '' };
  syncTaxonomy();
  historical.value = null;
  message.value = '已载入历史内容，保存后会创建新版本。';
}
async function insert(item: MediaItem) {
  const url = item.url
    .replace(/\s/g, (c) => encodeURIComponent(c))
    .replace(/\(/g, '%28')
    .replace(/\)/g, '%29');
  const name = item.name.replace(/[\r\n]/g, ' ');
  const escapeHtml = (value: string) =>
    value
      .replace(/&/g, '&amp;')
      .replace(/"/g, '&quot;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;');
  const alt = name.replace(/[\\[\]]/g, '\\$&');
  const text =
    content.value.format === 'html'
      ? `\n<img src="${escapeHtml(url)}" alt="${escapeHtml(name)}">\n`
      : `\n![${alt}](${url})\n`;
  mobilePanel.value = 'edit';
  showMedia.value = false;
  await nextTick();
  editor.value?.insert(text);
}
function chooseTemplate(template: string) {
  if (props.kind !== 'page') return;
  const path = (
    {
      guestbook: '/ly',
      links: '/links',
      moments: '/moments',
      photos: '/photos',
      feeds: '/friends',
    } as Record<string, string>
  )[template];
  if (path) content.value.path = path;
}
function downloadContentDraft() {
  downloadLocal(
    `${content.value.title || '未命名'}-草稿.json`,
    JSON.stringify(content.value, null, 2),
    'application/json',
  );
}
function downloadDraft() {
  downloadLocal(
    `${content.value.title || '未命名草稿'}.${content.value.format === 'html' ? 'html' : 'md'}`,
    content.value.body,
  );
}
async function reload() {
  if (
    dirty.value &&
    !(await confirmAction('放弃当前未保存修改，重新读取服务器上的最新版本？'))
  )
    return;
  await load();
}
function confirmLeave() {
  if (allowNavigation) return true;
  if (busy.value) return false;
  return !dirty.value || confirmAction('还有未保存的修改，确定离开编辑器？');
}
function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value) {
    event.preventDefault();
    event.returnValue = '';
  }
}
function shortcut(event: KeyboardEvent) {
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') {
    event.preventDefault();
    if (ready.value && !busy.value) void save();
  }
}
onBeforeRouteLeave(confirmLeave);
onBeforeRouteUpdate(confirmLeave);
watch(() => [props.id, props.kind], load, { immediate: true });
onMounted(() => {
  window.addEventListener('beforeunload', beforeUnload);
  window.addEventListener('keydown', shortcut);
});
onBeforeUnmount(() => {
  loadVersion++;
  clearTimeout(aiTimer);
  window.removeEventListener('beforeunload', beforeUnload);
  window.removeEventListener('keydown', shortcut);
});
</script>
<template>
  <header class="page-header editor-header">
    <div>
      <RouterLink class="back-link" :to="`/${section}`"
        >← {{ meta.title }}</RouterLink
      >
      <h1>
        {{ record ? '编辑' + meta.singular : meta.create }}
      </h1>
    </div>
    <div class="actions">
      <span class="save-state" role="status">{{
        busy ? '正在处理…' : dirty ? '尚未保存' : record ? '已保存' : ''
      }}</span
      ><button
        @click="save"
        :disabled="busy || !ready || createUnknown || pluginDisabled"
      >
        保存草稿</button
      ><button
        class="primary"
        @click="publish"
        :disabled="
          busy ||
          !ready ||
          !record ||
          record.withdrawn ||
          !chosenRevision ||
          pluginDisabled
        "
      >
        发布已保存版本
      </button>
    </div>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="pluginDisabled" class="notice">
    {{ meta.title }}功能已停用，现有草稿保留。<RouterLink
      :to="`/plugins?plugin=${meta.plugin}`"
      >启用功能</RouterLink
    >后可继续保存和发布。
  </p>
  <p v-if="message" class="notice" role="status">
    {{ message }}
    <RouterLink v-if="message.includes('发布')" to="/releases"
      >查看发布记录</RouterLink
    >
  </p>
  <div
    v-if="error instanceof ApiFailure && error.code === 'REVISION_CONFLICT'"
    class="notice"
  >
    <p>
      服务器已有更新，你的编辑仍保留在这里。先下载完整草稿，再读取最新版本进行合并。
    </p>
    <div class="actions">
      <button @click="downloadContentDraft">下载完整草稿</button
      ><button @click="reload">读取最新版本</button>
    </div>
  </div>
  <div v-if="createUnknown" class="notice">
    <p>
      新建请求的结果尚未核对。请先下载完整草稿，到内容列表查找刚才的草稿，避免重复创建。
    </p>
    <button @click="downloadContentDraft">下载完整草稿</button
    ><RouterLink :to="`/${section}`">核对内容列表</RouterLink>
  </div>
  <p v-if="loading" role="status">正在读取内容…</p>
  <button v-else-if="!ready" @click="load">重新读取</button>
  <template v-if="ready"
    ><p v-if="record?.withdrawn" class="notice">
      这篇内容已申请撤回，可继续保存草稿；如需重新公开，请新建内容。
    </p>
    <fieldset class="editor-fields" :disabled="busy || pluginDisabled">
      <label class="title-field"
        >{{
          kind === 'link'
            ? '网站名称'
            : kind === 'album'
              ? '相册名称'
              : kind === 'moment'
                ? '瞬间标题'
                : '标题'
        }}<input
          v-model="content.title"
          maxlength="240"
          :placeholder="
            kind === 'link'
              ? '朋友的网站叫什么'
              : kind === 'album'
                ? '为这组照片取个名字'
                : kind === 'moment'
                  ? '用一句话记下此刻'
                  : '给这篇内容起个标题'
          "
          :aria-invalid="!!fieldErrors.title"
          :aria-describedby="fieldErrors.title ? 'title-error' : undefined"
        /><small
          id="title-error"
          v-if="fieldErrors.title"
          class="field-error"
          >{{ fieldErrors.title }}</small
        ></label
      >
      <ContentFeaturesEditor
        v-if="content.features"
        v-model="content.features"
        :kind="kind"
        @template="chooseTemplate"
        :disabled="busy || pluginDisabled"
      />
      <div class="field-row">
        <label class="grow"
          >公开路径<input
            v-model="content.path"
            placeholder="/archives/my-post"
            :aria-invalid="!!fieldErrors.path"
            :aria-describedby="fieldErrors.path ? 'path-error' : undefined"
          /><small
            id="path-error"
            v-if="fieldErrors.path"
            class="field-error"
            >{{ fieldErrors.path }}</small
          ></label
        ><label
          >正文格式<select v-model="content.format">
            <option value="markdown">Markdown</option>
            <option value="html">HTML 原稿</option>
          </select></label
        >
      </div>
      <p v-if="content.format === 'html'" class="notice">
        保留 HTML
        原稿编辑，切换格式不会自动转换正文。保存会创建新版本，旧版本可从修订记录恢复。
      </p>
      <div class="editor-tools">
        <button type="button" @click="showMedia = !showMedia">
          {{ showMedia ? '收起媒体' : '插入图片' }}</button
        ><button type="button" @click="downloadDraft">下载正文</button
        ><button
          v-if="kind === 'post'"
          type="button"
          :disabled="
            !record ||
            dirty ||
            !ai?.enabled ||
            !ai.configured ||
            (!!aiJob && ['queued', 'running'].includes(aiJob.state))
          "
          @click="summarize"
        >
          生成阅读摘要
        </button>
        <div class="mobile-tabs" aria-label="编辑视图">
          <button
            type="button"
            :aria-pressed="mobilePanel === 'edit'"
            @click="mobilePanel = 'edit'"
          >
            编辑</button
          ><button
            type="button"
            :aria-pressed="mobilePanel === 'preview'"
            @click="mobilePanel = 'preview'"
          >
            预览
          </button>
        </div>
      </div>
      <p
        v-if="kind === 'post' && (!ai?.enabled || !ai.configured)"
        class="muted"
      >
        <RouterLink to="/plugins?plugin=ai">配置 AI 摘要</RouterLink
        >后，可为已保存的正文生成摘要。
      </p>
      <p v-if="aiJob" class="notice" role="status">
        {{
          aiJob.state === 'succeeded'
            ? '摘要已保存为新草稿。读取最新版本后查看，尚未发布。'
            : aiJob.state === 'failed'
              ? '摘要未能生成，可在任务记录查看原因。'
              : '正在为已保存的第 ' +
                aiRevision +
                ' 版生成摘要；期间可继续编辑，结果不会覆盖后续修订。'
        }}
        <button
          v-if="aiJob.state === 'succeeded'"
          type="button"
          @click="reload"
        >
          读取最新版本</button
        ><RouterLink to="/plugins?tab=jobs&plugin=ai">查看摘要任务</RouterLink>
      </p>
      <MediaPicker v-if="showMedia" selectable @select="insert" />
      <div
        :class="[
          'editor-grid',
          `show-${mobilePanel}`,
          { 'compact-editor': kind === 'moment' || kind === 'link' },
        ]"
      >
        <section class="source-panel">
          <div class="panel-heading">
            <span>{{
              kind === 'link'
                ? '网站介绍'
                : kind === 'album'
                  ? '相册介绍'
                  : kind === 'moment'
                    ? '此刻想说'
                    : '正文'
            }}</span
            ><span class="muted"
              >{{ content.body.length.toLocaleString() }} 字符</span
            >
          </div>
          <CodeEditor
            ref="editor"
            v-model="content.body"
            :format="content.format"
            :disabled="busy"
          />
        </section>
        <Preview
          :body="content.body"
          :format="content.format"
          :title="content.title"
        />
      </div>
      <details class="settings-section">
        <summary>内容信息</summary>
        <div class="form-grid">
          <label class="full-width"
            >摘要<textarea
              v-model="content.excerpt"
              rows="3"
              maxlength="1000"
            /></label
          ><label
            >分类<input
              v-model="categories"
              placeholder="多个分类以逗号分隔" /></label
          ><label
            >标签<input
              v-model="tags"
              placeholder="多个标签以逗号分隔" /></label
          ><label class="full-width"
            >封面图片地址<input
              v-model="content.cover"
              type="url"
              placeholder="https://" /></label
          ><label
            >显示发布时间<input
              v-model="publishDate"
              type="datetime-local"
            /><small>留空时使用首次发布时间；不会定时发布。</small></label
          ><label
            >内容许可<input v-model="content.license" maxlength="200" /></label
          ><label class="checkbox-label"
            ><input
              v-model="content.commentEnabled"
              type="checkbox"
            />允许留言</label
          >
        </div>
      </details>
    </fieldset>
    <details v-if="record" class="settings-section">
      <summary>修订记录与发布版本</summary>
      <p class="muted">
        选择一个已保存版本用于发布，或把历史内容载入编辑器后继续修改。
      </p>
      <div class="revision-list">
        <div
          v-for="revision in revisions"
          :key="revision.revision"
          class="revision-row"
        >
          <label class="checkbox-label"
            ><input
              v-model.number="chosenRevision"
              type="radio"
              name="revision"
              :disabled="busy"
              :value="revision.revision"
            />版本 {{ revision.revision }} · {{ dateText(revision.createdAt) }}
            <span v-if="record.publishedRevision === revision.revision"
              >（上次选定）</span
            ></label
          >
          <div class="actions">
            <button
              @click="
                historical =
                  historical === revision.content ? null : revision.content
              "
            >
              查看正文</button
            ><button @click="restore(revision)" :disabled="busy">
              载入编辑
            </button>
          </div>
        </div>
      </div>
      <Preview
        v-if="historical"
        :body="historical.body"
        :format="historical.format"
        :title="historical.title"
      />
      <details>
        <summary>内容标识</summary>
        <code>{{ record.id }}</code>
      </details>
    </details>
    <div
      v-if="record?.publishedRevision !== null && record && !record.withdrawn"
      class="withdraw-area"
    >
      <button class="danger-text" @click="withdraw" :disabled="busy">
        撤回公开内容
      </button>
    </div>
  </template>
</template>

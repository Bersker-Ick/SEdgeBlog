<script setup lang="ts">
import { computed, ref, onMounted, onBeforeUnmount, watch } from 'vue';
import { useRoute, onBeforeRouteLeave } from 'vue-router';
import {
  PluginSettingsSchema,
  type PluginState,
  type PluginId,
  type PluginSettings,
  type ExtensionJob,
} from '@sedge/contracts';
import {
  api,
  send,
  dateText,
  ApiFailure,
  downloadLocal,
  session,
} from '../api';
import { confirmAction } from '../confirmation';
import ErrorMessage from '../components/ErrorMessage.vue';
interface Subscriber {
  id: string;
  maskedEmail: string;
  state: 'pending' | 'confirmed' | 'unsubscribed';
  createdAt: string;
  confirmedAt: string | null;
}
const route = useRoute(),
  plugins = ref<PluginState[]>([]),
  jobs = ref<ExtensionJob[]>([]),
  subscribers = ref<Subscriber[]>([]),
  active = ref<PluginId>('links'),
  tab = ref('settings');
const draft = ref<PluginSettings>(PluginSettingsSchema.parse({})),
  baseline = ref(''),
  busy = ref(false),
  loading = ref(false),
  error = ref<unknown>(null),
  message = ref(''),
  subscriberFilter = ref('all'),
  jobFilter = ref('all');
const selected = computed(() =>
    plugins.value.find((x) => x.id === active.value),
  ),
  dirty = computed(
    () => !!selected.value && JSON.stringify(draft.value) !== baseline.value,
  );
const visibleJobs = computed(() =>
  jobs.value.filter(
    (x) => jobFilter.value === 'all' || x.pluginId === jobFilter.value,
  ),
);
const visibleSubscribers = computed(() =>
  subscribers.value.filter(
    (x) =>
      subscriberFilter.value === 'all' || x.state === subscriberFilter.value,
  ),
);
const jobDetails = ref<Record<string, ExtensionJob & { result: unknown }>>({}),
  expanded = ref<string[]>([]);
const names: Record<PluginId, string> = {
  links: '友链',
  moments: '瞬间',
  photos: '相册',
  feeds: '订阅动态',
  ai: 'AI 摘要',
  mail: '邮件订阅',
  music: '音乐',
};
const jobStates: Record<ExtensionJob['state'], string> = {
  queued: '等待处理',
  running: '正在处理',
  succeeded: '已完成',
  failed: '未完成',
  unknown: '结果待核对',
};
const jobNames: Record<string, string> = {
  'feed.refresh': '订阅源抓取',
  'ai.summarize': '文章摘要',
  'mail.confirm': '订阅确认邮件',
  'mail.manage': '订阅管理邮件',
  'mail.notify': '文章更新邮件',
};
const subscriberStates: Record<Subscriber['state'], string> = {
  pending: '等待确认',
  confirmed: '已确认',
  unsubscribed: '已退订',
};
let pollTimer: ReturnType<typeof setTimeout> | undefined;
const jobsLoading = ref(false),
  subscribersLoading = ref(false);
let jobRequest = 0,
  subscriberRequest = 0;
function apply(plugin: PluginState) {
  active.value = plugin.id;
  draft.value = JSON.parse(JSON.stringify(plugin.settings));
  baseline.value = JSON.stringify(draft.value);
}
async function choose(id: PluginId) {
  if (busy.value || loading.value) return;
  if (active.value === id) return;
  if (
    dirty.value &&
    !(await confirmAction('当前功能设置尚未保存，放弃修改并切换？'))
  )
    return;
  const plugin = plugins.value.find((x) => x.id === id);
  if (plugin) apply(plugin);
  message.value = '';
  error.value = null;
}
async function load(discardDraft = false) {
  const preserveDraft = dirty.value && !discardDraft;
  loading.value = true;
  error.value = null;
  try {
    plugins.value = await api('/admin/plugins');
    const id = active.value;
    const plugin = plugins.value.find((x) => x.id === id) || plugins.value[0];
    if (plugin && !preserveDraft) apply(plugin);
    if (tab.value === 'jobs') await loadJobs();
    if (tab.value === 'subscribers') await loadSubscribers();
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function save(enabled = selected.value?.enabled) {
  if (!selected.value || enabled === undefined || busy.value) return;
  const parsed = PluginSettingsSchema.safeParse(draft.value);
  if (!parsed.success) {
    error.value = new ApiFailure(
      400,
      'VALIDATION',
      '请检查此功能的设置。',
      parsed.error.flatten(),
    );
    return;
  }
  if (
    !enabled &&
    selected.value.enabled &&
    !(await confirmAction(
      `停用${selected.value.name}？现有数据会保留，相关写入与任务将停止，下次发布会移除相关公开内容，已有预览将失效。`,
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    const saved = await send<PluginState>(
      `/admin/plugins/${selected.value.id}`,
      'PUT',
      { baseRevision: selected.value.revision, enabled, settings: parsed.data },
    );
    plugins.value = plugins.value.map((x) => (x.id === saved.id ? saved : x));
    apply(saved);
    message.value = enabled
      ? '设置已保存。公开网站将在下一次发布后更新。'
      : '功能已停用，数据保留；更新公开页面后读者端生效。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function reloadDraft() {
  if (
    dirty.value &&
    !(await confirmAction('放弃当前设置修改，重新读取服务器上的最新设置？'))
  )
    return;
  await load(true);
}
async function loadJobs() {
  const request = ++jobRequest;
  jobsLoading.value = true;
  try {
    const result = await api<ExtensionJob[]>('/admin/extension-jobs');
    if (request === jobRequest) jobs.value = result;
  } catch (e) {
    if (request === jobRequest) error.value = e;
  } finally {
    if (request === jobRequest) jobsLoading.value = false;
  }
}
async function loadSubscribers() {
  const request = ++subscriberRequest;
  subscribersLoading.value = true;
  try {
    const result = await api<Subscriber[]>('/admin/subscribers');
    if (request === subscriberRequest) subscribers.value = result;
  } catch (e) {
    if (request === subscriberRequest) error.value = e;
  } finally {
    if (request === subscriberRequest) subscribersLoading.value = false;
  }
}
async function showTab(value: string) {
  tab.value = value;
  error.value = null;
  if (value === 'jobs') await loadJobs();
  if (value === 'subscribers') await loadSubscribers();
}
async function details(job: ExtensionJob) {
  if (expanded.value.includes(job.id)) {
    expanded.value = expanded.value.filter((x) => x !== job.id);
    return;
  }
  try {
    jobDetails.value[job.id] = await api(`/admin/extension-jobs/${job.id}`);
    expanded.value.push(job.id);
  } catch (e) {
    error.value = e;
  }
}
function summaryResult(job: ExtensionJob) {
  const result = jobDetails.value[job.id]?.result;
  if (
    result &&
    typeof result === 'object' &&
    'summary' in result &&
    typeof result.summary === 'string'
  )
    return result.summary;
  return '';
}
function canRetry(job: ExtensionJob) {
  const plugin = plugins.value.find((x) => x.id === job.pluginId);
  return (
    job.state === 'failed' &&
    job.attempts < 3 &&
    plugin?.enabled &&
    plugin.configured
  );
}
async function retry(job: ExtensionJob) {
  if (!canRetry(job)) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/extension-jobs/${job.id}/retry`, 'POST');
    message.value = '已重新安排任务。';
    await loadJobs();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function moveTrack(index: number, offset: number) {
  const tracks = draft.value.tracks,
    target = index + offset;
  if (target >= 0 && target < tracks.length)
    [tracks[index], tracks[target]] = [tracks[target]!, tracks[index]!];
}
function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value) {
    event.preventDefault();
    event.returnValue = '';
  }
}
let destroyed = false;
function poll() {
  if (destroyed) return;
  pollTimer = setTimeout(async () => {
    if (destroyed) return;
    if (
      session.value &&
      document.visibilityState === 'visible' &&
      tab.value === 'jobs'
    )
      await loadJobs();
    if (!destroyed) poll();
  }, 8000);
}
onBeforeRouteLeave(
  () => !dirty.value || confirmAction('功能设置尚未保存，确定离开？'),
);
watch(
  () => route.query.plugin,
  (value) => {
    if (typeof value === 'string' && plugins.value.some((x) => x.id === value))
      void choose(value as PluginId);
  },
);
watch(
  () => route.query.tab,
  (value) => {
    if (value === 'jobs' || value === 'subscribers' || value === 'settings')
      void showTab(value);
  },
);
onMounted(() => {
  if (
    typeof route.query.plugin === 'string' &&
    Object.hasOwn(names, route.query.plugin)
  ) {
    active.value = route.query.plugin as PluginId;
    jobFilter.value = route.query.plugin;
  }
  if (['jobs', 'subscribers'].includes(String(route.query.tab)))
    tab.value = String(route.query.tab);
  void load();
  poll();
  window.addEventListener('beforeunload', beforeUnload);
});
onBeforeUnmount(() => {
  destroyed = true;
  clearTimeout(pollTimer);
  jobRequest++;
  subscriberRequest++;
  window.removeEventListener('beforeunload', beforeUnload);
});
</script>
<template>
  <header class="page-header">
    <h1>扩展功能</h1>
    <button :disabled="busy || loading" @click="reloadDraft">
      {{ loading ? '正在读取…' : '刷新状态' }}
    </button>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">
    {{ message }} <RouterLink to="/settings">更新公开页面</RouterLink>
  </p>
  <div
    v-if="error instanceof ApiFailure && error.status === 409"
    class="notice"
  >
    服务器设置已有更新，当前输入仍保留。<button
      @click="
        downloadLocal('功能设置草稿.json', JSON.stringify(draft, null, 2))
      "
    >
      下载当前设置</button
    ><button @click="reloadDraft">读取最新设置</button>
  </div>
  <div class="tabs" aria-label="扩展功能视图">
    <button :aria-pressed="tab === 'settings'" @click="showTab('settings')">
      功能设置</button
    ><button :aria-pressed="tab === 'jobs'" @click="showTab('jobs')">
      任务记录</button
    ><button
      :aria-pressed="tab === 'subscribers'"
      @click="showTab('subscribers')"
    >
      邮件订阅
    </button>
  </div>
  <p v-if="loading && !plugins.length" role="status">正在读取扩展功能…</p>
  <div v-if="tab === 'settings' && plugins.length" class="plugin-workbench">
    <nav class="plugin-navigation" aria-label="选择扩展功能">
      <button
        v-for="plugin in plugins"
        :key="plugin.id"
        :aria-pressed="active === plugin.id"
        :disabled="busy || loading"
        @click="choose(plugin.id)"
      >
        <span>{{ plugin.name }}</span
        ><small>{{ plugin.enabled ? '已启用' : '未启用' }}</small>
      </button>
    </nav>
    <form v-if="selected" class="plugin-settings" @submit.prevent="save()">
      <div class="ordered-heading">
        <h2>{{ selected.name }}</h2>
        <span v-if="dirty" class="muted">尚未保存</span>
      </div>
      <p>{{ selected.description }}</p>
      <p
        v-if="!selected.configured && (active === 'ai' || active === 'mail')"
        class="notice"
      >
        {{
          active === 'ai' ? '摘要服务' : '邮件服务'
        }}尚未配置完整。可先保存下方设置，配置服务器访问凭据后才能处理任务。
      </p>
      <fieldset :disabled="busy || loading">
        <div class="form-grid">
          <template
            v-if="['links', 'moments', 'photos', 'feeds'].includes(active)"
            ><label
              >页面标题<input
                v-model="draft.title"
                maxlength="100"
                :placeholder="names[active]" /></label
            ><label
              >每页数量<input
                v-model.number="draft.pageSize"
                type="number"
                min="5"
                max="100"
                required /></label
          ></template>
          <label v-if="active === 'feeds'"
            >抓取间隔（分钟）<input
              v-model.number="draft.intervalMinutes"
              type="number"
              min="15"
              max="10080"
              required
          /></label>
          <template v-if="active === 'ai'"
            ><label class="full-width"
              >服务地址<input
                v-model="draft.endpoint"
                type="url"
                placeholder="https://api.example.com/v1/chat/completions"
                maxlength="2000"
              /><small
                >保存后，使用这个地址生成阅读摘要时会把文章标题和正文（最多前 10
                万字符）发送过去。请只填写你自己信任的地址。</small
              ></label
            ><label
              >模型名称<input v-model="draft.model" maxlength="100" /></label
          ></template>
          <label v-if="active === 'mail'" class="full-width"
            >发件人地址<input
              v-model="draft.from"
              type="email"
              maxlength="254"
              placeholder="blog@example.com"
            /><small
              >只有读者确认订阅后，才会收到已发布文章的通知。</small
            ></label
          >
        </div>
        <template v-if="active === 'music'"
          ><p v-if="!draft.tracks.length" class="muted">
            添加可公开访问的音频，读者主动播放后可连续收听。
          </p>
          <ol class="track-list">
            <li
              v-for="(track, index) in draft.tracks"
              :key="index"
              class="ordered-item"
            >
              <div class="form-grid">
                <label
                  >曲目名称<input
                    v-model="track.title"
                    required
                    maxlength="200" /></label
                ><label
                  >作者或演唱者<input
                    v-model="track.artist"
                    maxlength="100" /></label
                ><label class="full-width"
                  >音频地址<input
                    v-model="track.url"
                    type="url"
                    required
                    maxlength="2000" /></label
                ><label class="full-width"
                  >封面地址<input
                    v-model="track.cover"
                    type="url"
                    maxlength="2000"
                /></label>
              </div>
              <audio v-if="track.url" :src="track.url" controls preload="none">
                此浏览器无法播放该音频。
              </audio>
              <div class="actions">
                <button
                  type="button"
                  :disabled="index === 0"
                  @click="moveTrack(index, -1)"
                >
                  上移</button
                ><button
                  type="button"
                  :disabled="index === draft.tracks.length - 1"
                  @click="moveTrack(index, 1)"
                >
                  下移</button
                ><button type="button" @click="draft.tracks.splice(index, 1)">
                  移除曲目
                </button>
              </div>
            </li>
          </ol>
          <button
            type="button"
            :disabled="draft.tracks.length >= 100"
            @click="
              draft.tracks.push({ title: '', artist: '', url: '', cover: '' })
            "
          >
            添加曲目
          </button></template
        >
        <div class="actions form-actions">
          <button class="primary">保存设置</button
          ><button
            type="button"
            :class="{ 'danger-text': selected.enabled }"
            @click="save(!selected!.enabled)"
          >
            {{
              dirty
                ? selected.enabled
                  ? '保存并停用'
                  : '保存并启用'
                : selected.enabled
                  ? '停用功能'
                  : '启用功能'
            }}</button
          ><RouterLink v-if="active === 'links'" to="/links"
            >管理友链</RouterLink
          ><RouterLink v-if="active === 'moments'" to="/moments"
            >记录瞬间</RouterLink
          ><RouterLink v-if="active === 'photos'" to="/albums"
            >编排相册</RouterLink
          ><RouterLink v-if="active === 'feeds'" to="/feeds"
            >管理订阅源</RouterLink
          >
        </div>
      </fieldset>
      <details class="settings-section">
        <summary>版本与能力</summary>
        <p>版本 {{ selected.version }}</p>
        <ul>
          <li v-for="capability in selected.capabilities" :key="capability">
            {{ capability }}
          </li>
        </ul>
      </details>
    </form>
  </div>
  <section v-if="tab === 'jobs'">
    <div class="toolbar">
      <label
        >功能<select v-model="jobFilter">
          <option value="all">全部功能</option>
          <option v-for="plugin in plugins" :key="plugin.id" :value="plugin.id">
            {{ plugin.name }}
          </option>
        </select></label
      ><button :disabled="busy" @click="loadJobs">刷新任务</button>
    </div>
    <p v-if="jobsLoading && !jobs.length" role="status">正在读取任务…</p>
    <p v-else-if="!visibleJobs.length && !error" class="empty">
      还没有相关任务。抓取动态、生成摘要和邮件通知的结果会显示在这里。
    </p>
    <ul class="business-list">
      <li v-for="job in visibleJobs" :key="job.id">
        <div class="ordered-heading">
          <strong
            >{{ jobNames[job.kind] || names[job.pluginId] }} ·
            {{ jobStates[job.state] }}</strong
          ><time>{{ dateText(job.createdAt) }}</time>
        </div>
        <p v-if="job.state === 'unknown'" class="notice">
          发送结果尚未核对，不能直接重试。请核对服务端记录，避免重复通知。
        </p>
        <p v-else-if="job.state === 'failed'" class="muted">
          {{
            job.attempts >= 3
              ? '已达到尝试次数上限，请检查设置后重新发起操作。'
              : '任务未完成，可查看详情后重试。'
          }}
        </p>
        <div class="actions">
          <button :disabled="busy" @click="details(job)">
            {{ expanded.includes(job.id) ? '收起详情' : '查看详情' }}</button
          ><button v-if="canRetry(job)" :disabled="busy" @click="retry(job)">
            重试任务
          </button>
        </div>
        <div v-if="expanded.includes(job.id)" class="job-detail">
          <p v-if="job.error" class="notice error">{{ job.error }}</p>
          <template v-if="summaryResult(job)"
            ><h3>已生成摘要</h3>
            <textarea
              :value="summaryResult(job)"
              readonly
              rows="5"
              aria-label="已生成的摘要，可复制"
            />
            <p class="muted">
              若原文已有新修订，可复制此摘要到最新草稿检查后保存。
            </p>
            <button @click="downloadLocal('阅读摘要.txt', summaryResult(job))">
              下载摘要
            </button></template
          >
          <details>
            <summary>任务标识</summary>
            <code>{{ job.id }}</code>
            <p>已尝试 {{ job.attempts }} 次</p>
          </details>
        </div>
      </li>
    </ul>
  </section>
  <section v-if="tab === 'subscribers'">
    <p v-if="!plugins.find((x) => x.id === 'mail')?.enabled" class="notice">
      邮件订阅未启用，已有订阅状态保留。<button
        @click="
          choose('mail');
          showTab('settings');
        "
      >
        设置邮件订阅
      </button>
    </p>
    <div class="toolbar">
      <label
        >订阅状态<select v-model="subscriberFilter">
          <option value="all">全部状态</option>
          <option value="pending">等待确认</option>
          <option value="confirmed">已确认</option>
          <option value="unsubscribed">已退订</option>
        </select></label
      ><button @click="loadSubscribers">刷新状态</button>
    </div>
    <p class="muted">
      {{ subscribers.filter((x) => x.state === 'confirmed').length }}
      位已确认订阅者。邮箱仅显示脱敏地址。
    </p>
    <p v-if="subscribersLoading && !subscribers.length" role="status">
      正在读取订阅状态…
    </p>
    <p v-else-if="!visibleSubscribers.length && !error" class="empty">
      {{
        subscriberFilter === 'all'
          ? '还没有邮件订阅记录。'
          : '没有处于此状态的订阅者。'
      }}
    </p>
    <div v-else-if="visibleSubscribers.length" class="table-wrap">
      <table>
        <thead>
          <tr>
            <th>邮箱</th>
            <th>状态</th>
            <th>申请时间</th>
            <th>确认时间</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="subscriber in visibleSubscribers" :key="subscriber.id">
            <td>{{ subscriber.maskedEmail }}</td>
            <td>{{ subscriberStates[subscriber.state] }}</td>
            <td>{{ dateText(subscriber.createdAt) }}</td>
            <td>
              {{
                subscriber.confirmedAt ? dateText(subscriber.confirmedAt) : '—'
              }}
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

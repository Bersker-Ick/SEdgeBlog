<script setup lang="ts">
import { ref, reactive, computed, onMounted, onUnmounted, watch } from 'vue';
import {
  api,
  send,
  session,
  ApiFailure,
  dateText,
  downloadLocal,
} from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import {
  AgentUpdateScopeSchema,
  type AgentUpdateScope,
  type UpdateSourceList,
} from '../../../../packages/contracts/src/updates';
import { useRoute } from 'vue-router';
import { confirmAction } from '../confirmation';
interface Operation {
  name: string;
  title: string;
  description: string;
  readOnly: boolean;
  approval: string;
}
interface Catalog {
  instanceId: string;
  operations: Operation[];
  availableTargets: { id: string; name: string }[];
  availableStoragePolicies: { id: string; name: string }[];
}
interface Grant {
  id: string;
  name: string;
  operations: string[];
  contentScope: string;
  expiresAt: string;
  createdAt: string;
  revokedAt?: string | null;
  contentIds?: string[];
  targetIds?: string[];
  storagePolicyIds?: string[];
  maxUploadBytes?: number;
  maxBatchItems?: number;
}
interface Plan {
  id: string;
  operation: string;
  title: string;
  state: string;
  digest: string;
  createdAt: string;
  expiresAt: string;
  summary: string;
  reviewUrl?: string;
  changes: { label: string; before: unknown; after: unknown }[];
  requiresStepUp: boolean;
  result?: unknown;
}
interface Receipt {
  id: string;
  operation: string;
  title?: string;
  state: string;
  createdAt: string;
  summary?: string;
  result?: unknown;
}
interface ReviewPreview {
  id: string;
  state: string;
  expiresAt: string;
  stale?: boolean;
  contentCount?: number;
  contents?: { id: string; title: string; revision: number }[];
  targetDetails?: { id: string; projectName: string; environment: string }[];
}
const review = ref<ReviewPreview | null>(null),
  reviewAccess = ref<{ url: string; expiresAt: string } | null>(null),
  operationQuery = ref('');
const reviewKind = computed(() =>
  typeof route.query.candidate === 'string' ? 'candidate' : 'theme',
);
const reviewEndpoint = computed(() =>
  reviewKind.value === 'candidate'
    ? '/admin/agent-candidates'
    : '/admin/theme-previews',
);
const operationSections = [
  { title: '写作与投稿', prefixes: ['content.', 'templates.', 'reviews.'] },
  { title: '素材', prefixes: ['assets.', 'uploads.', 'asset-jobs.'] },
  { title: '发布', prefixes: ['release.'] },
  { title: '评论', prefixes: ['comments.'] },
  {
    title: '外观与站点设置',
    prefixes: ['themes.', 'theme-updates.', 'settings.'],
  },
  { title: '系统更新', prefixes: ['updates.'] },
  { title: '存储与扩展', prefixes: ['storage.', 'extensions.'] },
  { title: '统计', prefixes: ['analytics.'] },
  {
    title: '排障与备份',
    prefixes: ['diagnostics.', 'repairs.', 'alerts.', 'backups.'],
  },
  { title: '团队与会话', prefixes: ['team.', 'sessions.'] },
  {
    title: '连接与操作记录',
    prefixes: ['context.', 'capabilities.', 'operations.', 'plans.'],
  },
];
const operationGroups = computed(() => {
  const query = operationQuery.value.trim().toLowerCase();
  return operationSections
    .map((section) => ({
      title: section.title,
      operations: (catalog.value?.operations || []).filter(
        (op) =>
          section.prefixes.some((prefix) => op.name.startsWith(prefix)) &&
          (!query ||
            section.title.includes(query) ||
            op.title.toLowerCase().includes(query) ||
            op.name.includes(query)),
      ),
    }))
    .filter((group) => group.operations.length);
});
const supportOperations = [
  'context.get',
  'capabilities.list',
  'operations.get',
  'plans.get',
];
const presets: Record<string, string[]> = {
  writing: [
    'content.search',
    'content.get',
    'content.compare',
    'content.save',
    'content.preview',
    'templates.list',
    'reviews.submit',
    'reviews.list',
    'assets.search',
    'assets.get',
    'assets.references',
    'uploads.begin',
    'uploads.get',
    'asset-jobs.get',
  ],
  readonly: [
    'content.search',
    'content.get',
    'content.compare',
    'content.preview',
    'templates.list',
    'reviews.list',
    'assets.search',
    'assets.get',
    'assets.references',
    'uploads.get',
    'asset-jobs.get',
    'analytics.query',
  ],
  diagnostics: ['diagnostics.create', 'diagnostics.get', 'alerts.list'],
  updates: [
    'updates.status',
    'updates.check',
    'updates.analyze',
    'updates.sources.list',
    'updates.operation.get',
    'updates.diagnose',
    'updates.verify',
  ],
};
function selectPreset(preset: string) {
  const wanted = new Set([...supportOperations, ...(presets[preset] || [])]);
  form.operations = (catalog.value?.operations || [])
    .filter((op) => wanted.has(op.name))
    .map((op) => op.name);
  operationQuery.value = '';
}
const needsPlanExecution = computed(
  () =>
    form.operations.some(
      (name) =>
        catalog.value?.operations.find((op) => op.name === name)?.approval !==
        'none',
    ) && !form.operations.includes('plans.execute'),
);
function allowPlanExecution() {
  if (
    catalog.value?.operations.some((op) => op.name === 'plans.execute') &&
    !form.operations.includes('plans.execute')
  )
    form.operations.push('plans.execute');
}

function reviewLink(value: unknown) {
  return typeof value === 'string' &&
    /^\/admin\/ai\?(?:preview|candidate)=[a-fA-F0-9-]{36}$/.test(value)
    ? value
    : '';
}
async function preparePreviewAccess() {
  if (
    busy.value ||
    !review.value ||
    review.value.state !== 'ready' ||
    review.value.stale
  )
    return;
  busy.value = true;
  error.value = null;
  reviewAccess.value = null;
  const current = generation;
  try {
    const suffix =
      reviewKind.value === 'candidate' ? 'preview-access' : 'access';
    const access = await send<{ url: string; expiresAt: string }>(
      `${reviewEndpoint.value}/${encodeURIComponent(review.value.id)}/${suffix}`,
      'POST',
    );
    if (disposed || current !== generation || !session.value) return;
    const url = new URL(access.url);
    if (
      !['https:', 'http:'].includes(url.protocol) ||
      url.username ||
      url.password ||
      url.pathname !== '/__preview/enter'
    )
      throw new Error('预览入口无效，请重新生成预览。');
    reviewAccess.value = access;
  } catch (e) {
    if (!disposed && current === generation) error.value = e;
  } finally {
    busy.value = false;
  }
}
interface Consent {
  id: string;
  client: { id: string; name: string };
  requestedOperations: string[];
  redirectUri: string;
  resource: string;
  expiresAt: string;
}
const route = useRoute(),
  consent = ref<Consent | null>(null),
  consentGrant = ref('');
const compatibleGrants = computed(() =>
  grants.value.filter(
    (g) =>
      !g.revokedAt &&
      new Date(g.expiresAt).getTime() > Date.now() &&
      consent.value?.requestedOperations.every((o) => g.operations.includes(o)),
  ),
);
const tab = ref('connections'),
  catalog = ref<Catalog | null>(null),
  grants = ref<Grant[]>([]),
  plans = ref<Plan[]>([]),
  receipts = ref<Receipt[]>([]);
const loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null),
  notice = ref(''),
  creating = ref(false),
  token = ref(''),
  tokenName = ref('');
let generation = 0,
  disposed = false;
const form = reactive({
  name: '',
  operations: [] as string[],
  contentScope: 'own',
  contentIds: '',
  targetIds: [] as string[],
  storagePolicyIds: [] as string[],
  maxUploadBytes: 10485760,
  maxBatchItems: 20,
  expiresAt: '',
});
const updateScope = reactive<AgentUpdateScope>({
  sourceIds: [],
  releaseKinds: ['system'],
  channels: ['stable'],
  maxDownloadBytes: 0,
  maxProbeBytes: 10485760,
  allowedRepairActions: [],
});
const updateSources = ref<UpdateSourceList | null>(null),
  updateSourceError = ref<unknown>(null);
const hasUpdateOperations = computed(() =>
  form.operations.some((name) => name.startsWith('updates.')),
);
async function loadUpdateSources() {
  const current = generation;
  try {
    const value = await api<UpdateSourceList>('/admin/updates/sources');
    if (
      !disposed &&
      current === generation &&
      session.value?.role === 'owner'
    ) {
      updateSources.value = value;
      updateSourceError.value = null;
    }
  } catch (e) {
    if (!disposed && current === generation) updateSourceError.value = e;
  }
}
watch(hasUpdateOperations, (value) => {
  if (value && session.value?.role === 'owner' && !updateSources.value)
    void loadUpdateSources();
});
const pending = computed(() =>
  plans.value.filter((p) =>
    ['pending', 'pending_approval', 'awaiting_approval', 'proposed'].includes(
      p.state,
    ),
  ),
);

const titles = computed(() =>
  Object.fromEntries(
    (catalog.value?.operations || []).map((o) => [o.name, o.title]),
  ),
);
const stateLabels: Record<string, string> = {
  ready: '可预览',
  building: '正在生成预览',
  executing: '正在执行',
  pending: '待确认',
  pending_approval: '待确认',
  awaiting_approval: '待确认',
  proposed: '待确认',
  approved: '已批准，等待执行',
  rejected: '已拒绝',
  executed: '已执行',
  stale: '内容已变更',
  expired: '已过期',
  invalidated: '内容已变更',
  running: '处理中',
  queued: '等待处理',
  completed: '已完成',
  succeeded: '已完成',
  failed: '未完成',
  unknown: '结果待核对',
};
function stateText(state: string) {
  return stateLabels[state] || '请查看详情';
}
function display(value: unknown) {
  return value == null
    ? '—'
    : typeof value === 'string'
      ? value
      : JSON.stringify(value, null, 2);
}
function clearSecret() {
  token.value = '';
  tokenName.value = '';
  reviewAccess.value = null;
}
function reset() {
  generation++;
  clearSecret();
  catalog.value = null;
  consent.value = null;
  review.value = null;
  operationQuery.value = '';
  consentGrant.value = '';
  grants.value = [];
  plans.value = [];
  receipts.value = [];
  creating.value = false;
  error.value = null;
  notice.value = '';
  form.name = '';
  form.operations = [];
  form.contentIds = '';
  form.targetIds = [];
  form.storagePolicyIds = [];
}
watch(session, (next, previous) => {
  if (!next || next.accountId !== previous?.accountId) {
    reset();
    if (next) void load();
  }
});
onUnmounted(() => {
  disposed = true;
  reset();
  window.removeEventListener('pagehide', clearSecret);
});
onMounted(() => {
  window.addEventListener('pagehide', clearSecret);
  void load();
});
function resumeOAuth() {
  const requested = route.query.oauthAuthorize;
  if (typeof requested !== 'string') return false;
  try {
    const target = new URL(requested, window.location.origin);
    if (
      target.origin !== window.location.origin ||
      target.pathname !== '/oauth/authorize' ||
      target.username ||
      target.password
    )
      throw new Error('invalid authorization return');
    clearSecret();
    window.location.replace(target.href);
  } catch {
    error.value = new Error('授权返回地址无效，请从 AI 应用重新发起连接。');
  }
  return true;
}
async function load() {
  if (session.value && resumeOAuth()) return;
  const current = ++generation;
  loading.value = true;
  error.value = null;
  reviewAccess.value = null;
  try {
    const result = await Promise.all([
      api<Catalog>('/admin/agent-catalog'),
      api<Grant[]>('/admin/agent-grants'),
      api<Plan[]>('/admin/agent-plans'),
      api<Receipt[]>('/admin/agent-operations'),
    ]);
    if (disposed || current !== generation || !session.value) return;
    [catalog.value, grants.value, plans.value, receipts.value] = result;
    const reviewId = route.query.candidate || route.query.preview;
    if (typeof reviewId === 'string') {
      const value = await api<ReviewPreview>(
        `${reviewEndpoint.value}/${encodeURIComponent(reviewId)}`,
      );
      if (!disposed && current === generation && session.value)
        review.value = value;
    }
    if (typeof route.query.consent === 'string') {
      const value = await api<Consent>(
        `/admin/agent-consents/${encodeURIComponent(route.query.consent)}`,
      );
      if (!disposed && current === generation && session.value)
        consent.value = value;
    }
  } catch (e) {
    if (!disposed && current === generation) error.value = e;
  } finally {
    if (current === generation) loading.value = false;
  }
}
watch(
  () => [route.query.consent, route.query.preview, route.query.candidate],
  () => {
    consent.value = null;
    consentGrant.value = '';
    review.value = null;
    reviewAccess.value = null;
    void load();
  },
);
async function authorizeClient() {
  if (
    busy.value ||
    !consent.value ||
    !compatibleGrants.value.some((g) => g.id === consentGrant.value)
  )
    return;
  busy.value = true;
  error.value = null;
  const current = generation;
  try {
    const result = await send<{ redirectUrl: string }>(
      `/admin/agent-consents/${encodeURIComponent(consent.value.id)}`,
      'POST',
      { grantId: consentGrant.value },
    );
    if (!disposed && current === generation && session.value) {
      clearSecret();
      window.location.assign(result.redirectUrl);
    }
  } catch (e) {
    if (!disposed && current === generation) error.value = e;
  } finally {
    busy.value = false;
  }
}
function openForm() {
  clearSecret();
  form.operations = (catalog.value?.operations || [])
    .filter((op) => supportOperations.includes(op.name))
    .map((op) => op.name);
  operationQuery.value = '';
  creating.value = true;
  form.expiresAt = new Date(Date.now() + 30 * 86400000)
    .toISOString()
    .slice(0, 10);
}
async function create() {
  if (
    busy.value ||
    !catalog.value ||
    !form.name.trim() ||
    !form.operations.length
  )
    return;
  error.value = null;
  notice.value = '';
  const expiry = new Date(`${form.expiresAt}T23:59:59`);
  if (!Number.isFinite(expiry.getTime()) || expiry.getTime() <= Date.now()) {
    error.value = new Error('请选择未来的到期日期。');
    return;
  }
  const contentIds = form.contentIds.split(/[\s,，]+/).filter(Boolean);
  if (form.contentScope === 'selected' && !contentIds.length) {
    error.value = new Error('请填写允许访问的内容编号。');
    return;
  }
  let scope: AgentUpdateScope | undefined;
  if (hasUpdateOperations.value) {
    const parsed = AgentUpdateScopeSchema.safeParse(updateScope);
    if (
      session.value?.role !== 'owner' ||
      !parsed.success ||
      !updateScope.sourceIds.length ||
      !updateScope.releaseKinds.length ||
      !updateScope.channels.length
    ) {
      error.value = new Error(
        '请选择更新来源、版本类别和渠道，并填写有效的更新流量预算。',
      );
      return;
    }
    scope = parsed.data;
  }
  const current = generation;
  busy.value = true;
  try {
    const result = await send<{ grant: Grant; token: string }>(
      '/admin/agent-grants',
      'POST',
      {
        ...form,
        name: form.name.trim(),
        contentIds: form.contentScope === 'selected' ? contentIds : [],
        expiresAt: expiry.toISOString(),
        ...(scope ? { updateScope: scope } : {}),
      },
    );
    if (disposed || current !== generation || !session.value) return;
    token.value = result.token;
    tokenName.value = result.grant.name;
    grants.value = [result.grant, ...grants.value];
    creating.value = false;
    notice.value = '连接已创建，请保存凭证。';
    form.name = '';
    form.operations = [];
  } catch (e) {
    if (!disposed && current === generation) error.value = e;
  } finally {
    busy.value = false;
  }
}
async function revoke(grant: Grant) {
  if (
    busy.value ||
    !(await confirmAction(
      `撤销“${grant.name}”的访问权限？使用此连接的 AI 将不能继续操作。`,
    ))
  )
    return;
  await mutate(
    `/admin/agent-grants/${encodeURIComponent(grant.id)}`,
    'DELETE',
    {},
    '连接已撤销。',
  );
}
async function decide(plan: Plan, action: 'approve' | 'reject') {
  if (
    busy.value ||
    !pending.value.some((p) => p.id === plan.id) ||
    new Date(plan.expiresAt).getTime() <= Date.now()
  )
    return;
  await mutate(
    `/admin/agent-plans/${encodeURIComponent(plan.id)}/${action}`,
    'POST',
    { digest: plan.digest },
    action === 'approve'
      ? '已批准这份计划，AI 可以继续执行。'
      : '已拒绝这份计划。',
  );
}
async function mutate(
  path: string,
  method: string,
  body: unknown,
  success: string,
) {
  busy.value = true;
  error.value = null;
  notice.value = '';
  const current = generation;
  try {
    await send(path, method, body);
    if (disposed || current !== generation || !session.value) return;
    notice.value = success;
    if (method === 'DELETE') clearSecret();
    await load();
  } catch (e) {
    if (disposed || current !== generation) return;
    if (e instanceof ApiFailure && e.status === 409) {
      await load();
      error.value = new ApiFailure(
        409,
        e.code,
        '记录已发生变化。请重新阅读当前内容后决定。',
        e.details,
      );
    } else error.value = e;
  } finally {
    busy.value = false;
  }
}
async function copyToken() {
  try {
    await navigator.clipboard.writeText(token.value);
    notice.value = '凭证已复制。';
  } catch {
    error.value = new Error('无法复制，请下载凭证文件。');
  }
}
function saveToken() {
  if (token.value) downloadLocal('sedge-ai-credential.txt', token.value + '\n');
}
</script>
<template>
  <section class="agent-access">
    <header class="page-head">
      <h1>AI 连接</h1>
      <button :disabled="loading || busy" @click="load">
        {{ loading ? '正在刷新…' : '刷新' }}
      </button>
    </header>
    <nav class="agent-tabs" aria-label="AI 连接管理">
      <button
        :aria-current="tab === 'connections' ? 'page' : undefined"
        @click="tab = 'connections'"
      >
        连接授权</button
      ><button
        :aria-current="tab === 'plans' ? 'page' : undefined"
        @click="tab = 'plans'"
      >
        待确认计划<span v-if="pending.length"
          >（{{ pending.length }}）</span
        ></button
      ><button
        :aria-current="tab === 'history' ? 'page' : undefined"
        @click="tab = 'history'"
      >
        操作记录
      </button>
    </nav>
    <ErrorMessage :error="error" />
    <p v-if="notice" role="status">{{ notice }}</p>
    <p v-if="loading && !catalog" role="status">正在读取连接与操作…</p>
    <template v-if="catalog">
      <section v-if="review" class="grant-form" aria-labelledby="review-title">
        <h2 id="review-title">
          {{ reviewKind === 'candidate' ? '检查待发布内容' : '检查外观预览' }}
        </h2>
        <p>
          {{
            review.state === 'ready' && !review.stale
              ? '可打开预览检查页面。'
              : review.stale
                ? '内容或外观已改变，请重新生成预览。'
                : stateText(review.state)
          }}
        </p>
        <ul v-if="review.contents?.length">
          <li v-for="item in review.contents" :key="item.id">
            {{ item.title }} · 修订 {{ item.revision }}
          </li>
        </ul>
        <p v-else-if="review.contentCount !== undefined">
          包含 {{ review.contentCount }} 项内容。
        </p>
        <ul v-if="review.targetDetails?.length">
          <li v-for="target in review.targetDetails" :key="target.id">
            {{ target.projectName || target.id }} · {{ target.environment }}
          </li>
        </ul>
        <p>预览到期：{{ dateText(review.expiresAt) }}</p>
        <div class="actions">
          <button
            :disabled="
              busy ||
              review.state !== 'ready' ||
              review.stale ||
              new Date(review.expiresAt).getTime() <= Date.now()
            "
            @click="preparePreviewAccess"
          >
            准备预览入口</button
          ><a
            v-if="reviewAccess"
            class="button primary"
            :href="reviewAccess.url"
            target="_blank"
            rel="noopener noreferrer"
            >打开预览</a
          >
        </div>
        <p v-if="reviewAccess">
          入口有效至 {{ dateText(reviewAccess.expiresAt) }}，过期后可重新准备。
        </p>
      </section>
      <section
        v-if="consent"
        class="grant-form"
        aria-labelledby="consent-title"
      >
        <h2 id="consent-title">允许“{{ consent.client.name }}”访问博客</h2>
        <p>请选择要交给此应用使用的连接权限。</p>
        <ul>
          <li v-for="name in consent.requestedOperations" :key="name">
            {{ titles[name] || name }}
          </li>
        </ul>
        <details>
          <summary>应用与回调详情</summary>
          <p>应用编号：{{ consent.client.id }}</p>
          <p class="long-value">返回地址：{{ consent.redirectUri }}</p>
          <p class="long-value">访问资源：{{ consent.resource }}</p>
          <p>到期：{{ dateText(consent.expiresAt) }}</p>
        </details>
        <form @submit.prevent="authorizeClient">
          <label
            >使用连接<select v-model="consentGrant" required>
              <option value="" disabled>选择连接</option>
              <option
                v-for="grant in compatibleGrants"
                :key="grant.id"
                :value="grant.id"
              >
                {{ grant.name }}
              </option>
            </select></label
          >
          <p v-if="!compatibleGrants.length">
            还没有包含上述操作的有效连接。请先在下方添加连接，再回来授权。
          </p>
          <p v-if="consentGrant">
            沿用所选连接的内容、发布与存储范围，仅允许上面列出的操作。
          </p>
          <button
            class="primary"
            :disabled="
              busy ||
              !consentGrant ||
              new Date(consent.expiresAt).getTime() <= Date.now()
            "
          >
            {{ busy ? '正在授权…' : '允许应用使用此连接' }}
          </button>
        </form>
      </section>
      <div v-if="tab === 'connections'">
        <section v-if="token" class="secret" aria-labelledby="credential-title">
          <h2 id="credential-title">保存“{{ tokenName }}”的凭证</h2>
          <p>
            凭证只显示这一次。将它交给你信任的 AI 工具；关闭页面后无法再次读取。
          </p>
          <label
            >连接凭证<textarea
              :value="token"
              readonly
              rows="3"
              autocomplete="off"
              spellcheck="false"
            />
          </label>
          <div class="actions">
            <button @click="copyToken">复制凭证</button
            ><button @click="saveToken">下载凭证</button
            ><button @click="clearSecret">关闭凭证</button>
          </div>
        </section>
        <button v-if="!creating && !token" class="primary" @click="openForm">
          添加连接
        </button>
        <form v-if="creating" class="grant-form" @submit.prevent="create">
          <h2>添加连接</h2>
          <label
            >连接名称<input
              v-model="form.name"
              required
              maxlength="100"
              autocomplete="off"
              placeholder="例如：我的写作助手"
          /></label>
          <fieldset>
            <legend>允许执行的操作</legend>
            <div class="actions">
              <button type="button" @click="selectPreset('writing')">
                写作</button
              ><button type="button" @click="selectPreset('readonly')">
                只读</button
              ><button type="button" @click="selectPreset('diagnostics')">
                排障</button
              ><button
                v-if="
                  session?.role === 'owner' &&
                  catalog.operations.some((op) => op.name === 'updates.status')
                "
                type="button"
                @click="selectPreset('updates')"
              >
                检查更新
              </button>
            </div>
            <p class="preset-help">
              预设会替换当前选择，可继续逐项调整。写作包含草稿和素材；只读包含内容、素材与统计；排障包含诊断与告警。<template
                v-if="
                  catalog.operations.some((op) => op.name === 'updates.status')
                "
                >检查更新只允许读取和分析。</template
              >
            </p>
            <label class="operation-filter"
              >查找操作<input
                v-model="operationQuery"
                type="search"
                placeholder="例如：预览、评论、备份"
            /></label>
            <p role="status">已选择 {{ form.operations.length }} 项操作。</p>
            <section
              v-for="group in operationGroups"
              :key="group.title"
              class="operation-group"
            >
              <h3>{{ group.title }}</h3>
              <div class="operation-choices">
                <label
                  v-for="operation in group.operations"
                  :key="operation.name"
                  class="choice"
                  ><input
                    v-model="form.operations"
                    type="checkbox"
                    :value="operation.name"
                  /><span
                    >{{ operation.title
                    }}<small v-if="operation.approval !== 'none'"
                      >需本人确认</small
                    ></span
                  ></label
                >
              </div>
            </section>
            <p v-if="!operationGroups.length && catalog.operations.length">
              没有匹配的操作，请换一个关键词。
            </p>
            <p v-if="!catalog.operations.length">
              当前账号没有可以授权的操作。
            </p>
            <p v-if="needsPlanExecution">
              要让此连接继续执行本人确认的计划，请同时允许执行计划。<button
                type="button"
                @click="allowPlanExecution"
              >
                允许执行本人确认的计划
              </button>
            </p>
          </fieldset>
          <label
            >可访问的内容<select v-model="form.contentScope">
              <option value="own">仅我自己的内容</option>
              <option value="selected">指定内容</option>
              <option v-if="session?.role !== 'author'" value="all">
                账号有权访问的全部内容
              </option>
            </select></label
          ><label v-if="form.contentScope === 'selected'"
            >内容编号<textarea
              v-model="form.contentIds"
              required
              rows="3"
              placeholder="每行一个内容编号"
            />
          </label>
          <details>
            <summary>限制发布位置、存储与处理数量</summary>
            <fieldset v-if="catalog.availableTargets.length">
              <legend>发布位置（不选则不允许发布）</legend>
              <label
                v-for="target in catalog.availableTargets"
                :key="target.id"
                class="choice"
                ><input
                  v-model="form.targetIds"
                  type="checkbox"
                  :value="target.id"
                />{{ target.name }}</label
              >
            </fieldset>
            <fieldset v-if="catalog.availableStoragePolicies.length">
              <legend>存储位置（不选则不允许上传）</legend>
              <label
                v-for="policy in catalog.availableStoragePolicies"
                :key="policy.id"
                class="choice"
                ><input
                  v-model="form.storagePolicyIds"
                  type="checkbox"
                  :value="policy.id"
                />{{ policy.name }}</label
              >
            </fieldset>
            <label
              >单次上传上限（字节）<input
                v-model.number="form.maxUploadBytes"
                type="number"
                min="1"
                required /></label
            ><label
              >单批处理上限<input
                v-model.number="form.maxBatchItems"
                type="number"
                min="1"
                max="100"
                required
            /></label>
          </details>
          <fieldset v-if="hasUpdateOperations">
            <legend>更新访问范围</legend>
            <ErrorMessage :error="updateSourceError" />
            <p v-if="!updateSources?.profiles.length">
              暂无可选择的更新来源，请先在系统更新中完成来源设置。
            </p>
            <button
              v-if="!updateSources?.profiles.length"
              type="button"
              @click="loadUpdateSources"
            >
              重新读取来源
            </button>
            <label
              v-for="source in updateSources?.profiles || []"
              :key="source.id"
              class="choice"
              ><input
                v-model="updateScope.sourceIds"
                type="checkbox"
                :value="source.id"
              />{{ source.name }}</label
            >
            <fieldset>
              <legend>版本类别</legend>
              <label
                v-for="(label, kind) in {
                  system: '系统',
                  theme: '主题',
                  updater: '宿主更新器',
                }"
                :key="kind"
                class="choice"
                ><input
                  v-model="updateScope.releaseKinds"
                  type="checkbox"
                  :value="kind"
                />{{ label }}</label
              >
            </fieldset>
            <fieldset>
              <legend>版本渠道</legend>
              <label class="choice"
                ><input
                  v-model="updateScope.channels"
                  type="checkbox"
                  value="stable"
                />稳定版</label
              ><label class="choice"
                ><input
                  v-model="updateScope.channels"
                  type="checkbox"
                  value="prerelease"
                />预发行版</label
              >
            </fieldset>
            <label
              >授权期间下载总量上限（字节）<input
                v-model.number="updateScope.maxDownloadBytes"
                type="number"
                min="0"
                max="9007199254740991"
            /></label>
            <label
              >授权期间测试总量上限（字节）<input
                v-model.number="updateScope.maxProbeBytes"
                type="number"
                min="0"
                max="9007199254740991"
            /></label>
            <fieldset v-if="form.operations.includes('updates.repair.plan')">
              <legend>可提出的修复</legend>
              <label
                v-for="(label, value) in {
                  'retry-download': '继续下载',
                  'reconcile-update': '核对更新结果',
                  'cleanup-operation-staging': '清理本次无引用临时文件',
                  'resume-precommit-recovery': '续接提交前恢复',
                  'rollback-compatible-program': '恢复兼容的旧程序',
                }"
                :key="value"
                class="choice"
                ><input
                  v-model="updateScope.allowedRepairActions"
                  type="checkbox"
                  :value="value"
                />{{ label }}</label
              >
            </fieldset>
          </fieldset>
          <label
            >到期日期<input v-model="form.expiresAt" type="date" required
          /></label>
          <div class="actions">
            <button class="primary" :disabled="busy || !form.operations.length">
              {{ busy ? '正在创建…' : '创建连接' }}</button
            ><button type="button" :disabled="busy" @click="creating = false">
              取消
            </button>
          </div>
        </form>
        <p v-if="!grants.length && !creating && !token" class="empty">
          还没有 AI 连接。添加连接后，可选择它能执行的操作和到期时间。
        </p>
        <ul class="records">
          <li v-for="grant in grants" :key="grant.id">
            <div class="record-head">
              <h2>{{ grant.name }}</h2>
              <span>{{
                grant.revokedAt
                  ? '已撤销'
                  : new Date(grant.expiresAt).getTime() <= Date.now()
                    ? '已到期'
                    : '可使用'
              }}</span>
            </div>
            <p>到期：{{ dateText(grant.expiresAt) }}</p>
            <details>
              <summary>查看授权范围</summary>
              <p>
                {{
                  {
                    own: '仅我自己的内容',
                    selected: '指定内容',
                    all: '账号可访问的全部内容',
                  }[grant.contentScope] || grant.contentScope
                }}
              </p>
              <ul>
                <li v-for="name in grant.operations" :key="name">
                  {{ titles[name] || name }}
                </li>
              </ul>
              <p v-if="grant.contentIds?.length" class="long-value">
                内容：{{ grant.contentIds.join('、') }}
              </p>
              <p>
                发布位置：{{
                  grant.targetIds?.length
                    ? grant.targetIds
                        .map(
                          (id) =>
                            catalog?.availableTargets.find((t) => t.id === id)
                              ?.name || id,
                        )
                        .join('、')
                    : '不允许访问'
                }}
              </p>
              <p>
                存储位置：{{
                  grant.storagePolicyIds?.length
                    ? grant.storagePolicyIds
                        .map(
                          (id) =>
                            catalog?.availableStoragePolicies.find(
                              (p) => p.id === id,
                            )?.name || id,
                        )
                        .join('、')
                    : '不允许访问'
                }}
              </p>
              <p v-if="grant.maxUploadBytes">
                单次上传上限：{{ grant.maxUploadBytes }} 字节
              </p>
              <p v-if="grant.maxBatchItems">
                单批处理上限：{{ grant.maxBatchItems }}
              </p>
            </details>
            <button
              v-if="!grant.revokedAt"
              :disabled="busy"
              @click="revoke(grant)"
            >
              撤销连接
            </button>
          </li>
        </ul>
      </div>
      <div v-else-if="tab === 'plans'">
        <p v-if="!plans.length" class="empty">没有需要确认的计划。</p>
        <ul class="records">
          <li v-for="plan in plans" :key="plan.id">
            <div class="record-head">
              <h2>{{ plan.title }}</h2>
              <span>{{ stateText(plan.state) }}</span>
            </div>
            <p>{{ plan.summary }}</p>
            <RouterLink
              v-if="reviewLink(plan.reviewUrl)"
              :to="reviewLink(plan.reviewUrl)"
              >查看候选</RouterLink
            >
            <dl class="changes">
              <template v-for="(change, index) in plan.changes" :key="index"
                ><dt>{{ change.label }}</dt>
                <dd>
                  <span>修改前</span>
                  <pre>{{ display(change.before) }}</pre>
                  <span>修改后</span>
                  <RouterLink
                    v-if="reviewLink(change.after)"
                    :to="reviewLink(change.after)"
                    >打开审阅页面</RouterLink
                  >
                  <pre v-else>{{ display(change.after) }}</pre>
                </dd></template
              >
            </dl>
            <p>确认期限：{{ dateText(plan.expiresAt) }}</p>
            <details>
              <summary>操作详情</summary>
              <p>操作：{{ titles[plan.operation] || plan.operation }}</p>
              <p>创建于 {{ dateText(plan.createdAt) }}</p>
              <p v-if="plan.requiresStepUp">确认此操作需要近期身份验证。</p>
              <pre v-if="plan.result">{{ display(plan.result) }}</pre>
            </details>
            <div v-if="pending.some((p) => p.id === plan.id)" class="actions">
              <button
                class="primary"
                :disabled="
                  busy || new Date(plan.expiresAt).getTime() <= Date.now()
                "
                @click="decide(plan, 'approve')"
              >
                批准这份计划</button
              ><button :disabled="busy" @click="decide(plan, 'reject')">
                拒绝
              </button>
            </div>
          </li>
        </ul>
      </div>
      <div v-else>
        <p v-if="!receipts.length" class="empty">还没有 AI 操作记录。</p>
        <ul class="records">
          <li v-for="receipt in receipts" :key="receipt.id">
            <div class="record-head">
              <h2>
                {{
                  receipt.title ||
                  titles[receipt.operation] ||
                  receipt.operation
                }}
              </h2>
              <span>{{ stateText(receipt.state) }}</span>
            </div>
            <p v-if="receipt.summary">{{ receipt.summary }}</p>
            <p>{{ dateText(receipt.createdAt) }}</p>
            <details>
              <summary>操作详情</summary>
              <p>记录编号：{{ receipt.id }}</p>
              <p>状态：{{ receipt.state }}</p>
              <pre v-if="receipt.result">{{ display(receipt.result) }}</pre>
            </details>
          </li>
        </ul>
      </div>
    </template>
  </section>
</template>
<style scoped>
.agent-access {
  max-width: 960px;
  min-width: 0;
}
.page-head,
.record-head,
.actions,
.agent-tabs {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
}
.page-head,
.record-head {
  justify-content: space-between;
}
.agent-tabs {
  border-bottom: 1px solid var(--line);
  padding-bottom: 12px;
  margin-bottom: 24px;
}
.agent-tabs [aria-current] {
  background: var(--soft);
  border-color: var(--accent);
}
h2 {
  font-size: 1.15rem;
  margin: 0;
  overflow-wrap: anywhere;
}
.records {
  list-style: none;
  padding: 0;
}
.records > li {
  border-bottom: 1px solid var(--line);
  padding: 24px 0;
}
.records details {
  margin: 12px 0;
}
.grant-form,
.secret {
  border: 1px solid var(--line);
  padding: 20px;
  margin: 20px 0;
}
.grant-form > label,
.grant-form details > label,
.secret > label {
  display: grid;
  gap: 8px;
  margin: 16px 0;
}
fieldset {
  min-width: 0;
  border: 1px solid var(--line);
  margin: 20px 0;
  padding: 12px;
}
.choice {
  display: flex;
  align-items: flex-start;
  gap: 12px;
  padding: 10px 0;
  min-height: 44px;
}
.choice input {
  width: 20px;
  height: 20px;
  flex: none;
  margin-top: 3px;
}
.choice small {
  display: block;
  color: var(--muted);
  margin-top: 4px;
}
summary {
  cursor: pointer;
  min-height: 44px;
  padding: 10px 0;
}
pre {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  max-width: 100%;
  background: var(--soft);
  padding: 12px;
}
.changes dt {
  font-weight: 600;
}
.changes dd {
  margin: 8px 0 20px;
}
.changes dd > span {
  color: var(--muted);
  font-size: 0.875rem;
}
.long-value {
  overflow-wrap: anywhere;
}
.operation-group {
  border-top: 1px solid var(--line);
  padding-top: 12px;
  margin-top: 16px;
}
.operation-group h3 {
  margin: 0;
  font-size: 1rem;
}
.operation-choices {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  column-gap: 16px;
}
.preset-help {
  color: var(--muted);
  font-size: 0.875rem;
}
@media (max-width: 600px) {
  .operation-choices {
    grid-template-columns: 1fr;
  }
}
.operation-filter {
  display: grid;
  gap: 8px;
  margin: 12px 0;
}
.empty {
  padding: 24px 0;
  color: var(--muted);
}
@media (max-width: 600px) {
  .grant-form,
  .secret {
    padding: 12px;
  }
  .agent-tabs {
    gap: 8px;
  }
  .agent-tabs button {
    flex: 1 1 auto;
  }
  .record-head {
    align-items: flex-start;
  }
}
</style>

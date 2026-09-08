<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import type {
  UpdateStatus,
  UpdatePlan,
  UpdateOperation,
  UpdatePolicy,
} from '../../../../packages/contracts/src/updates';
import { api, send, session, dateText, sizeText, ApiFailure } from '../api';
import { confirmAction } from '../confirmation';
import {
  compareUpdateVersions,
  updatePhase,
  updateTerminal,
} from '../update-state';
import ErrorMessage from '../components/ErrorMessage.vue';
import UpdateVerification from '../components/UpdateVerification.vue';
const route = useRoute(),
  router = useRouter();
const state = ref<UpdateStatus | null>(null),
  plan = ref<UpdatePlan | null>(null),
  operation = ref<UpdateOperation | null>(null),
  policy = ref<UpdatePolicy | null>(null);
const error = ref<unknown>(null),
  busy = ref(false),
  verified = ref(false),
  confirming = ref(false),
  message = ref('');
const downloadRequests = new Map<string, string>();
const pendingId = ref(
  typeof route.query.operation === 'string' ? route.query.operation : '',
);
const owner = computed(() => session.value?.role === 'owner');
const operationPending = computed(
  () =>
    !!pendingId.value &&
    (!operation.value ||
      operation.value.operationId !== pendingId.value ||
      !updateTerminal(operation.value.phase)),
);
const available = computed(() =>
  (
    state.value?.releases?.filter(
      (r) =>
        r.kind === 'system' &&
        r.status === 'available' &&
        r.version !== state.value?.current?.version &&
        (compareUpdateVersions(
          r.version,
          state.value?.current?.version || '',
        ) ?? 1) > 0,
    ) || []
  ).sort((a, b) => compareUpdateVersions(b.version, a.version) ?? 0),
);
const operationGuidance = computed(() => {
  const current = operation.value;
  if (current?.kind === 'download' && current.phase === 'failed') {
    if (current.error?.code === 'LOCAL_STORAGE_UNAVAILABLE')
      return '请让服务器操作者检查可用空间和更新目录的读写状态；处理后点击“刷新进度”核对本次记录。';
    if (current.error?.code === 'LOCAL_IMAGE_IMPORT_FAILED')
      return '请让服务器操作者检查 Docker 服务和镜像导入状态；处理后点击“刷新进度”核对本次记录。';
    return '请检查更新来源后，点击“下载更新”按本次记录重试。';
  }
  if (
    current &&
    ['apply', 'recovery'].includes(current.kind) &&
    ['failed', 'recovery_required', 'recovery-required'].includes(
      current.phase,
    ) &&
    current.recoveryActions.length
  )
    return '请查看维护入口中的恢复步骤，并保留本次记录。';
  return '';
});
const downloaded = computed(
  () =>
    !!plan.value &&
    operation.value?.releaseId === plan.value.releaseId &&
    ['downloaded', 'prepared', 'ready', 'succeeded', 'completed'].includes(
      operation.value.phase,
    ) &&
    operation.value.kind === 'download',
);
const validPlan = computed(
  () =>
    !!plan.value &&
    !plan.value.blockers.length &&
    Date.parse(plan.value.expiresAt) > Date.now(),
);
let timer: ReturnType<typeof setTimeout> | undefined,
  destroyed = false;
async function action(fn: () => Promise<void>) {
  if (busy.value) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await fn();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function remember(id: string) {
  pendingId.value = id;
  await router.replace({ query: { ...route.query, operation: id } });
}
async function load() {
  const result = await api<UpdateStatus>('/admin/updates/status');
  state.value = result;
  if (!policy.value && result.policy)
    policy.value = JSON.parse(JSON.stringify(result.policy));
  if (result.activeOperation) {
    operation.value = result.activeOperation;
    await remember(result.activeOperation.operationId);
  } else if (pendingId.value) await refreshOperation();
}
async function refreshOperation() {
  if (!pendingId.value) return;
  operation.value = await api<UpdateOperation>(
    `/admin/updates/operations/${encodeURIComponent(pendingId.value)}`,
  );
}
async function check() {
  await action(async () => {
    await send('/admin/updates/check', 'POST', {
      operationId: crypto.randomUUID(),
    });
    await load();
  });
}
async function prepare(releaseId: string) {
  await action(async () => {
    if (!state.value?.enabled || !state.value.current?.generation)
      throw new Error('请先在服务器启用在线更新并登记当前版本。');
    plan.value = await send<UpdatePlan>('/admin/updates/plans', 'POST', {
      operationId: crypto.randomUUID(),
      releaseId,
      baseGeneration: state.value.current.generation,
      sourceProfileRevision:
        state.value.sourceProfileRevision ||
        state.value.sourceProfile?.revision,
    });
    verified.value = false;
    confirming.value = false;
  });
}
async function download() {
  await action(async () => {
    if (!plan.value) return;
    const id = downloadRequests.get(plan.value.digest) || crypto.randomUUID();
    downloadRequests.set(plan.value.digest, id);
    await remember(id);
    operation.value = null;
    operation.value = await send<UpdateOperation>(
      '/admin/updates/downloads',
      'POST',
      { operationId: id, planId: plan.value.planId, digest: plan.value.digest },
    );
  });
}
async function install() {
  const identity = session.value;
  const reviewed = plan.value;
  if (
    identity?.role !== 'owner' ||
    !plan.value ||
    !verified.value ||
    !(await confirmAction(
      `安装 ${plan.value.version}？请让其他编辑先保存内容。维护期间后台及评论暂时不可用。`,
    ))
  )
    return;
  await action(async () => {
    if (destroyed || session.value !== identity || plan.value !== reviewed)
      return;
    const id = crypto.randomUUID();
    const body = {
      operationId: id,
      planId: reviewed!.planId,
      digest: reviewed!.digest,
    };
    const grant = await send<{ progressTicket: string }>(
      '/admin/updates/progress-grants',
      'POST',
      body,
    );
    if (destroyed || session.value !== identity) return;
    const exchange = await fetch('/api/update-progress/exchange', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ticket: grant.progressTicket }),
    });
    if (!exchange.ok)
      throw new Error(
        '更新进度入口无法打开。请检查服务器的进度入口配置后重试安装。',
      );
    if (destroyed || session.value !== identity) return;
    await remember(id);
    try {
      const result = await send<{
        operation: UpdateOperation;
        progressTicket?: string;
      }>('/admin/updates/apply', 'POST', body);
      operation.value = result.operation;
    } catch (e) {
      if (!(e instanceof ApiFailure && (e.status === 0 || e.status >= 500)))
        throw e;
    }
    if (!destroyed && session.value === identity)
      window.location.assign('/maintenance/updates/');
  });
}
async function cancel() {
  if (
    !operation.value ||
    !(await confirmAction('取消当前准备或下载？已验证的文件可供之后使用。'))
  )
    return;
  await action(async () => {
    await send(
      `/admin/updates/operations/${encodeURIComponent(operation.value!.operationId)}/cancel`,
      'POST',
      {
        operationId: crypto.randomUUID(),
        baseRevision: operation.value!.sequence,
      },
    );
    await refreshOperation();
  });
}
async function savePolicy() {
  await action(async () => {
    if (!policy.value || !state.value?.policy) return;
    policy.value = await send<UpdatePolicy>('/admin/updates/policy', 'PUT', {
      operationId: crypto.randomUUID(),
      baseRevision: state.value.policy.revision,
      policy: policy.value,
    });
    state.value.policy = JSON.parse(JSON.stringify(policy.value));
    message.value = '已保存检查与下载设置。';
  });
}
function poll() {
  timer = setTimeout(async () => {
    if (destroyed) return;
    if (
      owner.value &&
      !busy.value &&
      pendingId.value &&
      operationPending.value
    ) {
      try {
        await refreshOperation();
        if (operation.value && updateTerminal(operation.value.phase))
          await load();
      } catch (e) {
        error.value = e;
      }
    }
    if (!destroyed) poll();
  }, 4000);
}
onMounted(() => {
  if (owner.value) void action(load);
  poll();
});
onBeforeUnmount(() => {
  destroyed = true;
  clearTimeout(timer);
});
</script>
<template>
  <header class="page-header">
    <h1>系统更新</h1>
    <RouterLink v-if="owner" to="/updates/sources">更新来源</RouterLink>
  </header>
  <p v-if="!owner" class="notice">只有站点所有者可以管理系统更新。</p>
  <template v-else>
    <ErrorMessage :error="error" />
    <p v-if="message" role="status">{{ message }}</p>
    <p v-if="busy" role="status">正在处理…</p>
    <div class="actions">
      <button :disabled="busy" @click="action(load)">刷新状态</button
      ><button :disabled="busy || !state?.enabled" @click="check">
        检查更新
      </button>
    </div>
    <template v-if="state">
      <p>
        当前版本：<strong>{{
          state.current?.version === 'development'
            ? '开发构建'
            : state.current?.version || '尚未登记'
        }}</strong>
      </p>
      <p class="muted">
        上次检查：{{
          state.lastCheckedAt ? dateText(state.lastCheckedAt) : '尚未检查'
        }}
      </p>
      <p
        v-if="
          state.lastCheckedAt &&
          Date.now() - Date.parse(state.lastCheckedAt) > 25 * 3600000
        "
        class="notice"
      >
        版本目录需要刷新，请检查更新后再选择版本。
      </p>
      <p v-if="!state.managed || !state.enabled" class="notice">
        需要在服务器启用在线更新。<a href="/maintenance/">打开维护入口</a>
      </p>
      <ul v-if="state.managed && state.enabled && state.blockers?.length">
        <li v-for="item in state.blockers" :key="item">{{ item }}</li>
      </ul>
      <section v-if="state.enabled" class="settings-section">
        <h2>可用版本</h2>
        <p v-if="!available.length">当前目录没有可安装的新版本。</p>
        <div
          v-for="release in available"
          :key="release.releaseId"
          class="settings-section"
        >
          <h3>{{ release.version }}</h3>
          <p class="update-copy">{{ release.changes }}</p>
          <p>{{ release.compatibility.maintenance }}</p>
          <p class="muted">发布于 {{ dateText(release.publishedAt) }}</p>
          <button
            :disabled="busy || !state.enabled"
            @click="prepare(release.releaseId)"
          >
            查看安装影响
          </button>
        </div>
      </section>
    </template>
    <section v-if="plan" class="settings-section">
      <h2>安装 {{ plan.version }}</h2>
      <p class="update-copy">{{ plan.changes }}</p>
      <p>{{ plan.backupImpact }}</p>
      <p>{{ plan.maintenance }}</p>
      <ul>
        <li v-for="blocker in plan.blockers" :key="blocker">{{ blocker }}</li>
      </ul>
      <p v-if="!validPlan && !plan.blockers.length">
        安装计划已过期，请重新查看安装影响。
      </p>
      <button
        v-if="!downloaded"
        :disabled="busy || !validPlan || operationPending"
        @click="download"
      >
        下载更新
      </button>
      <button
        v-else-if="!confirming"
        :disabled="busy || !validPlan"
        @click="confirming = true"
      >
        准备安装
      </button>
      <template v-if="confirming"
        ><UpdateVerification
          v-if="!verified"
          @verified="verified = true"
        /><button v-else :disabled="busy || !validPlan" @click="install">
          安装更新
        </button></template
      >
      <details>
        <summary>计划详情</summary>
        <p>有效至 {{ dateText(plan.expiresAt) }}</p>
        <p>{{ plan.planId }}</p>
        <p>{{ plan.digest }}</p>
      </details>
    </section>
    <section
      v-if="operation || pendingId"
      class="settings-section"
      aria-live="polite"
    >
      <h2>更新进度</h2>
      <template v-if="operation"
        ><p>
          <strong>{{ updatePhase(operation.phase) }}</strong>
        </p>
        <p>更新于 {{ dateText(operation.updatedAt) }}</p>
        <p v-if="operation.error" class="notice">
          {{ operation.error.message }}
        </p>
        <ul>
          <li v-for="item in operation.checks" :key="item.id">
            {{ item.label }}：{{ item.message }}
          </li>
        </ul>
        <p v-if="operationGuidance">{{ operationGuidance }}</p>
        <div class="actions">
          <button :disabled="busy" @click="action(refreshOperation)">
            刷新进度</button
          ><button
            v-if="
              ['queued', 'downloading', 'planned', 'ready'].includes(
                operation.phase,
              )
            "
            :disabled="busy"
            @click="cancel"
          >
            取消准备</button
          ><a href="/maintenance/updates/">打开独立进度</a>
        </div>
        <details>
          <summary>本次记录</summary>
          <p>{{ operation.operationId }}</p>
          <p>{{ operation.error?.code }}</p>
        </details></template
      >
      <template v-else
        ><p>提交结果尚未确认，请按原记录重新读取。</p>
        <button :disabled="busy" @click="action(refreshOperation)">
          查询本次记录
        </button></template
      >
    </section>
    <details v-if="policy" class="settings-section">
      <summary>自动检查与下载</summary>
      <form @submit.prevent="savePolicy">
        <fieldset :disabled="busy">
          <label class="check"
            ><input
              v-model="policy.enabled"
              type="checkbox"
            />自动检查更新</label
          ><label
            >版本渠道<select v-model="policy.channel">
              <option value="stable">稳定版</option>
              <option value="prerelease">预发行版</option>
            </select></label
          ><label
            >检查间隔（小时）<input
              v-model.number="policy.checkIntervalHours"
              type="number"
              min="1"
              max="168" /></label
          ><label class="check"
            ><input
              v-model="policy.autoDownload"
              type="checkbox"
            />自动下载</label
          ><label
            >下载限速（字节/秒，0 表示不限速）<input
              v-model.number="policy.bytesPerSecond"
              type="number"
              min="0"
          /></label>
          <p class="muted">
            缓存上限 {{ sizeText(policy.maxCacheBytes) }}；安装仍需手动确认。
          </p>
          <button type="submit">保存设置</button>
        </fieldset>
      </form>
    </details>
  </template>
</template>
<style>
.update-copy {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>

<script setup lang="ts">
import { useRoute, useRouter } from 'vue-router';
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import type { InstalledTheme } from '../../../../packages/contracts/src/themes';
import type {
  ThemeUpdateRelease,
  UpdatePlan,
  UpdateOperation,
} from '../../../../packages/contracts/src/updates';
import { api, send, dateText, session } from '../api';
import { confirmAction } from '../confirmation';
import { updatePhase, updateTerminal } from '../update-state';
import ErrorMessage from './ErrorMessage.vue';
const route = useRoute(),
  router = useRouter();
const requests = new Map<string, string>();
const props = defineProps<{ themes: InstalledTheme[]; disabled?: boolean }>();
const emit = defineEmits<{ installed: [digest: string] }>();
const releases = ref<ThemeUpdateRelease[]>([]),
  plan = ref<UpdatePlan | null>(null),
  operation = ref<UpdateOperation | null>(null),
  error = ref<unknown>(null),
  busy = ref(false),
  loaded = ref(false),
  pending = ref(
    typeof route.query.themeUpdate === 'string' ? route.query.themeUpdate : '',
  );
const canManage = computed(() =>
  ['owner', 'admin'].includes(session.value?.role || ''),
);
const operationPending = computed(
  () =>
    !!pending.value &&
    (!operation.value ||
      operation.value.operationId !== pending.value ||
      !updateTerminal(operation.value.phase)),
);
const candidates = computed(() =>
  releases.value.filter(
    (r) =>
      props.themes.some((t) => t.enabled && t.manifest.id === r.themeId) &&
      !props.themes.some(
        (t) => t.enabled && t.packageDigest === r.packageDigest,
      ),
  ),
);
let timer: ReturnType<typeof setTimeout> | undefined,
  destroyed = false;
async function action(fn: () => Promise<void>) {
  if (busy.value || props.disabled) return;
  busy.value = true;
  error.value = null;
  try {
    await fn();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function load() {
  releases.value = (
    await api<{ releases: ThemeUpdateRelease[] }>('/admin/theme-updates')
  ).releases;
  loaded.value = true;
}
function source(release: ThemeUpdateRelease) {
  return props.themes
    .filter((t) => t.enabled && t.manifest.id === release.themeId)
    .sort((a, b) =>
      b.manifest.version.localeCompare(a.manifest.version, undefined, {
        numeric: true,
      }),
    )[0];
}
async function prepare(release: ThemeUpdateRelease) {
  await action(async () => {
    const from = source(release);
    if (!from) return;
    plan.value = await send<UpdatePlan>('/admin/theme-updates/plans', 'POST', {
      operationId: crypto.randomUUID(),
      themeId: release.themeId,
      releaseId: release.releaseId,
      sourcePackageDigest: from.packageDigest,
      sourceConfigRevision: from.config.revision,
      sourceProfileRevision: release.sourceProfileRevision,
    });
  });
}
async function install() {
  if (
    !plan.value ||
    !(await confirmAction(
      `安装主题 ${plan.value.version} 并准备配置草稿？当前已发布外观会保留，检查配置与预览后再发布。`,
    ))
  )
    return;
  await action(async () => {
    const id = requests.get(plan.value!.digest) || crypto.randomUUID();
    requests.set(plan.value!.digest, id);
    pending.value = id;
    await router.replace({ query: { ...route.query, themeUpdate: id } });
    operation.value = null;
    operation.value = await send<UpdateOperation>(
      '/admin/theme-updates/install',
      'POST',
      {
        operationId: id,
        planId: plan.value!.planId,
        digest: plan.value!.digest,
      },
    );
    await finish();
  });
}
async function finish() {
  const digest = operation.value?.result?.packageDigest;
  if (
    ['succeeded', 'completed'].includes(operation.value?.phase || '') &&
    typeof digest === 'string'
  ) {
    emit('installed', digest);
    plan.value = null;
    await load();
  }
}
async function refresh() {
  if (!pending.value) return;
  operation.value = await api<UpdateOperation>(
    `/admin/theme-updates/operations/${encodeURIComponent(pending.value)}`,
  );
  await finish();
}
function poll() {
  timer = setTimeout(async () => {
    if (destroyed) return;
    if (!busy.value && pending.value && operationPending.value) {
      try {
        await refresh();
      } catch (e) {
        error.value = e;
      }
    }
    if (!destroyed) poll();
  }, 4000);
}
onMounted(() => {
  if (pending.value && canManage.value) void action(refresh);
  poll();
});
onBeforeUnmount(() => {
  destroyed = true;
  clearTimeout(timer);
});
</script>
<template>
  <section v-if="canManage" class="settings-section">
    <div class="theme-section-heading">
      <h2>主题更新</h2>
      <button :disabled="busy || disabled" @click="action(load)">
        查看可用更新
      </button>
    </div>
    <ErrorMessage :error="error" />
    <p v-if="busy" role="status">正在处理主题更新…</p>
    <p v-if="loaded && !candidates.length" class="muted">
      当前目录没有已安装主题的新版本。
    </p>
    <div
      v-for="release in candidates"
      :key="release.releaseId"
      class="settings-section"
    >
      <h3>{{ source(release)?.manifest.name }} {{ release.version }}</h3>
      <p class="update-copy">{{ release.changes }}</p>
      <ul>
        <li v-for="blocker in release.blockers" :key="blocker">
          {{ blocker }}
        </li>
      </ul>
      <p class="muted">
        可升级的主题版本：{{ release.compatibility.fromVersions.join('、') }}；发布于
        {{ dateText(release.publishedAt) }}
      </p>
      <button
        :disabled="busy || disabled || operationPending || !release.compatible"
        @click="prepare(release)"
      >
        查看配置影响
      </button>
      <details>
        <summary>来源信息</summary>
        <p>{{ release.repository }}</p>
      </details>
    </div>
    <section v-if="plan" class="settings-section">
      <h3>安装 {{ plan.version }}</h3>
      <p class="update-copy">{{ plan.changes }}</p>
      <p>新版配置会单独保存，预览并发布后才会改变网站外观。</p>
      <ul>
        <li v-for="blocker in plan.blockers" :key="blocker">{{ blocker }}</li>
      </ul>
      <button
        :disabled="
          busy ||
          disabled ||
          !!plan.blockers.length ||
          Date.parse(plan.expiresAt) <= Date.now() ||
          operationPending
        "
        @click="install"
      >
        安装新版并检查配置
      </button>
    </section>
    <div v-if="operation || pending" aria-live="polite">
      <p>{{ operation ? updatePhase(operation.phase) : '提交结果待查询' }}</p>
      <p v-if="operation?.error">{{ operation.error.message }}</p>
      <p v-if="['succeeded', 'completed'].includes(operation?.phase || '')">
        新版已安装。请选择新版，检查配置并生成预览后发布。
      </p>
      <button :disabled="busy || disabled" @click="action(refresh)">
        刷新安装状态
      </button>
      <details>
        <summary>本次记录</summary>
        <p>{{ pending }}</p>
      </details>
    </div>
  </section>
</template>

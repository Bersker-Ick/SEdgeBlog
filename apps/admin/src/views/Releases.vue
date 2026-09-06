<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, onBeforeUnmount } from 'vue';
import type {
  ReleaseSummary,
  DeploymentState,
} from '../../../../packages/contracts/src/index';
import type {
  ThemeSnapshot,
  ThemeState,
} from '../../../../packages/contracts/src/themes';
import { api, send, dateText, session, ApiFailure } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import { publicationPermissions } from '../publication-permissions';

import PublishReason from '../components/PublishReason.vue';
import ReleaseCapacity from '../components/ReleaseCapacity.vue';
const permissions = computed(() => publicationPermissions(session.value?.role));
const publishReason = ref('');
const capacities = ref<Record<string, { blocked: boolean; pending: boolean }>>(
  {},
);

type ReleaseItem = ReleaseSummary & { theme?: ThemeSnapshot | null };
const themeNames = ref<Record<string, string>>({});
const items = ref<ReleaseItem[]>([]),
  loading = ref(false),
  busy = ref<string | null>(null),
  error = ref<unknown>(null),
  message = ref('');
let timer: ReturnType<typeof setInterval>;
const deploymentLabels: Record<DeploymentState, string> = {
  queued: '等待发布',
  uploading: '正在上传',
  verifying: '正在核对',
  succeeded: '已上线',
  failed: '发布失败',
  unknown: '结果待核对',
  superseded: '已被后续发布替代',
  blocked: '需要重新确认发布',
};
function status(item: ReleaseItem) {
  if (item.state === 'failed') return '构建失败';
  if (item.state === 'queued') return '排队中';
  if (item.state === 'building') return '正在生成页面';
  if (!item.deployments.length) return '已生成页面，尚未上线';
  if (item.deployments.every((x) => x.state === 'succeeded')) return '发布完成';
  if (item.deployments.some((x) => x.state === 'unknown'))
    return '需要核对发布结果';
  if (item.deployments.some((x) => x.state === 'blocked'))
    return '需要重新确认发布';
  if (item.deployments.some((x) => x.state === 'failed'))
    return '部分目标发布失败';
  if (item.deployments.every((x) => x.state === 'superseded'))
    return '已被后续发布替代';
  return '正在发布';
}
function targetName(target: string) {
  return target.toLowerCase().includes('cloudflare')
    ? 'Cloudflare'
    : target.toLowerCase().includes('edgeone')
      ? 'EdgeOne'
      : target;
}
async function load(silent = false) {
  if (!silent) loading.value = true;
  try {
    items.value = await api('/admin/releases');
    if (!silent) error.value = null;
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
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
onMounted(() => {
  void load();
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
  timer = setInterval(() => {
    if (!document.hidden && !busy.value && session.value) void load(true);
  }, 5000);
});
onBeforeUnmount(() => clearInterval(timer));
</script>
<template>
  <header class="page-header">
    <h1>发布记录</h1>
    <button @click="load()" :disabled="loading">
      {{ loading ? '正在刷新…' : '刷新状态' }}
    </button>
  </header>
  <ErrorMessage :error="error" />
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
    <h2>还没有发布记录</h2>
    <p>保存文章后，选择一个版本开始发布。</p>
    <RouterLink class="button" to="/posts">查看文章</RouterLink>
  </div>
  <ol v-else class="release-list">
    <li v-for="item in items" :key="item.id">
      <div class="release-header">
        <div>
          <strong>第 {{ item.generation }} 次发布</strong
          ><time>{{ dateText(item.createdAt) }}</time>
        </div>
        <span class="status">{{ status(item) }}</span>
      </div>
      <p v-if="item.theme" class="muted">
        外观：{{ themeNames[item.theme.packageDigest] || '历史主题' }}
        {{ item.theme.version }}
      </p>
      <p v-if="item.revoked" class="muted">
        此版本含已申请撤回的内容，不能用作恢复版本。
      </p>
      <p
        v-if="item.cleanup?.some((task) => task.state !== 'deleted')"
        class="notice"
      >
        历史副本尚未清理。请查看详情中的目标和处理状态。
      </p>
      <p
        v-if="item.state === 'built' && !item.deployments.length"
        class="notice"
      >
        若要更新站点，请先配置发布目标，再从文章或设置发起发布。
      </p>
      <ul v-if="item.deployments.length" class="deployment-list">
        <li v-for="deployment in item.deployments" :key="deployment.id">
          <strong>{{ targetName(deployment.target) }}</strong
          ><span>{{ deploymentLabels[deployment.state] }}</span
          ><a
            v-if="deployment.url && deployment.state === 'succeeded'"
            :href="deployment.url"
            target="_blank"
            rel="noopener noreferrer"
            >查看站点 ↗</a
          >
        </li>
      </ul>
      <p
        v-if="item.deployments.some((d) => d.state === 'unknown')"
        class="notice"
      >
        发布结果仍在核对，请稍后刷新。若持续没有更新，可展开详情检查对应平台的发布记录。
      </p>
      <ReleaseCapacity
        v-if="item.state === 'built' || item.state === 'failed'"
        :release-id="item.id"
        :refresh-key="
          item.state + item.deployments.map((d) => d.state).join(',')
        "
        :can-publish="session?.role !== 'author'"
        @changed="load(true)"
        @state="capacities[item.id] = $event"
      />
      <div v-if="permissions.override" class="actions">
        <button
          v-if="
            !(capacities[item.id]?.blocked || capacities[item.id]?.pending) &&
            (item.state === 'failed' ||
              item.deployments.some((d) =>
                ['failed', 'blocked'].includes(d.state),
              ))
          "
          @click="action(item, 'retry')"
          :disabled="busy !== null"
        >
          重试发布</button
        ><button
          v-if="item.state === 'built' && !item.revoked"
          @click="action(item, 'rollback')"
          :disabled="busy !== null"
        >
          恢复文章版本
        </button>
      </div>
      <p
        v-if="
          !permissions.override &&
          (item.state === 'failed' ||
            item.deployments.some((d) =>
              ['failed', 'blocked'].includes(d.state),
            ))
        "
        class="notice"
      >
        请联系站点所有者或管理员处理此发布任务。
      </p>
      <details class="release-details">
        <summary>发布详情</summary>
        <p>
          发布标识：<code>{{ item.id }}</code>
        </p>
        <template v-if="item.theme"
          ><p>
            主题标识：<code>{{ item.theme.id }}</code>
          </p>
          <p>
            主题包摘要：<code>{{ item.theme.packageDigest }}</code>
          </p>
          <p>外观配置版本：{{ item.theme.configRevision }}</p></template
        >
        <pre v-if="item.error">{{ item.error }}</pre>
        <div v-for="deployment in item.deployments" :key="deployment.id">
          <p>
            {{ deployment.target }} · <code>{{ deployment.id }}</code>
          </p>
          <pre v-if="deployment.error">{{ deployment.error }}</pre>
        </div>
        <div v-for="task in item.cleanup" :key="task.id">
          <p>
            {{ targetName(task.target) }} · 历史副本：{{
              task.state === 'deleted'
                ? '已清理'
                : task.state === 'waiting'
                  ? '等待清理'
                  : task.state === 'unknown'
                    ? '结果待核对'
                    : '需要处理'
            }}
          </p>
          <pre v-if="task.error">{{ task.error }}</pre>
        </div>
      </details>
    </li>
  </ol>
</template>

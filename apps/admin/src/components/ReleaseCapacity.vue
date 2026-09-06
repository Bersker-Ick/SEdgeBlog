<script setup lang="ts">
import { computed, ref, onMounted, onUnmounted, watch } from 'vue';
import { api, send, session, sizeText, dateText } from '../api';
import {
  unacknowledgedCapacity,
  capacityIsBlocked,
  capacityMediaLocation,
  type ReleaseCapacity,
} from '../capacity';
import ErrorMessage from './ErrorMessage.vue';
const props = defineProps<{
  releaseId: string;
  refreshKey?: string;
  canPublish: boolean;
}>();
const emit = defineEmits<{
  changed: [];
  state: [state: { blocked: boolean; pending: boolean }];
}>();
const data = ref<ReleaseCapacity | null>(null),
  loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null),
  accepted = ref(false),
  message = ref(''),
  opened = ref(false);
const pendingReports = computed(() =>
    data.value ? unacknowledgedCapacity(data.value) : [],
  ),
  blocked = computed(() => !!data.value && capacityIsBlocked(data.value)),
  needsAction = computed(
    () => blocked.value || pendingReports.value.length > 0,
  );
let generation = 0,
  disposed = false,
  pending: { key: string; id: string } | undefined;
const signature = (value: ReleaseCapacity | null) =>
  JSON.stringify(
    value?.reports.map((report) => [
      report.targetId,
      report.fingerprint,
      report.blocked,
      report.needsAcknowledgement,
    ]) || [],
  );
function update(value: ReleaseCapacity) {
  if (signature(value) !== signature(data.value)) {
    accepted.value = false;
    pending = undefined;
  }
  data.value = value;
  if (
    value.reports.some(
      (report) => report.blocked || report.needsAcknowledgement,
    )
  )
    opened.value = true;
}
async function load() {
  const turn = ++generation,
    owner = session.value?.accountId;
  loading.value = true;
  error.value = null;
  try {
    const result = await api<ReleaseCapacity>(
      `/admin/releases/${props.releaseId}/capacity`,
    );
    if (!disposed && turn === generation && owner === session.value?.accountId)
      update(result);
  } catch (e) {
    if (turn === generation && !disposed) error.value = e;
  } finally {
    if (turn === generation && !disposed) loading.value = false;
  }
}
async function acknowledge() {
  if (
    !accepted.value ||
    blocked.value ||
    !props.canPublish ||
    !pendingReports.value.length ||
    busy.value ||
    loading.value ||
    error.value
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  const owner = session.value?.accountId,
    release = props.releaseId,
    reportKey = signature(data.value);
  try {
    const fingerprints = pendingReports.value
        .map((report) => report.fingerprint)
        .sort(),
      key = JSON.stringify({ release, fingerprints });
    if (pending?.key !== key) pending = { key, id: crypto.randomUUID() };
    const result = await send<ReleaseCapacity>(
      `/admin/releases/${release}/capacity/acknowledge`,
      'POST',
      { operationId: pending.id, fingerprints },
    );
    if (
      owner !== session.value?.accountId ||
      release !== props.releaseId ||
      reportKey !== signature(data.value)
    )
      return;
    update(result);
    accepted.value = false;
    pending = undefined;
    message.value = '已确认这些目标的容量风险，发布将继续处理。';
    emit('changed');
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function targetName(provider: string, target: string) {
  const name = provider.toLowerCase().includes('cloudflare')
    ? 'Cloudflare Pages'
    : provider.toLowerCase().includes('edgeone')
      ? 'EdgeOne'
      : provider;
  return name && target !== name ? `${name} · ${target}` : target;
}
watch([blocked, pendingReports], () =>
  emit('state', {
    blocked: blocked.value,
    pending: pendingReports.value.length > 0,
  }),
);
watch(
  () => [props.releaseId, props.refreshKey],
  () => {
    void load();
  },
);
watch(
  () => session.value?.accountId,
  () => {
    generation++;
    data.value = null;
    accepted.value = false;
    pending = undefined;
    if (session.value) void load();
  },
);
onMounted(load);
onUnmounted(() => {
  disposed = true;
  generation++;
});
</script>
<template>
  <section class="release-capacity" aria-label="发布容量">
    <p v-if="loading && !data" class="muted" role="status">正在读取容量检查…</p>
    <ErrorMessage :error="error" />
    <button v-if="error" type="button" :disabled="loading" @click="load">
      重新读取容量检查
    </button>
    <details
      v-if="data?.reports.length"
      :open="opened"
      @toggle="opened = ($event.target as HTMLDetailsElement).open"
    >
      <summary>
        {{
          blocked
            ? '容量超出限制，需要处理'
            : pendingReports.length
              ? '发布前需要确认容量风险'
              : '查看发布容量'
        }}
      </summary>
      <div class="capacity-reports">
        <section
          v-for="report in data.reports"
          :key="report.targetId"
          class="capacity-target"
          :aria-label="targetName(report.provider, report.targetId)"
        >
          <h3>{{ targetName(report.provider, report.targetId) }}</h3>
          <p v-if="report.stage === 'input'" class="muted">
            随站素材预检查；最终站点尚未生成。
          </p>
          <p>
            <template v-if="report.stage === 'input'">随站素材小计：</template
            >{{ report.fileCount.toLocaleString('zh-CN') }} 个文件 ·
            {{ sizeText(report.totalBytes)
            }}<template v-if="report.largestFile">
              · 最大文件 {{ sizeText(report.largestFile.bytes) }}</template
            >
          </p>
          <ul v-if="report.issues.length" class="capacity-issues">
            <li
              v-for="(issue, index) in report.issues"
              :key="`${issue.code}:${index}`"
              :class="{ 'capacity-error': issue.severity === 'error' }"
            >
              <span>{{ issue.message }}</span
              ><RouterLink
                v-if="issue.path?.match(/^\/?_media\//)"
                :to="capacityMediaLocation(issue.path, releaseId)"
                >查看素材并转存</RouterLink
              >
              <details v-if="issue.path">
                <summary>查看文件位置</summary>
                <code>{{ issue.path }}</code>
              </details>
            </li>
          </ul>
          <p v-else class="muted">在当前已知容量限制内。</p>
          <p
            v-if="
              report.needsAcknowledgement &&
              data.acknowledged.includes(report.fingerprint)
            "
            class="muted"
          >
            此目标的容量风险已确认。
          </p>
          <details class="capacity-details">
            <summary>检查详情</summary>
            <dl>
              <dt>检查时间</dt>
              <dd>{{ dateText(report.checkedAt) }}</dd>
              <dt v-if="report.largestFile">最大文件</dt>
              <dd v-if="report.largestFile">
                <code>{{ report.largestFile.path }}</code>
              </dd>
              <dt>限制版本</dt>
              <dd>{{ report.policyVersion }}</dd>
              <dt>
                {{ report.stage === 'input' ? '冻结内容包摘要' : '产物摘要' }}
              </dt>
              <dd>
                <code>{{ report.artifactSha256 }}</code>
              </dd>
            </dl>
          </details>
        </section>
      </div>
      <p v-if="blocked" class="notice">
        此发布包超过已知限制，不能继续上传。可将随站素材转存到对象存储或使用更小文件，更新文章引用后重新发布。<RouterLink
          :to="capacityMediaLocation(undefined, releaseId)"
          >处理随站素材</RouterLink
        >
      </p>
      <form
        v-else-if="pendingReports.length && canPublish"
        @submit.prevent="acknowledge"
      >
        <label class="risk-check"
          ><input
            v-model="accepted"
            type="checkbox"
            :disabled="busy || loading"
          />我已核对上述容量风险，继续发布到这些目标</label
        >
        <p class="muted">
          此确认仅适用于当前发布包；内容、目标或限制变化后需要重新核对。
        </p>
        <button
          class="primary"
          :disabled="!accepted || busy || loading || !!error"
        >
          {{ busy ? '正在确认…' : '确认风险并继续发布' }}
        </button>
      </form>
      <p v-else-if="needsAction && !canPublish" class="muted">
        请由有发布权限的成员处理。
      </p>
      <p v-if="message" class="notice" role="status">{{ message }}</p>
    </details>
  </section>
</template>
<style scoped>
.release-capacity {
  margin: 0.8rem 0;
}
.muted {
  font-size: 0.875rem;
  color: var(--muted);
  line-height: 1.6;
}
summary {
  cursor: pointer;
  min-height: 44px;
  display: list-item;
  padding: 0.6rem 0;
}
.capacity-target {
  padding: 0.65rem 0;
  border-top: 1px solid var(--line);
}
h3 {
  font-size: 0.95rem;
  margin: 0.4rem 0;
}
p {
  line-height: 1.6;
  font-size: 0.875rem;
}
.capacity-issues {
  padding-left: 1.2rem;
}
.capacity-issues li {
  padding: 0.4rem 0;
  font-size: 0.875rem;
  line-height: 1.65;
}
.capacity-issues a {
  display: inline-block;
  margin-left: 0.6rem;
}
.capacity-error {
  font-weight: 500;
}
.capacity-details {
  font-size: 0.8rem;
  color: var(--muted);
}
.capacity-details dl {
  display: grid;
  grid-template-columns: 6rem minmax(0, 1fr);
  gap: 0.4rem;
}
.capacity-details dd {
  margin: 0;
}
.risk-check {
  display: flex;
  align-items: flex-start;
  gap: 0.6rem;
  font-size: 0.9rem;
  line-height: 1.7;
}
.risk-check input {
  width: 1.1rem;
  height: 1.1rem;
  flex-shrink: 0;
  margin-top: 0.2rem;
}
code {
  overflow-wrap: anywhere;
  white-space: normal;
}
.notice a {
  margin-left: 0.6rem;
}
form {
  padding: 0.7rem 0;
}
</style>

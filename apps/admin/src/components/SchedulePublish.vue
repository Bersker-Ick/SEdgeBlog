<script setup lang="ts">
import { ref, computed, watch, onUnmounted } from 'vue';
import { api, send, dateText, session, ApiFailure } from '../api';
import ErrorMessage from './ErrorMessage.vue';
import PublishReason from './PublishReason.vue';
import { publicationPermissions } from '../publication-permissions';
import type { PublishSchedule } from '../../../../packages/contracts/src/operations';
const permissions = computed(() => publicationPermissions(session.value?.role));
const publishReason = ref('');

const props = defineProps<{
  contentId: string;
  revision: number;
  disabled?: boolean;
}>();
const items = ref<PublishSchedule[]>([]),
  targets = ref<string[]>([]),
  selected = ref<string[]>([]),
  scheduledAt = ref(''),
  busy = ref(false),
  error = ref<unknown>(null),
  message = ref('');
const targetsReady = ref(false);
const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
const labels = {
  scheduled: '等待发布',
  queued: '已进入发布队列',
  cancelled: '已取消',
  failed: '发布失败',
};
let requestKey = '',
  requestId = '',
  version = 0;
async function load() {
  const v = ++version;
  targetsReady.value = false;
  if (!props.contentId || !permissions.value.publish) {
    items.value = [];
    return;
  }
  try {
    const [rows, state] = await Promise.all([
      api<PublishSchedule[]>(
        `/admin/publish-schedules?contentId=${encodeURIComponent(props.contentId)}`,
      ),
      api<{ availableTargets: string[] }>('/admin/writing/settings'),
    ]);
    if (v !== version) return;
    items.value = rows;
    targets.value = state.availableTargets;
    selected.value = state.availableTargets;
    targetsReady.value = true;
    error.value = null;
  } catch (e) {
    if (v === version) error.value = e;
  }
}
watch(
  () => props.contentId,
  () => {
    scheduledAt.value = '';
    publishReason.value = '';
    message.value = '';
    error.value = null;
    void load();
  },
  { immediate: true },
);
onUnmounted(() => version++);
async function action(
  kind: 'create' | 'cancel' | 'reschedule',
  row?: PublishSchedule,
) {
  if (
    !permissions.value.publish ||
    busy.value ||
    (kind === 'create' && (props.disabled || !targetsReady.value))
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    if (kind === 'cancel') {
      await send(`/admin/publish-schedules/${row!.id}`, 'DELETE', {
        baseRevision: row!.revision,
      });
      message.value = '发布计划已取消';
    } else {
      const date = new Date(scheduledAt.value);
      if (
        !scheduledAt.value ||
        !Number.isFinite(date.getTime()) ||
        date.getTime() <= Date.now()
      )
        throw new Error('请选择未来的发布时间');
      const input =
        kind === 'create'
          ? {
              contentId: props.contentId,
              revision: props.revision,
              scheduledAt: date.toISOString(),
              targets: selected.value,
              ...(permissions.value.override
                ? { reason: publishReason.value.trim() }
                : {}),
            }
          : {
              baseRevision: row!.revision,
              scheduledAt: date.toISOString(),
              ...(permissions.value.override
                ? { reason: publishReason.value.trim() }
                : {}),
            };
      const key = JSON.stringify({ kind, id: row?.id, input });
      if (key !== requestKey) {
        requestKey = key;
        requestId = crypto.randomUUID();
      }
      await send(
        kind === 'create'
          ? '/admin/publish-schedules'
          : `/admin/publish-schedules/${row!.id}/reschedule`,
        'POST',
        { ...input, operationId: requestId },
      );
      requestKey = '';
      publishReason.value = '';
      message.value = kind === 'create' ? '发布计划已保存' : '已重新安排原修订';
    }
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
</script>
<template>
  <section
    v-if="permissions.publish"
    class="schedule"
    aria-labelledby="schedule-heading"
  >
    <h3 id="schedule-heading">定时发布</h3>
    <ErrorMessage :error="error" />
    <button v-if="error" type="button" :disabled="busy" @click="load">
      刷新发布计划
    </button>
    <PublishReason
      v-if="permissions.override"
      v-model="publishReason"
      :disabled="busy"
      :required="
        error instanceof ApiFailure && error.code === 'OVERRIDE_REASON_REQUIRED'
      "
    />
    <p v-if="message" role="status">{{ message }}</p>
    <p v-if="disabled" class="muted">先保存当前修改，再安排发布时间。</p>
    <form @submit.prevent="action('create')">
      <label
        >发布时间（{{ timezone }}）<input
          v-model="scheduledAt"
          type="datetime-local"
          required
          :disabled="busy"
      /></label>
      <fieldset v-if="targets.length">
        <legend>发布到</legend>
        <label v-for="target in targets" :key="target" class="target"
          ><input
            v-model="selected"
            type="checkbox"
            :value="target"
            :disabled="busy"
          />{{ target }}</label
        >
      </fieldset>
      <p v-if="!selected.length" class="muted">
        本次仅生成站点文件，不会部署到线上。
      </p>
      <button
        type="submit"
        :disabled="
          busy || disabled || !targetsReady || !contentId || !scheduledAt
        "
      >
        安排已保存修订
      </button>
    </form>
    <p v-if="!items.length" class="muted">还没有发布计划。</p>
    <ol v-else class="schedule-list">
      <li v-for="item in items" :key="item.id">
        <div>
          <strong>{{ dateText(item.scheduledAt) }}</strong
          ><span
            >{{ labels[item.state] }} · 修订 {{ item.contentRevision }}</span
          >
          <p v-if="item.error" class="error">{{ item.error }}</p>
          <RouterLink v-if="item.releaseId" to="/releases"
            >查看发布进度</RouterLink
          >
        </div>
        <button
          v-if="item.state === 'scheduled'"
          :disabled="busy"
          @click="action('cancel', item)"
        >
          取消计划</button
        ><button
          v-if="item.state === 'failed' || item.state === 'cancelled'"
          :disabled="busy || !scheduledAt"
          @click="action('reschedule', item)"
        >
          按所选时间重排
        </button>
      </li>
    </ol>
  </section>
</template>
<style scoped>
.schedule {
  border-top: 1px solid var(--line, #d8ded9);
  margin-top: 1.5rem;
  padding-top: 1rem;
}
.schedule h3 {
  margin: 0 0 1rem;
}
.schedule form {
  display: flex;
  flex-wrap: wrap;
  align-items: end;
  gap: 0.8rem;
}
.schedule form > label {
  display: grid;
  gap: 0.35rem;
}
.schedule input[type='datetime-local'] {
  min-height: 44px;
  max-width: 100%;
}
.schedule button {
  min-height: 44px;
}
.schedule fieldset {
  border: 0;
  padding: 0;
  display: flex;
  flex-wrap: wrap;
  gap: 0.7rem;
}
.target {
  display: flex;
  align-items: center;
  gap: 0.35rem;
  min-height: 44px;
}
.schedule-list {
  list-style: none;
  padding: 0;
}
.schedule-list li {
  border-top: 1px solid var(--line, #d8ded9);
  padding: 0.85rem 0;
  display: flex;
  justify-content: space-between;
  gap: 1rem;
}
.schedule-list span {
  display: block;
  margin-top: 0.3rem;
}
.error {
  color: var(--danger, #a13228);
}
.muted {
  color: var(--muted, #59665c);
  font-size: 0.875rem;
}
.schedule-list button {
  align-self: start;
}
@media (max-width: 600px) {
  .schedule form {
    display: grid;
  }
  .schedule-list li {
    flex-direction: column;
  }
}
</style>

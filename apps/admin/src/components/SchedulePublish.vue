<script setup lang="ts">
import { ref, computed, watch, onUnmounted } from 'vue';
import { api, send, dateText, session, ApiFailure } from '../api';
import ErrorMessage from './ErrorMessage.vue';
import PublishReason from './PublishReason.vue';
import { publicationPermissions } from '../publication-permissions';
import { z } from 'zod';
import {
  SchedulePublishInputSchema,
  type PublishSchedule,
} from '../../../../packages/contracts/src/operations';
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
const PendingRequestSchema = z.discriminatedUnion('kind', [
  z.object({
    kind: z.literal('create'),
    contentId: z.uuid(),
    body: SchedulePublishInputSchema,
  }),
  z.object({
    kind: z.literal('reschedule'),
    contentId: z.uuid(),
    scheduleId: z.uuid(),
    body: SchedulePublishInputSchema.pick({
      operationId: true,
      scheduledAt: true,
      reason: true,
    }).extend({ baseRevision: SchedulePublishInputSchema.shape.revision }),
  }),
]);
type PendingRequest = z.infer<typeof PendingRequestSchema>;
const pending = ref<PendingRequest | null>(null);
const currentOwner = () =>
  session.value?.accountId || session.value?.username || '';
const pendingPrefix = (owner = currentOwner(), contentId = props.contentId) =>
  `sedge-schedule-pending:${encodeURIComponent(owner)}:${encodeURIComponent(contentId)}:`;
const pendingKey = (request: PendingRequest, owner = currentOwner()) =>
  pendingPrefix(owner, request.contentId) + request.body.operationId;
let version = 0;
function restorePending() {
  pending.value = null;
  if (!currentOwner()) return false;
  try {
    const prefix = pendingPrefix();
    for (let index = 0; index < localStorage.length; index++) {
      const key = localStorage.key(index);
      if (!key?.startsWith(prefix)) continue;
      const parsed = PendingRequestSchema.safeParse(
        JSON.parse(localStorage.getItem(key) || 'null'),
      );
      if (
        parsed.success &&
        parsed.data.contentId === props.contentId &&
        key === pendingKey(parsed.data) &&
        (parsed.data.kind !== 'create' ||
          parsed.data.body.contentId === props.contentId)
      ) {
        pending.value = parsed.data;
        break;
      }
    }
    return true;
  } catch {
    error.value = new Error(
      '无法读取待核对的发布计划，请允许浏览器保存网站数据后重试。',
    );
    return false;
  }
}
async function load() {
  const v = ++version;
  targetsReady.value = false;
  if (!restorePending()) return;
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
    !currentOwner() ||
    (kind === 'cancel' && pending.value) ||
    (!pending.value && !targetsReady.value) ||
    (kind === 'create' && !pending.value && props.disabled)
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  const operationVersion = version,
    owner = currentOwner();
  try {
    if (kind === 'cancel') {
      await send(`/admin/publish-schedules/${row!.id}`, 'DELETE', {
        baseRevision: row!.revision,
      });
      if (operationVersion !== version || currentOwner() !== owner) return;
      message.value = '发布计划已取消';
    } else {
      let request = pending.value;
      if (!request) {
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
        request = JSON.parse(
          JSON.stringify({
            kind,
            contentId: props.contentId,
            ...(kind === 'reschedule' ? { scheduleId: row!.id } : {}),
            body: { ...input, operationId: crypto.randomUUID() },
          }),
        ) as PendingRequest;
      }
      // Persist each operation separately so refreshing or another tab cannot
      // replace an unknown request with a newly scheduled publication.
      try {
        localStorage.setItem(
          pendingKey(request, owner),
          JSON.stringify(request),
        );
      } catch {
        throw new Error(
          '浏览器无法保存待核对的计划，请允许保存网站数据后重试。',
        );
      }
      pending.value = request;
      await send(
        request.kind === 'create'
          ? '/admin/publish-schedules'
          : `/admin/publish-schedules/${request.scheduleId}/reschedule`,
        'POST',
        request.body,
      );
      localStorage.removeItem(pendingKey(request, owner));
      if (operationVersion !== version || currentOwner() !== owner) return;
      pending.value = null;
      publishReason.value = '';
      message.value =
        request.kind === 'create' ? '发布计划已保存' : '已重新安排原修订';
    }
    await load();
  } catch (e) {
    if (operationVersion !== version || currentOwner() !== owner) return;
    error.value = e;
    if (
      e instanceof ApiFailure &&
      e.status >= 400 &&
      e.status < 500 &&
      pending.value
    ) {
      try {
        localStorage.removeItem(pendingKey(pending.value, owner));
        pending.value = null;
      } catch {}
    }
  } finally {
    if (operationVersion === version || currentOwner() === owner)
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
    <div v-if="pending" class="notice" role="status">
      <p>
        上次安排的发布计划还未核对（{{
          dateText(pending.body.scheduledAt)
        }}）。先核对这次操作，再安排其他时间。
      </p>
      <button type="button" :disabled="busy" @click="action(pending.kind)">
        核对并重试发布计划
      </button>
    </div>
    <button v-if="error" type="button" :disabled="busy" @click="load">
      刷新发布计划
    </button>
    <PublishReason
      v-if="permissions.override"
      v-model="publishReason"
      :disabled="busy || !!pending"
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
          :disabled="busy || !!pending"
      /></label>
      <fieldset v-if="targets.length">
        <legend>发布到</legend>
        <label v-for="target in targets" :key="target" class="target"
          ><input
            v-model="selected"
            type="checkbox"
            :value="target"
            :disabled="busy || !!pending"
          />{{ target }}</label
        >
      </fieldset>
      <p v-if="!selected.length" class="muted">
        本次仅生成站点文件，不会部署到线上。
      </p>
      <button
        type="submit"
        :disabled="
          busy ||
          !!pending ||
          disabled ||
          !targetsReady ||
          !contentId ||
          !scheduledAt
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
          :disabled="busy || !!pending"
          @click="action('cancel', item)"
        >
          取消计划</button
        ><button
          v-if="item.state === 'failed' || item.state === 'cancelled'"
          :disabled="busy || !!pending || !scheduledAt"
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

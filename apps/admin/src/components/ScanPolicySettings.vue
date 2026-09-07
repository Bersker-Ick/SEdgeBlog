<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue';
import { ScanPolicyInputSchema, type ScanPolicy } from '@sedge/contracts';
import { api, ApiFailure, send, session } from '../api';
import ErrorMessage from './ErrorMessage.vue';

type Change = { operationId: string; baseRevision: number; enabled: boolean };
const policy = ref<ScanPolicy | null>(null),
  enabled = ref(false),
  loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null),
  notice = ref(''),
  unconfirmed = ref(false),
  pending = ref<Change | null>(null);
const owner = computed(() => session.value?.role === 'owner');
const dirty = computed(
  () => !!policy.value && enabled.value !== policy.value.enabled,
);
let generation = 0;
const storageKey = () =>
  `sedge:scan-policy:${session.value?.accountId || session.value?.username || ''}`;
function remember(change: Change | null) {
  pending.value = change;
  try {
    if (change) sessionStorage.setItem(storageKey(), JSON.stringify(change));
    else sessionStorage.removeItem(storageKey());
  } catch {
    /* A blocked browser store does not prevent server state checks. */
  }
}
function previous(): Change | null {
  try {
    const raw = sessionStorage.getItem(storageKey());
    const parsed = raw && ScanPolicyInputSchema.safeParse(JSON.parse(raw));
    return parsed && parsed.success ? parsed.data : null;
  } catch {
    return null;
  }
}
async function load() {
  const attempt = ++generation;
  loading.value = true;
  error.value = null;
  try {
    const current = await api<ScanPolicy>('/admin/scan-policy');
    if (attempt !== generation) return;
    policy.value = current;
    unconfirmed.value = false;
    const change = owner.value ? previous() : null;
    if (change && change.baseRevision === current.revision) {
      pending.value = change;
      enabled.value = change.enabled;
      notice.value = '上次修改尚未保存，可继续提交。';
    } else {
      remember(null);
      enabled.value = current.enabled;
      notice.value = '';
    }
  } catch (e) {
    if (attempt === generation) error.value = e;
  } finally {
    if (attempt === generation) loading.value = false;
  }
}
async function save() {
  if (
    !policy.value ||
    !owner.value ||
    !dirty.value ||
    busy.value ||
    unconfirmed.value
  )
    return;
  const attempt = generation;
  const current = policy.value;
  const change =
    pending.value?.baseRevision === current.revision &&
    pending.value.enabled === enabled.value
      ? pending.value
      : {
          operationId: crypto.randomUUID(),
          baseRevision: current.revision,
          enabled: enabled.value,
        };
  const parsed = ScanPolicyInputSchema.safeParse(change);
  if (!parsed.success) {
    error.value = new ApiFailure(
      400,
      'VALIDATION',
      '请重新读取附件检查设置后重试。',
    );
    return;
  }
  remember(parsed.data);
  busy.value = true;
  error.value = null;
  notice.value = '';
  try {
    const saved = await send<ScanPolicy>(
      '/admin/scan-policy',
      'PATCH',
      parsed.data,
    );
    if (attempt !== generation) return;
    policy.value = saved;
    enabled.value = saved.enabled;
    remember(null);
    notice.value = saved.enabled
      ? '尚未交付的附件将执行病毒检查。'
      : '新附件将跳过病毒检查；正在处理的附件可在素材详情中按当前设置重试。';
  } catch (e) {
    if (attempt !== generation) return;
    error.value = e;
    if (
      e instanceof ApiFailure &&
      (e.code === 'SCAN_POLICY_CONFLICT' || e.code === 'OPERATION_CONFLICT')
    ) {
      remember(null);
      unconfirmed.value = true;
    } else if (e instanceof ApiFailure && (e.status === 0 || e.status >= 500)) {
      unconfirmed.value = true;
    }
  } finally {
    if (attempt === generation) busy.value = false;
  }
}
watch(
  session,
  () => {
    generation++;
    policy.value = null;
    pending.value = null;
    notice.value = '';
    error.value = null;
    busy.value = false;
    unconfirmed.value = false;
    if (session.value) void load();
  },
  { immediate: true },
);
onBeforeUnmount(() => {
  generation++;
});
</script>

<template>
  <section
    class="form-section scan-policy-section"
    aria-labelledby="scan-policy-title"
  >
    <h2 id="scan-policy-title">附件病毒检查</h2>
    <p v-if="loading" role="status">正在读取附件检查设置…</p>
    <ErrorMessage :error="error" />
    <p v-if="notice" role="status">{{ notice }}</p>
    <form v-if="policy" @submit.prevent="save">
      <label class="checkbox-label">
        <input
          v-model="enabled"
          type="checkbox"
          :disabled="!owner || loading || busy || unconfirmed"
          aria-describedby="scan-policy-help"
        />
        对新附件执行病毒检查
      </label>
      <p id="scan-policy-help" class="muted">
        {{
          enabled
            ? '音频、视频和 PDF 需等待病毒检查通过后才可使用。'
            : '新附件将跳过病毒检查，仍会检查文件类型和格式。'
        }}
        已开始的上传保持原有检查要求。
      </p>
      <p v-if="!owner" class="muted">只有站点所有者可以修改此设置。</p>
      <div class="actions">
        <button
          v-if="owner"
          type="submit"
          :disabled="busy || loading || !dirty || unconfirmed"
        >
          {{ busy ? '正在保存…' : '保存附件检查设置' }}
        </button>
        <button type="button" :disabled="busy || loading" @click="load">
          重新读取当前设置
        </button>
      </div>
    </form>
    <button v-else-if="!loading" type="button" @click="load">
      重新读取附件检查设置
    </button>
  </section>
</template>

<style scoped>
.scan-policy-section {
  margin-top: 2rem;
}
.scan-policy-section .checkbox-label {
  min-height: 44px;
}
.scan-policy-section .actions {
  flex-wrap: wrap;
}
</style>

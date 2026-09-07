<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue';
import { AssetRescanInputSchema, type AssetItem, type AssetJob, type ScanPolicy } from '@sedge/contracts';
import { api, ApiFailure, send, session } from '../api';
import ErrorMessage from './ErrorMessage.vue';
const props = defineProps<{ asset: AssetItem; jobs: AssetJob[] }>();
const emit = defineEmits<{ changed: [] }>();
type Input = { operationId: string; baseRevision: number; basePolicyRevision: number };
type Pending = { sourceId: string; kind: 'rescan' | 'retry'; jobId?: string; input: Input };
type ScanJob = { id: string; sourceId: string; state: 'queued' | 'scanning' | 'clean' | 'rejected' | 'unavailable' | 'failed' | 'cancelled'; error?: string | null };
const policy = ref<ScanPolicy>(), busy = ref(false), error = ref<unknown>(), pending = ref<Pending>(), scan = ref<ScanJob>(), notice = ref('');
let generation = 0, timer: ReturnType<typeof setTimeout> | undefined;
const owner = computed(() => session.value?.role === 'owner');
const checking = computed(() => scan.value?.state === 'queued' || scan.value?.state === 'scanning');
const canRescan = computed(() => owner.value && policy.value?.enabled && !checking.value && !busy.value && props.asset.scanState !== 'pending' && props.asset.versions.some(v => v.state === 'ready'));
const retryJobs = computed(() => owner.value && policy.value && !policy.value.enabled && props.asset.scanState !== 'rejected' ? props.jobs.filter(job => ['failed', 'scanning'].includes(job.state)) : []);
const scanText = computed(() => ({ pending: '等待病毒检查', clean: '最近一次病毒检查通过。', rejected: '病毒检查发现问题，已阻止继续使用此附件。已发布的副本需要站长另行处理。', unavailable: '病毒检查未完成。', 'not-required': '此类素材无需病毒检查。', 'skipped-policy': '上传时未启用病毒检查。' }[props.asset.scanState]));
const jobText: Record<ScanJob['state'], string> = { queued: '等待重新检查', scanning: '正在检查附件', clean: '重新检查通过', rejected: '检查发现问题，已阻止继续使用', unavailable: '检查服务暂不可用，请恢复服务后重新检查', failed: '此次检查未完成，请核对后重新检查', cancelled: '此次检查已取消' };
function key() { return `sedge:asset-scan:${session.value?.accountId || session.value?.username}:${props.asset.id}`; }
function remember(value?: Pending) {
  pending.value = value;
  try { value ? sessionStorage.setItem(key(), JSON.stringify(value)) : sessionStorage.removeItem(key()); } catch { /* Same-tab retries still preserve their operation identity. */ }
}
async function load() {
  const turn = ++generation;
  clearTimeout(timer);
  busy.value = false; error.value = undefined; scan.value = undefined; notice.value = ''; policy.value = undefined;
  pending.value = undefined;
  if (!owner.value) return;
  try {
    const raw = sessionStorage.getItem(key());
    if (raw) {
      const value = JSON.parse(raw) as Pending;
      if (value.sourceId === props.asset.id && (value.kind === 'rescan' || value.kind === 'retry') && AssetRescanInputSchema.safeParse(value.input).success && (value.kind !== 'retry' || typeof value.jobId === 'string')) pending.value = value;
    }
  } catch { /* Ignore invalid recovery data. */ }
  try {
    const result = await api<ScanPolicy>('/admin/scan-policy');
    if (turn === generation) {
      policy.value = result;
      if (props.asset.rescanJobId) await pollJob(props.asset.rescanJobId, turn, false);
    }
  } catch (e) { if (turn === generation) error.value = e; }
}
async function pollJob(id: string, turn: number, refresh = true) {
  try {
    const result = await api<ScanJob>(`/admin/asset-rescans/${encodeURIComponent(id)}`);
    if (turn !== generation) return;
    scan.value = result;
    if (result.state === 'queued' || result.state === 'scanning') timer = setTimeout(() => void pollJob(id, turn, true), 1500);
    else { remember(); if (refresh) emit('changed'); }
  } catch (e) { if (turn === generation) { error.value = e; notice.value = '检查状态尚未确认，可继续核对原操作。'; } }
}
async function submit(kind: Pending['kind'], jobId?: string) {
  if (!owner.value || !policy.value || busy.value) return;
  const change = pending.value || { sourceId: props.asset.id, kind, jobId, input: { operationId: crypto.randomUUID(), baseRevision: props.asset.revision, basePolicyRevision: policy.value.revision } };
  remember(change);
  const turn = generation;
  busy.value = true; error.value = undefined; notice.value = '';
  try {
    if (change.kind === 'rescan') {
      const result = await send<ScanJob>(`/admin/assets/${encodeURIComponent(change.sourceId)}/rescan`, 'POST', change.input);
      if (turn !== generation) return;
      scan.value = result;
      await pollJob(result.id, turn);
    } else {
      await send<AssetJob>(`/admin/assets/jobs/${encodeURIComponent(change.jobId!)}/retry-scan-policy`, 'POST', change.input);
      if (turn !== generation) return;
      remember(); notice.value = '已按当前检查设置重新排队。'; emit('changed');
    }
  } catch (e) {
    if (turn !== generation) return;
    error.value = e; notice.value = '操作结果尚未确认，请先核对原操作。';
    if (e instanceof ApiFailure && (e.status === 409 || e.status === 400)) {
      remember(); emit('changed'); notice.value = '附件或检查设置已变化，请读取当前状态后重试。';
      try { const current = await api<ScanPolicy>('/admin/scan-policy'); if (turn === generation) policy.value = current; } catch { /* Keep the original actionable error. */ }
    }
  } finally { if (turn === generation) busy.value = false; }
}
watch(() => [props.asset.id, session.value?.accountId, session.value?.role], () => void load(), { immediate: true });
onBeforeUnmount(() => { generation++; clearTimeout(timer); });
</script>
<template>
  <section aria-label="附件检查" class="asset-scan-controls">
    <p v-if="scanText" :role="asset.scanState === 'rejected' ? 'alert' : undefined">{{ scanText }}</p>
    <template v-if="owner">
      <ErrorMessage :error="error" />
      <p v-if="notice" role="status">{{ notice }}</p>
      <p v-if="scan" role="status">{{ jobText[scan.state] }}</p>
      <details v-if="scan?.error"><summary>检查详情</summary><p>{{ scan.error }}</p></details>
      <button v-if="pending" :disabled="busy || (checking && !error)" @click="submit(pending.kind, pending.jobId)">核对原检查操作</button>
      <template v-else>
        <button v-if="policy?.enabled" :disabled="!canRescan" @click="submit('rescan')">重新检查此附件</button>
        <p v-else-if="policy">需要重新检查旧附件时，可先在<a href="/admin/settings">站点设置</a>启用病毒检查。</p>
        <button v-for="job in retryJobs" :key="job.id" :disabled="busy" @click="submit('retry', job.id)">按当前检查设置重新处理</button>
      </template>
    </template>
  </section>
</template>
<style scoped>
.asset-scan-controls { border-top: 1px solid var(--line, #dce1db); padding-top: 12px; margin-top: 12px; }
.asset-scan-controls p { margin: 8px 0; }
</style>

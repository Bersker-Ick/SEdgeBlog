<script setup lang="ts">
import { computed, ref, watch, onMounted, onUnmounted, useId } from 'vue';
import type {
  StoragePolicyPage,
  StoragePolicyView,
} from '../../../../packages/contracts/src/storage';
import type { AssetKind } from '../../../../packages/contracts/src/assets';
import { api, session } from '../api';
import {
  initialStoragePolicy,
  usableStoragePolicies,
  storageSelectionDescription,
} from '../storage';
import ErrorMessage from './ErrorMessage.vue';
const props = withDefaults(
  defineProps<{
    modelValue?: string;
    kind?: AssetKind;
    disabled?: boolean;
    label?: string;
    excludeId?: string;
    showHint?: boolean;
  }>(),
  { modelValue: '', disabled: false, label: '保存到', showHint: true },
);
const emit = defineEmits<{
  'update:modelValue': [id: string];
  change: [policy: StoragePolicyView | null];
  ready: [ready: boolean];
}>();
const page = ref<StoragePolicyPage | null>(null),
  loading = ref(false),
  error = ref<unknown>(null),
  id = useId();
let generation = 0,
  disposed = false;
const choices = computed(() =>
  page.value
    ? usableStoragePolicies(page.value, props.kind, props.excludeId)
    : [],
);
const selected = computed(
  () => choices.value.find((item) => item.id === props.modelValue) || null,
);
const hint = computed(() => storageSelectionDescription(selected.value));
function select(value: string) {
  emit('update:modelValue', value);
}
function reconcileSelection() {
  if (!page.value) return;
  if (!choices.value.some((item) => item.id === props.modelValue))
    select(initialStoragePolicy(page.value, props.kind, props.excludeId));
}
async function load() {
  const turn = ++generation,
    account = session.value?.accountId || session.value?.username;
  loading.value = true;
  error.value = null;
  emit('ready', false);
  try {
    const value = await api<StoragePolicyPage>('/admin/storage-policies');
    if (
      disposed ||
      turn !== generation ||
      account !== (session.value?.accountId || session.value?.username)
    )
      return;
    page.value = value;
    reconcileSelection();
  } catch (e) {
    if (turn === generation && !disposed) {
      error.value = e;
      page.value = null;
      emit('change', null);
    }
  } finally {
    if (turn === generation && !disposed) loading.value = false;
  }
}
watch([selected, loading], () => {
  emit('change', selected.value);
  emit('ready', !!selected.value && !loading.value);
});
watch(() => [props.kind, props.excludeId], reconcileSelection);
watch(
  () => session.value?.accountId || session.value?.username,
  () => {
    generation++;
    page.value = null;
    select('');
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
  <div class="storage-select">
    <label :for="id">{{ label }}</label>
    <div class="storage-control">
      <select
        :id="id"
        :value="modelValue"
        :disabled="disabled || loading || !choices.length"
        :aria-describedby="hint && showHint ? `${id}-hint` : undefined"
        @change="select(($event.target as HTMLSelectElement).value)"
      >
        <option v-if="!choices.length" value="">
          {{ loading ? '正在读取存储位置…' : '没有可用存储位置' }}
        </option>
        <option v-for="item in choices" :key="item.id" :value="item.id">
          {{ item.name }}{{ item.isDefault ? '（默认）' : '' }}
        </option>
      </select>
      <button
        v-if="error"
        type="button"
        :disabled="loading || disabled"
        @click="load"
      >
        重新读取
      </button>
    </div>
    <p v-if="hint && showHint" :id="`${id}-hint`" class="storage-hint">
      {{ hint }}
    </p>
    <p v-if="page && !choices.length" class="storage-hint">
      {{
        excludeId ? '没有其他可用位置。' : '当前没有适合此类文件的存储位置。'
      }}
      <RouterLink v-if="page.canManage" to="/storage">管理存储位置</RouterLink
      ><span v-else>请联系管理员。</span>
    </p>
    <ErrorMessage :error="error" />
  </div>
</template>
<style scoped>
.storage-select {
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
  min-width: min(100%, 13rem);
}
.storage-control {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem;
}
select {
  width: 100%;
  min-height: 44px;
}
.storage-hint {
  margin: 0;
  max-width: 40rem;
  color: var(--muted);
  font-size: 0.875rem;
  line-height: 1.6;
}
</style>

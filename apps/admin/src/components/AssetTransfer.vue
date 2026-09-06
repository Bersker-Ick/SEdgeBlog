<script setup lang="ts">
import { ref, watch } from 'vue';
import type {
  AssetItem,
  AssetVersion,
  AssetJob,
} from '../../../../packages/contracts/src/assets';
import { send, session } from '../api';
import StorageSelect from './StorageSelect.vue';
import ErrorMessage from './ErrorMessage.vue';
const props = defineProps<{
  asset: AssetItem;
  version: AssetVersion;
  disabled?: boolean;
}>();
const emit = defineEmits<{ started: [job: AssetJob] }>();
const expanded = ref(false),
  storagePolicyId = ref(''),
  ready = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
let pending: { key: string; id: string } | undefined;
async function transfer() {
  if (
    !ready.value ||
    !storagePolicyId.value ||
    busy.value ||
    !props.asset.canEdit ||
    props.version.state !== 'ready'
  )
    return;
  busy.value = true;
  error.value = null;
  const account = session.value?.accountId,
    source = props.asset.id,
    version = props.version.id,
    target = storagePolicyId.value;
  try {
    const key = `${source}:${version}:${target}`;
    if (pending?.key !== key) pending = { key, id: crypto.randomUUID() };
    const job = await send<AssetJob>(
      `/admin/assets/${source}/versions/${version}/transfer`,
      'POST',
      { operationId: pending.id, storagePolicyId: target },
    );
    if (
      account !== session.value?.accountId ||
      source !== props.asset.id ||
      version !== props.version.id
    )
      return;
    pending = undefined;
    expanded.value = false;
    emit('started', job);
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
watch(
  () => [props.asset.id, props.version.id],
  () => {
    expanded.value = false;
    pending = undefined;
    error.value = null;
  },
);
</script>
<template>
  <section class="asset-transfer" aria-label="转存素材">
    <button
      type="button"
      :disabled="disabled || busy || version.state !== 'ready'"
      :aria-expanded="expanded"
      @click="expanded = !expanded"
    >
      {{ expanded ? '收起转存' : '转存到其他位置' }}
    </button>
    <form v-if="expanded" @submit.prevent="transfer">
      <p>
        转存会生成可选择的新版本。完成后，在文章中选择新版本并保存，再重新发布；已有文章和旧地址保留。
      </p>
      <StorageSelect
        v-model="storagePolicyId"
        :kind="asset.kind"
        :disabled="busy || disabled"
        label="目标位置"
        @ready="ready = $event"
      /><ErrorMessage :error="error" /><button
        class="primary"
        :disabled="!ready || busy || disabled"
      >
        {{ busy ? '正在创建转存任务…' : '开始转存' }}
      </button>
    </form>
  </section>
</template>
<style scoped>
.asset-transfer {
  margin: 1rem 0;
}
.asset-transfer form {
  border-top: 1px solid var(--line);
  margin-top: 0.8rem;
  padding-top: 0.6rem;
  max-width: 40rem;
}
.asset-transfer p {
  font-size: 0.875rem;
  line-height: 1.65;
  color: var(--muted);
}
.asset-transfer form > button {
  margin-top: 0.8rem;
}
</style>

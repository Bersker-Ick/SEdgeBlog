<script setup lang="ts">
import { ref, onMounted, onUnmounted, computed } from 'vue';
import type { StoragePolicyView } from '../../../../packages/contracts/src/storage';
import StorageSelect from './StorageSelect.vue';
import type { AssetKind } from '../../../../packages/contracts/src/assets';
import {
  transferAsset,
  pendingAssets,
  refreshAssetUpload,
  forgetAssetUpload,
  type PendingAssetUpload,
  type AssetTransferProgress,
} from '../asset-upload';
import { send, sizeText, ApiFailure } from '../api';
import ErrorMessage from './ErrorMessage.vue';
const props = withDefaults(
  defineProps<{ kinds?: AssetKind[]; attachmentsEnabled?: boolean }>(),
  {
    kinds: () => ['image', 'audio', 'video', 'pdf'],
    attachmentsEnabled: false,
  },
);
const emit = defineEmits<{ change: [] }>();
const records = ref<PendingAssetUpload[]>([]),
  error = ref<unknown>(null),
  busy = ref(false),
  active = ref(''),
  progress = ref<AssetTransferProgress | null>(null),
  input = ref<HTMLInputElement | null>(null),
  message = ref('');
const resume = ref<PendingAssetUpload>();
const storagePolicyId = ref(''),
  storageReady = ref(false),
  storage = ref<StoragePolicyView | null>(null);
let controller: AbortController | undefined;
const accept = computed(() =>
  resume.value
    ? resume.value.mime
    : props.kinds
        .filter((kind) => storage.value?.allowedKinds.includes(kind))
        .flatMap((kind) =>
          kind === 'image'
            ? ['image/png', 'image/jpeg', 'image/gif', 'image/webp']
            : !props.attachmentsEnabled
              ? []
              : kind === 'audio'
                ? ['audio/mpeg', 'audio/mp4', 'audio/x-m4a', 'audio/ogg']
                : kind === 'video'
                  ? ['video/mp4', 'video/webm']
                  : ['application/pdf'],
        )
        .join(','),
);
function load() {
  try {
    records.value = pendingAssets();
  } catch (e) {
    error.value = e;
  }
}
onMounted(load);
onUnmounted(() => controller?.abort());
function choose(record?: PendingAssetUpload) {
  resume.value = record;
  input.value?.click();
}
async function selected(event: Event) {
  const files = Array.from((event.target as HTMLInputElement).files || []);
  (event.target as HTMLInputElement).value = '';
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    for (const file of files) {
      controller = new AbortController();
      active.value = file.name;
      await transferAsset(file, {
        record: resume.value,
        storagePolicyId: storagePolicyId.value,
        signal: controller.signal,
        onProgress: (value) => (progress.value = value),
      });
      resume.value = undefined;
      load();
      emit('change');
    }
    message.value =
      storage.value?.driver === 'local-bundle'
        ? '文件已接收，处理完成后可用于写作；文章发布时将随站部署'
        : '文件已接收，处理完成后即可使用';
  } catch (e) {
    error.value = e;
    load();
    emit('change');
  } finally {
    busy.value = false;
    active.value = '';
    progress.value = null;
    resume.value = undefined;
  }
}
async function refresh() {
  error.value = null;
  for (const record of records.value) {
    try {
      await refreshAssetUpload(record);
    } catch (e) {
      error.value = e;
    }
  }
  load();
}
async function discard(record: PendingAssetUpload) {
  busy.value = true;
  error.value = null;
  try {
    await send(`/admin/assets/uploads/${record.id}`, 'DELETE');
    forgetAssetUpload(record);
    load();
    emit('change');
  } catch (e) {
    if (e instanceof ApiFailure && e.status === 404) {
      forgetAssetUpload(record);
      load();
    } else error.value = e;
  } finally {
    busy.value = false;
  }
}
const phase = {
  hashing: '核对文件',
  uploading: '正在上传',
  checking: '正在提交检查',
};
defineExpose({ refresh });
</script>
<template>
  <section class="asset-upload" aria-label="上传素材">
    <ErrorMessage :error="error" />
    <StorageSelect
      v-model="storagePolicyId"
      :disabled="busy"
      @ready="storageReady = $event"
      @change="storage = $event"
    />
    <div class="upload-actions">
      <button
        class="primary"
        :disabled="busy || !accept || !storageReady"
        @click="choose()"
      >
        上传素材</button
      ><button v-if="busy" @click="controller?.abort()">暂停上传</button
      ><button v-if="records.length" :disabled="busy" @click="refresh">
        核对上传状态</button
      ><input
        ref="input"
        type="file"
        :accept="accept"
        :multiple="!resume"
        hidden
        @change="selected"
      />
    </div>
    <p class="muted">
      用于公开文章的素材；请勿上传保密文件。图片 15 MB，音频 50 MB，视频 200
      MB，PDF 30 MB。
    </p>
    <p
      v-if="!attachmentsEnabled && kinds.some((k) => k !== 'image')"
      class="muted"
    >
      附件上传尚未启用，请联系管理员配置检查组件。
    </p>
    <div v-if="progress" role="status">
      <p>{{ active }} · {{ phase[progress.phase] }} {{ progress.percent }}%</p>
      <progress
        :value="progress.percent"
        max="100"
        :aria-label="phase[progress.phase]"
      />
    </div>
    <p v-if="message" role="status">{{ message }}</p>
    <ul v-if="records.length" class="pending">
      <li v-for="record in records" :key="record.id">
        <div>
          <strong>{{ record.name }}</strong
          ><span>{{ sizeText(record.size) }}</span>
          <p v-if="record.error">{{ record.error }}</p>
          <p v-else class="muted">
            {{
              ['processing', 'scanning', 'uploading'].includes(record.state)
                ? '文件已接收，等待处理完成'
                : '重新选择原文件后可继续上传；已接收的分片会保留。'
            }}
          </p>
        </div>
        <div class="upload-actions">
          <button
            v-if="
              !['processing', 'scanning', 'uploading', 'unknown'].includes(
                record.state,
              )
            "
            :disabled="busy"
            @click="choose(record)"
          >
            选择原文件继续</button
          ><button
            v-if="
              ['receiving', 'paused', 'failed', 'cancelled'].includes(
                record.state,
              )
            "
            :disabled="busy"
            @click="discard(record)"
          >
            取消上传
          </button>
        </div>
      </li>
    </ul>
  </section>
</template>
<style scoped>
.asset-upload > .storage-select {
  margin-bottom: 0.8rem;
  max-width: 38rem;
}
.upload-actions {
  display: flex;
  gap: 0.6rem;
  flex-wrap: wrap;
}
.muted {
  color: var(--muted);
  font-size: 0.875rem;
  line-height: 1.6;
}
.pending {
  list-style: none;
  padding: 0;
}
.pending li {
  display: flex;
  justify-content: space-between;
  gap: 1rem;
  border-top: 1px solid var(--line);
  padding: 0.8rem 0;
}
.pending span {
  display: block;
  color: var(--muted);
  font-size: 0.875rem;
}
.pending p {
  margin: 0.3rem 0;
  font-size: 0.875rem;
}
.pending button {
  align-self: start;
}
progress {
  width: min(100%, 30rem);
  height: 1rem;
  accent-color: var(--accent);
}
@media (max-width: 650px) {
  .pending li {
    flex-direction: column;
  }
}
</style>

<script setup lang="ts">
import { ref, onMounted, onUnmounted, watch } from 'vue';
import type {
  MediaItem,
  MediaPage,
  MediaGroup,
  MediaReference,
} from '@sedge/contracts';
export type { MediaItem } from '@sedge/contracts';
import { api, send, sizeText, dateText, session } from '../api';
import {
  uploadMediaFile,
  retryMediaUpload,
  listPendingMediaUploads,
  discardMediaUpload,
  onMediaUploadsChanged,
  type StoredMediaUpload,
  type MediaUploadProgress,
} from '../media-upload';
import ErrorMessage from './ErrorMessage.vue';
import StorageSelect from './StorageSelect.vue';
import { isBundledMedia } from '../storage';
const props = defineProps<{
  selectable?: boolean;
  delegateUploads?: boolean;
  storagePolicyId?: string;
}>();
const emit = defineEmits<{
  select: [item: MediaItem];
  files: [files: File[], storagePolicyId?: string];
  'update:storagePolicyId': [id: string];
}>();
const chosenStorage = ref(props.storagePolicyId || ''),
  storageReady = ref(false);
watch(
  () => props.storagePolicyId,
  (value) => {
    if (value !== undefined) chosenStorage.value = value;
  },
);
watch(chosenStorage, (value) => emit('update:storagePolicyId', value));
const items = ref<MediaItem[]>([]),
  groups = ref<MediaGroup[]>([]),
  queue = ref<StoredMediaUpload[]>([]),
  busy = ref(false),
  error = ref<unknown>(null),
  status = ref('');
const q = ref(''),
  group = ref('*'),
  state = ref('active'),
  mime = ref(''),
  page = ref(1),
  totalPages = ref(0),
  total = ref(0),
  selected = ref<string[]>([]),
  bulkGroup = ref('');
const detail = ref<MediaItem | null>(null),
  references = ref<MediaReference[] | null>(null),
  detailBusy = ref(false),
  progress = ref<Record<string, MediaUploadProgress>>({});
const controllers = new Map<string, AbortController>();
const activeUploads = ref<string[]>([]);
let generation = 0,
  disposed = false;
async function refreshQueue() {
  if (!session.value) {
    queue.value = [];
    return;
  }
  try {
    const records = await listPendingMediaUploads();
    if (!disposed) queue.value = records;
  } catch (e) {
    if (!disposed) error.value = e;
  }
}
async function load() {
  const version = ++generation;
  busy.value = true;
  error.value = null;
  try {
    const params = new URLSearchParams({
      q: q.value,
      state: state.value,
      page: String(page.value),
      pageSize: '24',
    });
    if (group.value !== '*') params.set('group', group.value);
    if (mime.value) params.set('mime', mime.value);
    const [result, availableGroups] = await Promise.all([
      api<MediaPage>(`/admin/media/query?${params}`),
      api<MediaGroup[]>('/admin/media/groups'),
    ]);
    if (version !== generation || disposed) return;
    items.value = result.items;
    groups.value = availableGroups;
    total.value = result.total;
    totalPages.value = result.totalPages;
    selected.value = [];
    if (page.value > Math.max(1, result.totalPages)) {
      page.value = Math.max(1, result.totalPages);
      await load();
    }
  } catch (e) {
    if (version === generation) error.value = e;
  } finally {
    if (version === generation) busy.value = false;
  }
}
async function search() {
  page.value = 1;
  await load();
}
async function runUpload(operationId: string, file?: File) {
  const controller = new AbortController();
  controllers.set(operationId, controller);
  activeUploads.value.push(operationId);
  error.value = null;
  try {
    const options = {
      signal: controller.signal,
      onProgress: (value: MediaUploadProgress) => {
        progress.value[operationId] = value;
      },
    };
    const result = file
      ? await uploadMediaFile(file, {
          ...options,
          operationId,
          group: group.value === '*' ? '' : group.value,
          storagePolicyId: chosenStorage.value,
        })
      : await retryMediaUpload(operationId, options);
    status.value = isBundledMedia(result)
      ? `${result.name}已保存，待随站发布`
      : `已上传 ${result.name}`;
    if (props.selectable) emit('select', result);
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    controllers.delete(operationId);
    activeUploads.value = activeUploads.value.filter(
      (id) => id !== operationId,
    );
    delete progress.value[operationId];
    await refreshQueue();
  }
}
async function uploadFiles(files: FileList | File[] | null) {
  if (!files) return;
  if (!storageReady.value || !chosenStorage.value) {
    error.value = new Error('请先选择可用的存储位置');
    return;
  }
  const selectedFiles = Array.from(files);
  if (props.delegateUploads) {
    emit('files', selectedFiles, chosenStorage.value);
    return;
  }
  for (const file of props.selectable
    ? selectedFiles.slice(0, 1)
    : selectedFiles) {
    if (disposed) break;
    await runUpload(crypto.randomUUID(), file);
  }
}
function choose(event: Event) {
  const input = event.target as HTMLInputElement;
  const files = Array.from(input.files || []);
  input.value = '';
  void uploadFiles(files);
}
function drop(event: DragEvent) {
  event.preventDefault();
  void uploadFiles(event.dataTransfer?.files || null);
}
async function removePending(id: string) {
  try {
    await discardMediaUpload(id);
    await refreshQueue();
  } catch (e) {
    error.value = e;
  }
}
async function copy(item: MediaItem) {
  try {
    await navigator.clipboard.writeText(item.url);
    status.value = '图片地址已复制';
  } catch {
    status.value = '请在图片详情中复制地址';
  }
}
function openDetail(item: MediaItem) {
  detail.value = { ...item };
  references.value = null;
}
async function saveDetail() {
  if (!detail.value) return;
  detailBusy.value = true;
  error.value = null;
  try {
    const item = detail.value;
    detail.value = await send<MediaItem>(`/admin/media/${item.id}`, 'PATCH', {
      baseRevision: item.revision,
      name: item.name,
      alt: item.alt,
      group: item.group,
    });
    status.value = '图片信息已保存';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    detailBusy.value = false;
  }
}
async function checkReferences() {
  if (!detail.value) return;
  detailBusy.value = true;
  try {
    references.value = await api<MediaReference[]>(
      `/admin/media/${detail.value.id}/references`,
    );
  } catch (e) {
    error.value = e;
  } finally {
    detailBusy.value = false;
  }
}
async function batch(action: 'archive' | 'restore' | 'group') {
  if (!selected.value.length) return;
  busy.value = true;
  error.value = null;
  try {
    await send('/admin/media/batch', 'POST', {
      action,
      selections: items.value
        .filter((item) => selected.value.includes(item.id))
        .map((item) => ({ id: item.id, revision: item.revision })),
      ...(action === 'group' ? { group: bulkGroup.value } : {}),
    });
    status.value =
      action === 'archive'
        ? '所选图片已归档，原地址仍可使用'
        : action === 'restore'
          ? '所选图片已恢复'
          : '分组已更新';
    detail.value = null;
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function toggleAll(event: Event) {
  selected.value = (event.target as HTMLInputElement).checked
    ? items.value.map((item) => item.id)
    : [];
}
let unsubscribe = () => {};
onMounted(() => {
  void load();
  void refreshQueue();
  unsubscribe = onMediaUploadsChanged(() => {
    void refreshQueue();
  });
});
onUnmounted(() => {
  disposed = true;
  generation++;
  unsubscribe();
  for (const controller of controllers.values()) controller.abort();
});
watch(
  () => session.value?.accountId || session.value?.username,
  () => {
    generation++;
    items.value = [];
    queue.value = [];
    detail.value = null;
    selected.value = [];
    for (const controller of controllers.values()) controller.abort();
    if (session.value) {
      void load();
      void refreshQueue();
    }
  },
);
</script>
<template>
  <section class="media-library" @dragover.prevent @drop="drop">
    <StorageSelect
      v-model="chosenStorage"
      kind="image"
      :disabled="activeUploads.length > 0"
      @ready="storageReady = $event"
    />
    <div class="toolbar">
      <label class="upload-control"
        >上传图片<input
          type="file"
          :disabled="!storageReady"
          :multiple="!selectable || delegateUploads"
          accept="image/jpeg,image/png,image/webp,image/gif"
          @change="choose" /></label
      ><button @click="load" :disabled="busy">刷新</button
      ><span class="muted">也可将图片拖到这里，每张最多 15 MB</span>
    </div>
    <form class="media-filters" @submit.prevent="search">
      <label
        >搜索<input
          v-model="q"
          type="search"
          placeholder="名称、替代文本或分组"
          maxlength="200" /></label
      ><label
        >分组<select v-model="group" @change="search">
          <option value="*">所有分组</option>
          <option value="">未分组</option>
          <option
            v-for="entry in groups.filter((entry) => entry.name)"
            :key="entry.name"
            :value="entry.name"
          >
            {{ entry.name }}（{{ entry.count }}）
          </option>
        </select></label
      ><label
        >状态<select v-model="state" @change="search">
          <option value="active">在用</option>
          <option value="archived">已归档</option>
          <option value="all">全部</option>
        </select></label
      ><label
        >格式<select v-model="mime" @change="search">
          <option value="">全部格式</option>
          <option value="image/png">PNG</option>
          <option value="image/jpeg">JPEG</option>
          <option value="image/gif">GIF</option>
          <option value="image/webp">WebP</option>
        </select></label
      ><button :disabled="busy">搜索</button>
    </form>
    <ErrorMessage :error="error" />
    <p v-if="status" role="status">{{ status }}</p>
    <section v-if="queue.length" class="upload-queue" aria-label="待完成上传">
      <h3>待完成上传</h3>
      <ul>
        <li v-for="record in queue" :key="record.operationId">
          <div>
            <strong>{{ record.file?.name || '图片' }}</strong
            ><small>{{ sizeText(record.file?.size || 0) }}</small>
            <p v-if="progress[record.operationId]">
              {{
                progress[record.operationId]?.phase === 'verifying'
                  ? '正在核对图片…'
                  : `正在上传 ${progress[record.operationId]?.percent}%`
              }}
            </p>
            <p v-else>
              {{ record.error || '原文件已保存在此浏览器，可继续上传' }}
            </p>
            <progress
              v-if="progress[record.operationId]"
              max="100"
              :value="progress[record.operationId]?.percent"
            />
          </div>
          <div class="actions">
            <button
              v-if="activeUploads.includes(record.operationId)"
              @click="controllers.get(record.operationId)?.abort()"
            >
              停止等待</button
            ><template v-else
              ><button @click="runUpload(record.operationId)">核对并重试</button
              ><button @click="removePending(record.operationId)">
                移除本机记录
              </button></template
            >
          </div>
        </li>
      </ul>
    </section>
    <div v-if="items.length" class="selection-bar">
      <label
        ><input
          type="checkbox"
          :checked="selected.length === items.length"
          @change="toggleAll"
        />选择本页</label
      ><span>{{ selected.length }} 张已选</span
      ><template v-if="selected.length"
        ><input
          v-model="bulkGroup"
          aria-label="目标分组"
          placeholder="分组名称，留空为未分组"
          maxlength="80"
          list="media-groups"
        /><button :disabled="busy" @click="batch('group')">设置分组</button
        ><button
          v-if="state !== 'archived'"
          :disabled="busy"
          @click="batch('archive')"
        >
          归档</button
        ><button
          v-if="state !== 'active'"
          :disabled="busy"
          @click="batch('restore')"
        >
          恢复
        </button></template
      >
    </div>
    <p v-if="!busy && !error && !items.length" class="empty">
      {{
        q || group !== '*' || state !== 'active' || mime
          ? '没有符合条件的图片，可调整筛选条件。'
          : '还没有图片，上传后可用于正文、封面或主题。'
      }}
    </p>
    <ul class="media-grid">
      <li v-for="item in items" :key="item.id">
        <label class="image-select"
          ><input
            v-model="selected"
            type="checkbox"
            :value="item.id"
            :aria-label="`选择 ${item.name}`" /></label
        ><button class="image-preview" @click="openDetail(item)">
          <img
            :src="item.url"
            :alt="item.alt || item.name"
            loading="lazy"
            referrerpolicy="no-referrer"
          /></button
        ><strong>{{ item.name }}</strong
        ><small
          >{{ sizeText(item.size) }} · {{ item.group || '未分组'
          }}{{ item.archivedAt ? ' · 已归档' : '' }}</small
        >
        <div class="actions">
          <button
            v-if="selectable && !item.archivedAt"
            @click="emit('select', item)"
          >
            选择图片</button
          ><button @click="openDetail(item)">详情</button
          ><button @click="copy(item)">复制地址</button>
        </div>
      </li>
    </ul>
    <nav v-if="totalPages > 1" class="pagination" aria-label="图片分页">
      <button
        :disabled="page <= 1 || busy"
        @click="
          page--;
          load();
        "
      >
        上一页</button
      ><span>{{ page }} / {{ totalPages }} · {{ total }} 张</span
      ><button
        :disabled="page >= totalPages || busy"
        @click="
          page++;
          load();
        "
      >
        下一页
      </button>
    </nav>
    <section v-if="detail" class="media-detail" aria-label="图片详情">
      <div class="detail-title">
        <h3>图片详情</h3>
        <button @click="detail = null">关闭详情</button>
      </div>
      <div class="detail-layout">
        <img
          :src="detail.url"
          :alt="detail.alt || detail.name"
          referrerpolicy="no-referrer"
        />
        <form @submit.prevent="saveDetail">
          <label
            >名称<input v-model="detail.name" required maxlength="240" /></label
          ><label
            >替代文本<textarea
              v-model="detail.alt"
              rows="3"
              maxlength="1000"
              placeholder="描述图片内容，帮助无法看到图片的读者"
            /></label
          ><label
            >分组<input
              v-model="detail.group"
              maxlength="80"
              list="media-groups" /></label
          ><button :disabled="detailBusy">保存图片信息</button
          ><small
            >{{ detail.mime }} · {{ sizeText(detail.size) }} ·
            {{ dateText(detail.createdAt) }}</small
          ><label
            >图片地址<input
              :value="detail.url"
              readonly
              @focus="($event.target as HTMLInputElement).select()"
          /></label>
        </form>
      </div>
      <button :disabled="detailBusy" @click="checkReferences">
        查看使用位置
      </button>
      <div v-if="references !== null">
        <p v-if="!references.length">
          未在内容、发布快照和配置中找到使用记录。
        </p>
        <ul v-else class="references">
          <li v-for="(entry, index) in references" :key="index">
            <a v-if="entry.href" :href="entry.href">{{ entry.label }}</a
            ><span v-else>{{ entry.label }}</span
            ><small
              >{{ entry.revision ? `修订 ${entry.revision} · ` : ''
              }}{{ dateText(entry.createdAt) }}</small
            >
          </li>
        </ul>
        <p class="muted">
          归档只会从在用列表收起图片，已有正文和历史快照仍可使用原地址。
        </p>
      </div>
    </section>
    <datalist id="media-groups">
      <option v-for="entry in groups" :key="entry.name" :value="entry.name" />
    </datalist>
  </section>
</template>
<style scoped>
.media-library {
  min-width: 0;
}
.media-filters {
  display: flex;
  flex-wrap: wrap;
  gap: 0.7rem;
  align-items: end;
  margin: 1rem 0;
}
.media-filters label {
  display: grid;
  gap: 0.3rem;
  min-width: 120px;
}
.media-filters label:first-child {
  flex: 1;
  min-width: 200px;
}
.media-filters input,
.media-filters select {
  width: 100%;
}
.selection-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 0.7rem;
  margin: 1rem 0;
}
.selection-bar label {
  display: flex;
  gap: 0.5rem;
  align-items: center;
}
.selection-bar input[type='checkbox'],
.image-select input {
  width: 1rem;
  height: 1rem;
}
.selection-bar > input {
  max-width: 260px;
}
.media-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(190px, 1fr));
  gap: 1rem;
  list-style: none;
  padding: 0;
}
.media-grid > li {
  position: relative;
  min-width: 0;
  padding: 0.6rem;
  border: 1px solid var(--border, #ddd);
  border-radius: 6px;
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
}
.media-grid strong {
  overflow-wrap: anywhere;
}
.image-select {
  position: absolute;
  top: 1rem;
  left: 1rem;
  z-index: 1;
  background: var(--surface, #fff);
  padding: 0.25rem;
  display: flex;
}
.image-preview {
  padding: 0;
  border: 0;
  border-radius: 3px;
  width: 100%;
  overflow: hidden;
  background: var(--surface-soft, #eee);
}
.image-preview img {
  width: 100%;
  height: 150px;
  object-fit: contain;
  display: block;
}
.actions {
  display: flex;
  gap: 0.4rem;
  flex-wrap: wrap;
}
.actions button {
  font-size: 0.85rem;
}
.upload-queue {
  border-block: 1px solid var(--border, #ddd);
  padding: 1rem 0;
}
.upload-queue ul {
  list-style: none;
  padding: 0;
}
.upload-queue li {
  display: flex;
  gap: 1rem;
  justify-content: space-between;
  padding: 0.7rem 0;
  border-top: 1px solid var(--border, #ddd);
}
.upload-queue p {
  margin: 0.3rem 0;
}
.upload-queue small {
  margin-left: 0.6rem;
}
.upload-queue progress {
  width: min(320px, 100%);
}
.pagination {
  display: flex;
  justify-content: center;
  align-items: center;
  gap: 1rem;
  margin: 1rem 0;
}
.media-detail {
  border-top: 2px solid var(--border, #ddd);
  padding-top: 1rem;
  margin-top: 1rem;
}
.detail-title {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.detail-layout {
  display: grid;
  grid-template-columns: minmax(180px, 1fr) minmax(240px, 1fr);
  gap: 1.5rem;
  margin-bottom: 1rem;
}
.detail-layout > img {
  width: 100%;
  max-height: 440px;
  object-fit: contain;
}
.detail-layout form {
  display: grid;
  gap: 0.8rem;
}
.detail-layout label {
  display: grid;
  gap: 0.3rem;
}
.references {
  list-style: none;
  padding: 0;
  max-height: 360px;
  overflow: auto;
}
.references li {
  display: flex;
  gap: 0.7rem;
  justify-content: space-between;
  padding: 0.5rem 0;
}
.references small {
  white-space: nowrap;
}
@media (max-width: 650px) {
  .detail-layout {
    grid-template-columns: 1fr;
  }
  .upload-queue li {
    flex-direction: column;
  }
  .references li {
    display: block;
  }
}
</style>

<script setup lang="ts">
import { ref, computed, onMounted, onUnmounted, watch, nextTick } from 'vue';
import type {
  AssetItem,
  AssetKind,
  AssetPage,
  AssetJob,
} from '@sedge/contracts';
import { api, send, download, sizeText, dateText, session } from '../api';
import AssetUploader from './AssetUploader.vue';
import AssetImageEditor from './AssetImageEditor.vue';
import ErrorMessage from './ErrorMessage.vue';
import AssetTransfer from './AssetTransfer.vue';
import AssetScanControls from './AssetScanControls.vue';
import { isBundledMedia, storageStateText } from '../storage';
const props = withDefaults(
  defineProps<{
    selectable?: boolean;
    kinds?: AssetKind[];
    initialVersionId?: string;
  }>(),
  { selectable: false, kinds: () => ['image', 'audio', 'video', 'pdf'] },
);
const emit = defineEmits<{ select: [asset: AssetItem] }>();
const data = ref<AssetPage | null>(null),
  error = ref<unknown>(null),
  busy = ref(false),
  q = ref(''),
  kind = ref(''),
  state = ref('active'),
  page = ref(1),
  detail = ref<AssetItem | null>(null),
  editing = ref(false),
  saving = ref(false),
  status = ref(''),
  transferJob = ref<AssetJob | null>(null),
  jobs = ref<AssetJob[]>([]),
  chosenVersion = ref(''),
  posterOptions = ref<AssetItem[]>([]),
  poster = ref('');
const form = ref({ name: '', alt: '', group: '' });
const detailPanel = ref<HTMLElement | null>(null);
let returnFocus: HTMLElement | null = null;
let openedVersion = '';
let jobsGeneration = 0,
  detailGeneration = 0;
let generation = 0,
  disposed = false,
  poll: ReturnType<typeof setInterval> | undefined;
const kindLabel: Record<AssetKind, string> = {
  image: '图片',
  audio: '音频',
  video: '视频',
  pdf: 'PDF',
};
const stateLabel: Record<string, string> = {
  receiving: '上传中',
  validating: '检查中',
  processing: '处理中',
  scanning: '安全检查中',
  uploading: '正在保存',
  ready: '可使用',
  failed: '需要处理',
  unknown: '等待核对',
  cancelled: '已取消',
};
const version = computed(
  () =>
    detail.value?.versions.find((v) => v.id === chosenVersion.value) ||
    detail.value?.versions.find((v) => v.state === 'ready'),
);
const previewUrl = computed(
  () => detail.value?.scanState === 'rejected' ? undefined :
    version.value?.variants.find((v) => v.role === 'original')?.url ||
    detail.value?.url,
);
const canSelect = computed(
  () =>
    !!detail.value &&
    !detail.value.archived &&
    detail.value.scanState !== 'rejected' &&
    (detail.value.legacy || version.value?.state === 'ready') &&
    !!previewUrl.value,
);
function thumbnail(asset: AssetItem) {
  return (
    asset.versions
      .find((v) => v.state === 'ready')
      ?.variants.find((v) => v.role === 'preview')?.url || asset.url
  );
}
async function load() {
  const turn = ++generation,
    account = session.value?.accountId;
  busy.value = true;
  error.value = null;
  try {
    const params = new URLSearchParams({
      q: q.value,
      kind: kind.value || props.kinds.join(','),
      state: state.value,
      page: String(page.value),
      pageSize: '24',
    });
    if (props.initialVersionId) params.set('versionId', props.initialVersionId);
    const result = await api<AssetPage>(`/admin/assets?${params}`);
    if (disposed || turn !== generation || account !== session.value?.accountId)
      return;
    data.value = result;
    if (props.initialVersionId && openedVersion !== props.initialVersionId) {
      const target = result.items.find((item) =>
        item.versions.some((v) => v.id === props.initialVersionId),
      );
      if (target) {
        openedVersion = props.initialVersionId;
        await open(target);
        chosenVersion.value = props.initialVersionId;
      }
    }
    if (detail.value && !editing.value) await refreshDetail();
  } catch (e) {
    if (turn === generation && !disposed) error.value = e;
  } finally {
    if (turn === generation) busy.value = false;
  }
}
function search() {
  page.value = 1;
  void load();
}
async function readJobs(asset: AssetItem) {
  const turn = ++jobsGeneration,
    account = session.value?.accountId;
  const settled = await Promise.allSettled(
    asset.versions
      .filter((v) => v.jobId && v.state !== 'ready')
      .map((v) => api<AssetJob>(`/admin/assets/jobs/${v.jobId}`)),
  );
  const result = settled
    .filter(
      (r): r is PromiseFulfilledResult<AssetJob> => r.status === 'fulfilled',
    )
    .map((r) => r.value);
  if (
    detail.value?.id !== asset.id ||
    disposed ||
    turn !== jobsGeneration ||
    account !== session.value?.accountId
  )
    return;
  jobs.value = result;
  if (transferJob.value?.sourceId === asset.id) {
    const current = result.find((job) => job.id === transferJob.value!.id);
    const state = asset.versions.find(
      (version) => version.id === transferJob.value!.versionId,
    )?.state;
    transferJob.value = current || {
      ...transferJob.value,
      state: state || transferJob.value.state,
    };
    transferStatus();
  }
}
function transferStatus() {
  const job = transferJob.value;
  if (!job) return;
  status.value =
    job.state === 'ready'
      ? '转存完成，请选择新版本用于文章。'
      : job.state === 'unknown'
        ? '转存结果待核对，请在下方核对上传结果。'
        : job.state === 'failed'
          ? job.canRetry
            ? '转存失败，可在下方重新处理。'
            : '转存失败，请检查目标位置设置后再次转存。'
          : job.state === 'cancelled'
            ? '转存已取消，可重新选择目标位置开始转存。'
            : '正在转存。完成后可选择新版本，已有文章地址保留。';
}
async function open(asset: AssetItem) {
  returnFocus =
    document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null;
  editing.value = false;
  error.value = null;
  status.value = '';
  transferJob.value = null;
  detail.value = asset;
  chosenVersion.value =
    asset.versions.find((v) => v.state === 'ready')?.id || '';
  form.value = { name: asset.name, alt: asset.alt, group: asset.group };
  jobs.value = [];
  poster.value = '';
  posterOptions.value = [];
  await nextTick();
  detailPanel.value?.focus();
  detailPanel.value?.scrollIntoView({ block: 'start' });
  try {
    await readJobs(asset);
    if (asset.kind === 'video' && asset.canEdit) {
      const images = await api<AssetPage>(
        '/admin/assets?kind=image&pageSize=100',
      );
      if (detail.value?.id === asset.id)
        posterOptions.value = images.items.filter(
          (v) =>
            v.url && (v.legacy || v.versions.some((w) => w.state === 'ready')),
        );
    }
  } catch (e) {
    error.value = e;
  }
}
function close() {
  jobsGeneration++;
  detailGeneration++;
  transferJob.value = null;
  detail.value = null;
  if (returnFocus?.isConnected) returnFocus.focus();
  editing.value = false;
  jobs.value = [];
}
async function refreshDetail() {
  const id = detail.value?.id;
  if (!id || detail.value?.legacy) return;
  const turn = ++detailGeneration,
    account = session.value?.accountId;
  const current = await api<AssetItem>(`/admin/assets/${id}`);
  if (
    detail.value?.id !== id ||
    disposed ||
    turn !== detailGeneration ||
    account !== session.value?.accountId
  )
    return;
  detail.value = current;
  await readJobs(current);
}
async function change(patch: Record<string, unknown>) {
  if (!detail.value) return;
  saving.value = true;
  error.value = null;
  try {
    detail.value = await send<AssetItem>(
      `/admin/assets/${detail.value.id}`,
      'PATCH',
      { baseRevision: detail.value.revision, ...patch },
    );
    status.value = '已保存';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    saving.value = false;
  }
}
async function share() {
  if (!detail.value) return;
  saving.value = true;
  error.value = null;
  try {
    detail.value = await send<AssetItem>(
      `/admin/assets/${detail.value.id}/share`,
      'PATCH',
      { baseRevision: detail.value.revision, shared: !detail.value.shared },
    );
    status.value = detail.value.shared
      ? '团队成员可以选择此素材'
      : '已关闭团队共享';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    saving.value = false;
  }
}
async function action(job: AssetJob, reconcile = false) {
  saving.value = true;
  error.value = null;
  try {
    await send(
      `/admin/assets/jobs/${job.id}/${reconcile ? 'reconcile' : 'retry'}`,
      'POST',
    );
    await refreshDetail();
    await load();
    if (transferJob.value?.id === job.id) transferStatus();
    else
      status.value = reconcile
        ? '已安排核对，请稍后刷新状态'
        : '已安排重新处理';
  } catch (e) {
    error.value = e;
  } finally {
    saving.value = false;
  }
}
async function saved(_jobId: string) {
  editing.value = false;
  status.value = '新版本正在处理，完成后可以选择使用';
  try {
    await refreshDetail();
    await load();
  } catch (e) {
    error.value = e;
  }
}
function select() {
  if (!detail.value || !canSelect.value || !previewUrl.value) return;
  const chosen = version.value;
  emit('select', {
    ...detail.value,
    state: 'ready',
    storagePolicyId: chosen?.storagePolicyId || detail.value.storagePolicyId,
    storageName: chosen?.storageName || detail.value.storageName,
    deliveryMode: chosen?.deliveryMode || detail.value.deliveryMode,
    url: previewUrl.value,
    originalUrl: previewUrl.value,
    versions: chosen
      ? [chosen, ...detail.value.versions.filter((v) => v.id !== chosen.id)]
      : [],
    width:
      chosen?.variants.find((v) => v.role === 'original')?.width ||
      detail.value.width,
    height:
      chosen?.variants.find((v) => v.role === 'original')?.height ||
      detail.value.height,
  });
}
async function source() {
  if (!detail.value) return;
  try {
    await download(
      `/admin/assets/${detail.value.id}/source`,
      detail.value.name,
    );
  } catch (e) {
    error.value = e;
  }
}
async function transferred(job: AssetJob) {
  transferJob.value = job;
  transferStatus();
  try {
    await load();
  } catch (e) {
    error.value = e;
  }
}
watch(
  () => props.initialVersionId,
  () => {
    openedVersion = '';
    q.value = '';
    page.value = 1;
    state.value = 'active';
    void load();
  },
);
function posterId(asset: AssetItem) {
  return asset.legacy
    ? asset.id
    : asset.versions.find((v) => v.state === 'ready')?.mediaId || '';
}
onMounted(() => {
  void load();
  poll = setInterval(() => {
    if (
      !document.hidden &&
      !saving.value &&
      !busy.value &&
      ((transferJob.value &&
        [
          'processing',
          'uploading',
          'validating',
          'receiving',
          'scanning',
        ].includes(transferJob.value.state)) ||
        data.value?.items.some((v) =>
          [
            'processing',
            'uploading',
            'validating',
            'receiving',
            'scanning',
          ].includes(v.state),
        ))
    ) {
      void load();
    }
  }, 5000);
});
onUnmounted(() => {
  disposed = true;
  generation++;
  clearInterval(poll);
});
watch(
  () => session.value?.accountId,
  () => {
    generation++;
    data.value = null;
    close();
    void load();
  },
);
</script>
<template>
  <section aria-label="素材库" class="asset-library">
    <AssetUploader
      :kinds="kinds"
      :attachments-enabled="data?.capabilities.attachments"
      @change="load"
    /><ErrorMessage :error="error" />
    <form class="filters" role="search" @submit.prevent="search">
      <label class="search"
        >查找素材<input
          v-model="q"
          type="search"
          placeholder="名称、说明或分组" /></label
      ><label v-if="kinds.length > 1"
        >类型<select v-model="kind" @change="search">
          <option value="">全部类型</option>
          <option v-for="k in kinds" :key="k" :value="k">
            {{ kindLabel[k] }}
          </option>
        </select></label
      ><label
        >范围<select v-model="state" @change="search">
          <option value="active">在用素材</option>
          <option value="archived">已归档</option>
        </select></label
      ><button :disabled="busy">查找</button
      ><button type="button" :disabled="busy" @click="load">刷新</button>
    </form>
    <p v-if="busy && !data" role="status">正在读取素材…</p>
    <p v-else-if="data && !data.items.length" class="empty">
      {{
        q
          ? '没有找到匹配的素材，请调整关键词。'
          : state === 'archived'
            ? '没有已归档的素材。'
            : '还没有可用素材，可以从上方上传。'
      }}
    </p>
    <div v-if="data?.items.length" class="table-scroll">
      <table>
        <thead>
          <tr>
            <th scope="col">素材</th>
            <th scope="col">类型与大小</th>
            <th scope="col">状态与位置</th>
            <th scope="col">添加时间</th>
            <th scope="col"><span class="sr-only">操作</span></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="asset in data.items" :key="asset.id">
            <td>
              <button class="asset-name" @click="open(asset)">
                <img
                  v-if="asset.kind === 'image' && thumbnail(asset)"
                  :src="thumbnail(asset)!"
                  alt=""
                  loading="lazy"
                /><span v-else class="file-icon" aria-hidden="true">{{
                  kindLabel[asset.kind]
                }}</span
                ><span
                  ><strong>{{ asset.name }}</strong
                  ><small
                    >{{ asset.group || '未分组'
                    }}<template v-if="asset.shared">
                      · 团队共享</template
                    ></small
                  ></span
                >
              </button>
            </td>
            <td>
              {{ kindLabel[asset.kind]
              }}<small>{{ sizeText(asset.size) }}</small>
            </td>
            <td>
              {{
                asset.state === 'ready'
                  ? storageStateText(asset)
                  : stateLabel[asset.state]
              }}<small v-if="asset.storageName">{{ asset.storageName }}</small
              ><small
                v-if="
                  asset.versions.some((v) => v.state === 'ready') &&
                  asset.state !== 'ready'
                "
                >已有可用版本</small
              >
            </td>
            <td>{{ dateText(asset.createdAt) }}</td>
            <td>
              <button @click="open(asset)">
                {{ selectable ? '选择版本' : '查看' }}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <nav
      v-if="data && data.totalPages > 1"
      class="pagination"
      aria-label="素材分页"
    >
      <button
        :disabled="busy || page <= 1"
        @click="
          page--;
          load();
        "
      >
        上一页</button
      ><span
        >第 {{ page }} / {{ data.totalPages }} 页 ·
        {{ data.total }} 个素材</span
      ><button
        :disabled="busy || page >= data.totalPages"
        @click="
          page++;
          load();
        "
      >
        下一页
      </button>
    </nav>
    <section
      v-if="detail"
      ref="detailPanel"
      tabindex="-1"
      class="asset-detail"
      aria-label="素材详情"
    >
      <header>
        <h3>{{ detail.name }}</h3>
        <button @click="close">关闭详情</button>
      </header>
      <p v-if="status" role="status">{{ status }}</p>
      <p v-if="version?.storageName || detail.storageName" class="muted">
        保存位置：{{ version?.storageName || detail.storageName }}
      </p>
      <p
        v-if="
          version?.state === 'ready' &&
          (version.deliveryMode === 'bundled' ||
            isBundledMedia({ url: previewUrl }))
        "
        class="notice"
      >
        已保存，待随站发布。可插入草稿；读者访问需要相应文章发布完成。
      </p>
      <div class="preview">
        <img
          v-if="detail.kind === 'image' && previewUrl"
          :src="previewUrl"
          :alt="detail.alt"
        /><audio
          v-else-if="detail.kind === 'audio' && detail.playable && previewUrl"
          :src="previewUrl"
          controls
          preload="metadata"
        /><video
          v-else-if="detail.kind === 'video' && detail.playable && previewUrl"
          :src="previewUrl"
          :poster="detail.posterUrl || undefined"
          controls
          preload="metadata"
        />
        <p v-else-if="previewUrl">
          {{
            detail.kind === 'pdf'
              ? 'PDF 文档可下载查看。'
              : '此格式可作为下载附件插入文章。'
          }}
        </p>
        <p v-else>素材尚未就绪，处理完成后可预览和使用。</p>
      </div>
      <div class="actions">
        <a
          v-if="previewUrl"
          :href="previewUrl"
          target="_blank"
          rel="noopener noreferrer"
          :download="
            detail.kind === 'pdf' ||
            (!detail.playable && detail.kind !== 'image')
              ? detail.name
              : undefined
          "
          >{{ detail.kind === 'image' ? '打开图片' : '下载文件' }}</a
        ><button v-if="!detail.legacy && detail.canEdit && detail.scanState !== 'rejected'" @click="source">
          下载原始文件</button
        ><button
          v-if="selectable"
          class="primary"
          :disabled="!canSelect"
          @click="select"
        >
          使用此版本
        </button>
      </div>
      <div v-if="detail.versions.length" class="versions">
        <label
          >图片或附件版本<select v-model="chosenVersion">
            <option
              v-for="v in detail.versions"
              :key="v.id"
              :value="v.id"
              :disabled="v.state !== 'ready'"
            >
              {{ dateText(v.createdAt) }} ·
              {{
                v.state === 'ready' ? storageStateText(v) : stateLabel[v.state]
              }}{{ v.storageName ? ` · ${v.storageName}` : ''
              }}{{ v.recipe.crop ? ' · 已裁剪' : ''
              }}{{ v.recipe.rotation ? ` · 旋转 ${v.recipe.rotation}°` : '' }}
            </option>
          </select></label
        >
        <p v-for="job in jobs" :key="job.id" class="job" role="status">
          <span
            >{{ stateLabel[job.state]
            }}<template v-if="job.error">：{{ job.error }}</template></span
          ><button
            v-if="job.canReconcile"
            :disabled="saving"
            @click="action(job, true)"
          >
            核对上传结果</button
          ><button
            v-else-if="job.canRetry"
            :disabled="saving"
            @click="action(job)"
          >
            重新处理
          </button>
        </p>
      </div>
      <AssetScanControls
        v-if="!detail.legacy && detail.kind !== 'image'"
        :asset="detail"
        :jobs="jobs"
        @changed="refreshDetail"
      />
      <AssetTransfer
        v-if="detail.canEdit && !detail.legacy && detail.scanState !== 'rejected' && version?.state === 'ready'"
        :asset="detail"
        :version="version"
        :disabled="saving"
        @started="transferred"
      />
      <form
        v-if="detail.canEdit && !detail.legacy"
        @submit.prevent="change(form)"
      >
        <div class="detail-fields">
          <label
            >名称<input v-model="form.name" required maxlength="240" /></label
          ><label>分组<input v-model="form.group" maxlength="80" /></label
          ><label class="wide"
            >{{ detail.kind === 'image' ? '图片说明（替代文本）' : '说明'
            }}<textarea v-model="form.alt" rows="2" maxlength="1000" />
          </label>
        </div>
        <div class="actions">
          <button type="submit" :disabled="saving">保存说明</button
          ><button type="button" :disabled="saving" @click="share">
            {{ detail.shared ? '关闭团队共享' : '供团队选择' }}</button
          ><button
            type="button"
            :disabled="saving"
            @click="change({ archived: !detail.archived })"
          >
            {{ detail.archived ? '恢复到素材库' : '归档素材' }}</button
          ><button
            v-if="detail.kind === 'image' && !detail.animated && detail.url"
            type="button"
            :disabled="saving"
            @click="editing = !editing"
          >
            裁剪与旋转
          </button>
        </div>
        <p v-if="detail.animated" class="muted">
          动图保留动画；需要裁剪或旋转时，请上传编辑后的文件。
        </p>
        <div v-if="detail.kind === 'video'" class="poster">
          <label
            >视频封面<select v-model="poster">
              <option value="">选择一张图片</option>
              <option
                v-for="image in posterOptions"
                :key="image.id"
                :value="posterId(image)"
              >
                {{ image.name }}
              </option>
            </select></label
          ><button
            type="button"
            :disabled="!poster || saving"
            @click="change({ posterMediaId: poster })"
          >
            设置封面</button
          ><button
            v-if="detail.posterUrl"
            type="button"
            :disabled="saving"
            @click="change({ posterMediaId: null })"
          >
            移除封面
          </button>
        </div>
      </form>
      <p v-else-if="detail.legacy" class="muted">
        此图片可直接使用。需要裁剪或旋转时，请上传原始文件。
      </p>
      <AssetImageEditor
        v-if="editing"
        :key="detail.id"
        :asset="detail"
        :avif="data?.capabilities.avif"
        @saved="saved"
        @close="editing = false"
      />
    </section>
  </section>
</template>
<style scoped>
.filters,
.actions,
.pagination,
.poster {
  display: flex;
  align-items: end;
  gap: 0.7rem;
  flex-wrap: wrap;
}
.filters {
  margin: 1.2rem 0;
}
.filters label,
.versions label,
.detail-fields label,
.poster label {
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
}
.search {
  flex: 1;
  min-width: 200px;
}
.filters select {
  min-width: 120px;
}
.table-scroll {
  overflow: auto;
}
table {
  width: 100%;
  border-collapse: collapse;
}
th {
  text-align: left;
  font-size: 0.8rem;
  color: var(--muted);
  font-weight: 600;
}
th,
td {
  border-bottom: 1px solid var(--line);
  padding: 0.8rem 0.6rem;
}
td {
  font-size: 0.875rem;
}
td small,
.asset-name small {
  display: block;
  color: var(--muted);
  margin-top: 0.25rem;
}
.asset-name {
  display: flex;
  align-items: center;
  gap: 0.7rem;
  text-align: left;
  background: none;
  border: 0;
  padding: 0;
  min-width: 180px;
}
.asset-name strong {
  font-weight: 500;
  word-break: break-word;
}
.asset-name img,
.file-icon {
  width: 52px;
  height: 52px;
  flex-shrink: 0;
  object-fit: cover;
  border-radius: 4px;
}
.file-icon {
  display: grid;
  place-items: center;
  border: 1px solid var(--line);
  font-size: 0.75rem;
}
.asset-detail {
  border: 1px solid var(--line);
  padding: 1.2rem;
  margin-top: 1.2rem;
}
.asset-detail > header {
  display: flex;
  justify-content: space-between;
  gap: 1rem;
  align-items: center;
}
.asset-detail h3 {
  margin: 0;
  overflow-wrap: anywhere;
}
.preview {
  display: flex;
  justify-content: center;
  margin: 1rem 0;
}
.preview img,
.preview video {
  max-width: 100%;
  max-height: 420px;
  object-fit: contain;
}
.preview audio {
  width: min(100%, 500px);
}
.actions {
  align-items: center;
  margin: 0.8rem 0;
}
.actions a {
  padding: 0.65rem 0;
  min-height: 44px;
  display: inline-flex;
  align-items: center;
}
.detail-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0.8rem;
  margin-top: 1rem;
}
.wide {
  grid-column: 1/-1;
}
.versions {
  margin: 1rem 0;
}
.job {
  display: flex;
  align-items: center;
  gap: 0.6rem;
  flex-wrap: wrap;
  font-size: 0.875rem;
}
.pagination {
  justify-content: space-between;
  margin-top: 1rem;
  align-items: center;
}
.empty {
  padding: 2rem 0;
  color: var(--muted);
}
.muted {
  font-size: 0.875rem;
  color: var(--muted);
  line-height: 1.6;
}
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
}
button {
  min-height: 44px;
}
@media (max-width: 650px) {
  th:nth-child(4),
  td:nth-child(4) {
    display: none;
  }
  .detail-fields {
    grid-template-columns: 1fr;
  }
  .asset-detail {
    padding: 0.8rem;
  }
  .asset-name {
    min-width: 145px;
  }
  .asset-name img,
  .file-icon {
    width: 40px;
    height: 40px;
  }
}
</style>

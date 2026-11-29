<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { clearPageLoadFailure } from '../page-loading';
import {
  ref,
  computed,
  watch,
  nextTick,
  onMounted,
  onBeforeUnmount,
  shallowRef,
  defineAsyncComponent,
} from 'vue';
import { useRouter, onBeforeRouteLeave, onBeforeRouteUpdate } from 'vue-router';
import {
  ContentInputSchema,
  ContentFeaturesSchema,
  type PluginState,
  type ExtensionJob,
  type ContentInput,
  type AdminContent,
  type MediaItem,
  type WritingTemplate,
  type AssetItem,
} from '@sedge/contracts';
import {
  api,
  send,
  ApiFailure,
  dateText,
  downloadLocal,
  session,
} from '../api';
import {
  recoveryKey,
  discoverRecoveries,
  type RecoveryCandidate,
  documentInstance,
  prunableCopies,
  metadataLabel,
  revisionDifference,
  type RecoveryDraft,
  type PendingWriting,
  type UploadRecovery,
} from '../writing-draft';
import { bindPublicationQueue } from '../publication-bindings';
import SchedulePublish from '../components/SchedulePublish.vue';
import type { EditorAdapter, InsertionAnchor } from '../editor/adapter';
const CodeEditor = defineAsyncComponent({
  loader: () => import('../components/CodeEditor.vue'),
  errorComponent: { render: () => null },
  onError(_cause, _retry, fail) {
    editorLoadFailed('source');
    fail();
  },
});
const VisualEditor = defineAsyncComponent({
  loader: () => import('../components/VisualEditor.vue'),
  errorComponent: { render: () => null },
  onError(_cause, _retry, fail) {
    editorLoadFailed('visual');
    fail();
  },
});
const TemplatePicker = defineAsyncComponent(
  () => import('../components/TemplatePicker.vue'),
);
const AssetPicker = defineAsyncComponent(
  () => import('../components/AssetPicker.vue'),
);
import {
  uploadMediaFile,
  retryMediaUpload,
  discardMediaUpload,
} from '../media-upload';
import Preview from '../components/Preview.vue';
import MediaPicker from '../components/MediaPicker.vue';
import StorageSelect from '../components/StorageSelect.vue';
const uploadStoragePolicyId = ref(''),
  uploadStorageReady = ref(false);
import ErrorMessage from '../components/ErrorMessage.vue';
import { publicationPermissions } from '../publication-permissions';

import PublishReason from '../components/PublishReason.vue';
import ContentFeaturesEditor from '../components/ContentFeatures.vue';
import { contentMeta } from '../content-meta';
interface Revision {
  revision: number;
  createdAt: string;
  content: ContentInput;
}
function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value));
}
const permissions = computed(() => publicationPermissions(session.value?.role));
const publishReason = ref('');

const props = defineProps<{ kind: ContentInput['kind']; id?: string }>(),
  router = useRouter();
const empty = (): ContentInput => ({
  title: '',
  path: `/${contentMeta[props.kind].prefix}/${Date.now().toString(36)}`,
  features: {
    ...ContentFeaturesSchema.parse({}),
    ...(props.kind === 'link'
      ? { link: { url: '', group: '朋友', logo: '' } }
      : {}),
  },
  kind: props.kind,
  format: 'markdown',
  body: '',
  excerpt: '',
  tags: [],
  categories: [],
  cover: '',
  publishedAt: null,
  commentEnabled: true,
  license: 'CC BY-NC-SA 4.0',
});
const content = ref<ContentInput>(empty()),
  record = ref<AdminContent | null>(null),
  baseline = ref(''),
  revisions = ref<Revision[]>([]);
const publications = bindPublicationQueue({
  storage: localStorage,
  send,
  api,
  session,
  ApiFailure,
  newOperationId: () => crypto.randomUUID(),
});
const loading = ref(false),
  busy = ref(false),
  ready = ref(false),
  error = ref<unknown>(null),
  message = ref(''),
  showMedia = ref(false),
  mobilePanel = ref('edit');
const fieldErrors = ref<Record<string, string>>({});
const chosenRevision = ref(0),
  historical = ref<ContentInput | null>(null),
  createUnknown = ref(false),
  editor = ref<EditorAdapter>();
const editorMode = ref<'source' | 'visual'>(props.id ? 'source' : 'visual'),
  composing = ref(false),
  editorSwitching = ref(false),
  editorLoadError = ref(''),
  showTemplates = ref(false),
  showAssets = ref(false);
const templateUse = ref<{
  templateId: string;
  templateRevision: number;
} | null>(null);
let selectedSourcePosition: number | undefined;
function editorLoadFailed(mode: 'source' | 'visual') {
  clearPageLoadFailure();
  editorSwitching.value = false;
  editorLoadError.value =
    '编辑器文件暂时无法加载，草稿仍保留。可先保存或下载草稿，再重新加载页面。';
  // An older tab may reference a chunk removed by an application update.
  // Return to its already loaded source editor without reloading the document.
  if (mode === 'visual') editorMode.value = 'source';
}
function reloadEditorPage() {
  persistRecovery();
  window.location.reload();
}
function editorReady() {
  for (const task of uploads.value) editor.value?.track(task.anchor);
  if (selectedSourcePosition !== undefined) {
    editor.value?.focus(selectedSourcePosition);
    selectedSourcePosition = undefined;
  }
  editorSwitching.value = false;
  for (const batch of new Set(uploads.value.map(uploadBatch)))
    flushUploads(batch);
}
async function switchEditor(mode: 'source' | 'visual', position?: number) {
  if (
    composing.value ||
    editorSwitching.value ||
    busy.value ||
    (mode === 'visual' && content.value.format !== 'markdown')
  )
    return;
  if (mode === editorMode.value) return;
  editorLoadError.value = '';
  for (const task of uploads.value) {
    const bookmark = editor.value?.exportInsertion(task.anchor);
    editor.value?.release(task.anchor);
    Object.assign(
      task.anchor,
      bookmark || { ...task.anchor, mode: 'source', valid: false },
    );
  }
  if (mediaAnchor) {
    const bookmark = editor.value?.exportInsertion(mediaAnchor);
    editor.value?.release(mediaAnchor);
    mediaAnchor = bookmark;
  }
  selectedSourcePosition = position;
  editorSwitching.value = true;
  editorMode.value = mode;
  showMedia.value = false;
  showAssets.value = false;
  persistRecovery();
}
function selectUploadPosition(task: UploadTask) {
  if (!editor.value || busy.value || recovery.value) return;
  editor.value.release(task.anchor);
  task.anchor = editor.value.capture();
  task.anchor.valid = true;
  flushUploads(uploadBatch(task));
  persistRecovery();
}
async function applyWritingTemplate(template: WritingTemplate) {
  if (record.value || template.kind !== props.kind) return;
  if (
    (content.value.body || content.value.title) &&
    !(await confirmAction('使用这个模板替换当前未保存的标题、正文和默认信息？'))
  )
    return;
  const path = content.value.path;
  content.value = {
    ...empty(),
    ...clone(template.defaultMetadata),
    path,
    kind: props.kind,
    body: template.body,
    format: template.format,
  };
  templateUse.value = {
    templateId: template.id,
    templateRevision: template.revision,
  };
  showTemplates.value = false;
  editorMode.value = template.format === 'html' ? 'source' : 'visual';
  syncTaxonomy();
  persistRecovery();
}
function toggleAssets() {
  if (!showAssets.value) mediaAnchor = editor.value?.capture();
  showAssets.value = !showAssets.value;
}
function insertAsset(asset: AssetItem) {
  if (asset.state !== 'ready' || !asset.url) return;
  const url = asset.url
    .replace(/&/g, '&amp;')
    .replace(/"/g, '&quot;')
    .replace(/</g, '&lt;');
  const label = asset.name.replace(/[[\]\\]/g, '\\$&').replace(/[\r\n]/g, ' ');
  let text: string;
  if ((asset.kind === 'audio' || asset.kind === 'video') && asset.playable)
    text = `\n<${asset.kind} controls preload="metadata" src="${url}"></${asset.kind}>\n`;
  else if (content.value.format === 'html')
    text = `\n<a href="${url}" download>${asset.name.replace(/&/g, '&amp;').replace(/</g, '&lt;')}</a>\n`;
  else
    text = `\n[${label}](${asset.url.replace(/\(/g, '%28').replace(/\)/g, '%29')})\n`;
  if (mediaAnchor) {
    if (!editor.value?.insertAt(mediaAnchor, text)) {
      message.value = '原插入位置已改变，请在正文中选择位置后重新选择文件';
      editor.value?.release(mediaAnchor);
      mediaAnchor = undefined;
      showAssets.value = false;
      return;
    }
    editor.value?.release(mediaAnchor);
    mediaAnchor = undefined;
  } else editor.value?.insert(text);
  showAssets.value = false;
}
const pendingReview = ref<{
  operationId: string;
  revision: number;
  contentId: string;
} | null>(null);
async function submitReview() {
  if (
    busy.value ||
    saving.value ||
    composing.value ||
    recovery.value ||
    saveConflict.value
  )
    return;
  await save(false);
  if (!record.value || dirty.value || pendingSave.value || saveConflict.value)
    return;
  busy.value = true;
  error.value = null;
  try {
    const request = pendingReview.value || {
      operationId: crypto.randomUUID(),
      revision: record.value.revision,
      contentId: record.value.id,
    };
    pendingReview.value = request;
    await send(`/admin/contents/${request.contentId}/reviews`, 'POST', {
      operationId: request.operationId,
      revision: request.revision,
    });
    pendingReview.value = null;
    publishReason.value = '';
    message.value = '已提交审核';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
let allowNavigation = false,
  skipNextLoad = false,
  loadVersion = 0;
type UploadTask = UploadRecovery & {
  anchor: InsertionAnchor;
  file?: File;
  state: 'waiting' | 'uploading' | 'ready' | 'failed';
  batchId?: string;
  order?: number;
  media?: MediaItem;
  error: string;
  progress: number;
};
const uploads = shallowRef<UploadTask[]>([]);
let mediaAnchor: InsertionAnchor | undefined;
function toggleMedia() {
  if (!showMedia.value) mediaAnchor = editor.value?.capture();
  showMedia.value = !showMedia.value;
}
function imageText(item: MediaItem, format: 'markdown' | 'html') {
  const url = item.url
    .replace(/\s/g, (c) => encodeURIComponent(c))
    .replace(/\(/g, '%28')
    .replace(/\)/g, '%29');
  const name = (item.alt || item.name).replace(/[\r\n]/g, ' '),
    escape = (value: string) =>
      value
        .replace(/&/g, '&amp;')
        .replace(/"/g, '&quot;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;');
  return format === 'html'
    ? `\n<img src="${escape(url)}" alt="${escape(name)}">\n`
    : `\n![${name.replace(/[\\[\]]/g, '\\$&')}](${url})\n`;
}
function selectedFiles(files: File[], storagePolicyId?: string) {
  if (storagePolicyId) uploadStoragePolicyId.value = storagePolicyId;
  const anchor = mediaAnchor || editor.value?.capture();
  mediaAnchor = undefined;
  showMedia.value = false;
  if (anchor) void uploadFiles(files, anchor);
}
async function uploadFiles(files: File[], anchor: InsertionAnchor) {
  if (!uploadStoragePolicyId.value) {
    error.value = new Error('请先选择图片保存位置，再粘贴或选择文件');
    editor.value?.release(anchor);
    return;
  }
  const batchId = crypto.randomUUID();
  for (const [order, file] of files.entries()) {
    const position = editor.value?.track({ ...anchor }) || { ...anchor };
    const task: UploadTask = {
      operationId: crypto.randomUUID(),
      batchId,
      order,
      name: file.name,
      storagePolicyId: uploadStoragePolicyId.value,
      anchor: position,
      format: content.value.format,
      file,
      state: 'waiting',
      error: '',
      progress: 0,
    };
    uploads.value = [...uploads.value, task];
    persistRecovery();
    void runUpload(task);
  }
  editor.value?.release(anchor);
}
const uploadBatch = (task: UploadTask) => task.batchId || task.operationId;
function flushUploads(batchId: string) {
  if (
    currentOwner() !== owner.value ||
    composing.value ||
    editorSwitching.value ||
    busy.value ||
    recovery.value ||
    pluginDisabled.value
  )
    return;
  const batch = uploads.value
    .filter((task) => uploadBatch(task) === batchId)
    .sort((a, b) => (a.order ?? 0) - (b.order ?? 0));
  for (const task of batch) {
    if (task.state !== 'ready' || !task.media || task.anchor.valid === false)
      break;
    try {
      if (
        !editor.value?.insertAt(
          task.anchor,
          imageText(task.media, content.value.format),
        )
      ) {
        task.anchor.valid = false;
        uploads.value = [...uploads.value];
        break;
      }
      uploads.value = uploads.value.filter((item) => item !== task);
      void discardMediaUpload(task.operationId).catch(() => {});
    } catch (error) {
      task.state = 'failed';
      task.error =
        error instanceof Error ? error.message : '插入未完成，请重试';
      uploads.value = [...uploads.value];
      break;
    }
  }
  persistRecovery();
}
function cancelUpload(task: UploadTask) {
  if (task.state === 'uploading') return;
  uploads.value = uploads.value.filter((x) => x !== task);
  editor.value?.release(task.anchor);
  flushUploads(uploadBatch(task));
  persistRecovery();
  void discardMediaUpload(task.operationId).catch(() => {});
}
async function runUpload(task: UploadTask) {
  if (task.state === 'uploading' || currentOwner() !== owner.value) return;
  const version = loadVersion;
  task.state = 'uploading';
  task.error = '';
  uploads.value = [...uploads.value];
  try {
    const callbacks = {
      onProgress: (p: { percent: number }) => {
        if (version !== loadVersion) return;
        task.progress = p.percent;
        uploads.value = [...uploads.value];
      },
    };
    const item = task.file
      ? await uploadMediaFile(task.file, {
          operationId: task.operationId,
          storagePolicyId: task.storagePolicyId,
          ...callbacks,
        })
      : await retryMediaUpload(task.operationId, callbacks);
    if (version !== loadVersion) return;
    if (currentOwner() !== owner.value) {
      task.state = 'failed';
      task.error = '请登录原账号后核对并重试。';
      uploads.value = [...uploads.value];
      return;
    }
    if (!uploads.value.includes(task)) return;
    task.media = item;
    task.state = 'ready';
    task.error = '';
    uploads.value = [...uploads.value];
    flushUploads(uploadBatch(task));
  } catch (e) {
    if (version !== loadVersion) return;
    task.state = 'failed';
    task.error = e instanceof Error ? e.message : '上传未完成，请重试';
    uploads.value = [...uploads.value];
    persistRecovery();
  }
}
const saving = ref(false),
  autoPaused = ref(false),
  saveConflict = ref(false),
  recovery = ref<RecoveryDraft | null>(null),
  // recoveryWarning tracks whether the browser copy can be written at all and is
  // cleared by the next successful write. recoveryNotice carries a decision the
  // author has to see, so no later write may erase it.
  recoveryWarning = ref(''),
  recoveryNotice = ref('');
const recoveryChoices = ref<RecoveryCandidate[]>([]),
  selectedRecoveryKey = ref('');
const currentOwner = () =>
  session.value?.accountId || session.value?.username || '';
const owner = ref(''),
  pendingSave = ref<PendingWriting | null>(null);
let autosaveTimer: ReturnType<typeof setTimeout> | undefined;
// Every page load owns a fresh instance id. sessionStorage can be copied into
// another same-origin page, so an id read from storage would let two live pages
// write, overwrite, or delete the same recovery copy.
const instanceId = documentInstance();
const draftId = () => `${props.id || `new-${props.kind}`}:${instanceId}`;
const contentId = () => props.id || `new-${props.kind}`;
function persistRecovery() {
  if (
    composing.value ||
    !ready.value ||
    !owner.value ||
    currentOwner() !== owner.value ||
    recovery.value
  )
    return;
  try {
    if (!dirty.value && !pendingSave.value && !uploads.value.length)
      localStorage.removeItem(recoveryKey(owner.value, draftId()));
    else
      localStorage.setItem(
        recoveryKey(owner.value, draftId()),
        JSON.stringify({
          owner: owner.value,
          kind: props.kind,
          producerId: instanceId,
          content: content.value,
          baseline: baseline.value,
          updatedAt: new Date().toISOString(),
          pending: pendingSave.value,
          templateUse: templateUse.value,
          uploads: uploads.value.map(
            ({
              operationId,
              name,
              anchor,
              format,
              batchId,
              order,
              storagePolicyId,
            }) => ({
              operationId,
              name,
              storagePolicyId,
              anchor: (!anchor.mode || anchor.mode === 'source'
                ? { ...anchor, mode: 'source' }
                : editor.value?.exportInsertion(anchor)) || {
                ...anchor,
                mode: 'source',
                valid: false,
              },
              format,
              batchId,
              order,
            }),
          ),
        }),
      );
    // Only copies that hold nothing this page does not, or that outlived the
    // retention window, are removed. Another page's unsaved copy is kept.
    for (const stale of prunableCopies(
      localStorage,
      owner.value,
      contentId(),
      instanceId,
      Date.now(),
    ))
      localStorage.removeItem(stale.key);
    recoveryWarning.value = '';
  } catch {
    recoveryWarning.value =
      '浏览器恢复副本无法保存，请保持此页打开或下载完整草稿。';
  }
}
function selectRecovery(key: string) {
  recoveryNotice.value = '';
  selectedRecoveryKey.value = key;
  recovery.value =
    recoveryChoices.value.find((item) => item.key === key)?.draft || null;
}
function offerRecovery() {
  try {
    recoveryChoices.value = discoverRecoveries(
      localStorage,
      owner.value,
      contentId(),
      instanceId,
    ).filter(
      ({ draft }) =>
        JSON.stringify(draft.content) !== baseline.value ||
        draft.pending ||
        draft.uploads?.length,
    );
    selectRecovery(recoveryChoices.value[0]?.key || '');
  } catch {
    recoveryWarning.value = '浏览器恢复副本无法读取。';
  }
}

async function restoreRecovery() {
  const value = recovery.value;
  if (!value) return;
  if (
    dirty.value &&
    !(await confirmAction(
      '用所选恢复副本替换当前编辑？请先下载需要另存的修改。',
    ))
  )
    return;
  content.value = clone(value.content);
  templateUse.value =
    (
      value as RecoveryDraft & {
        templateUse?: { templateId: string; templateRevision: number };
      }
    ).templateUse || null;
  pendingSave.value = value.pending;
  recovery.value = null;
  saveConflict.value =
    !pendingSave.value &&
    !!record.value &&
    content.value.baseRevision !== record.value.revision;
  uploads.value = (value.uploads || []).map((task) => ({
    ...task,
    state: 'failed',
    error: '上传尚未完成，请重试以核对图片。',
    progress: 0,
  }));
  await nextTick();
  for (const task of uploads.value) editor.value?.track(task.anchor);
  autoPaused.value = saveConflict.value;
  syncTaxonomy();
  persistRecovery();
  scheduleAutosave();
}
// Discarding removes only the copy this page selected and only when it owns
// it. A copy another live page is still writing stays untouched.
function discardRecovery() {
  const selected = recoveryChoices.value.find(
    (item) => item.key === selectedRecoveryKey.value,
  );
  recovery.value = null;
  try {
    if (selected?.ownDocument) {
      localStorage.removeItem(selected.key);
      recoveryChoices.value = recoveryChoices.value.filter(
        (item) => item.key !== selected.key,
      );
      selectedRecoveryKey.value = '';
    } else
      recoveryNotice.value =
        '这份副本属于另一个页面，无法从这里删除；请在写入它的页面丢弃。';
  } catch {
    recoveryWarning.value = '无法移除恢复副本。';
  }
}
function scheduleAutosave() {
  clearTimeout(autosaveTimer);
  persistRecovery();
  if (
    ready.value &&
    dirty.value &&
    !saving.value &&
    !composing.value &&
    !editorSwitching.value &&
    !busy.value &&
    !autoPaused.value &&
    !saveConflict.value &&
    !recovery.value &&
    !pluginDisabled.value &&
    currentOwner() === owner.value
  )
    autosaveTimer = setTimeout(() => void save(true), 1200);
}
const compareFrom = ref(0),
  compareTo = ref(0);
const comparison = computed(() => {
  const before = revisions.value.find(
    (x) => x.revision === compareFrom.value,
  )?.content;
  const after = compareTo.value
    ? revisions.value.find((x) => x.revision === compareTo.value)?.content
    : content.value;
  return before && after ? revisionDifference(before, after) : null;
});
const meta = computed(() => contentMeta[props.kind]);
const section = computed(() => meta.value.section);
const plugins = ref<PluginState[]>([]),
  aiJob = ref<ExtensionJob | null>(null),
  aiRevision = ref(0);
const pluginDisabled = computed(
  () =>
    !!meta.value.plugin &&
    !plugins.value.find((x) => x.id === meta.value.plugin)?.enabled,
);
const ai = computed(() => plugins.value.find((x) => x.id === 'ai'));
let aiTimer: ReturnType<typeof setTimeout> | undefined;
async function pollAi() {
  if (!aiJob.value || !['queued', 'running'].includes(aiJob.value.state))
    return;
  const jobId = aiJob.value.id;
  const version = loadVersion;
  try {
    const jobs = await api<ExtensionJob[]>('/admin/extension-jobs');
    if (version !== loadVersion || aiJob.value?.id !== jobId) return;
    aiJob.value = jobs.find((x) => x.id === jobId) || aiJob.value;
  } catch (e) {
    if (version !== loadVersion) return;
    error.value = e;
    return;
  }
  if (
    version === loadVersion &&
    aiJob.value &&
    ['queued', 'running'].includes(aiJob.value.state)
  )
    aiTimer = setTimeout(pollAi, 4000);
}
async function summarize() {
  if (!permissions.value.manageSite) return;
  if (
    !record.value ||
    dirty.value ||
    busy.value ||
    !ai.value?.enabled ||
    !ai.value.configured
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    const revision = record.value.revision;
    const result = await send<{ jobId: string }>(
      `/admin/contents/${record.value.id}/summarize`,
      'POST',
      { revision },
    );
    aiRevision.value = revision;
    aiJob.value = {
      id: result.jobId,
      pluginId: 'ai',
      kind: 'summarize',
      state: 'queued',
      attempts: 0,
      createdAt: new Date().toISOString(),
      error: null,
      contentId: record.value.id,
    };
    void pollAi();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
const dirty = computed(
  () => ready.value && JSON.stringify(content.value) !== baseline.value,
);
// One wording per unfinished field, shared by the blocking save error and by the
// notice that tells the author autosave is not running.
const fieldNames: Record<string, string> = {
  title: '请输入标题，不超过 240 个字符。',
  path: '请输入以 / 开头的内容路径，仅使用文字、数字、短横线或下划线，并避开系统路径。',
  body: '正文不能超过 200 万个字符。',
  cover: '封面须使用 HTTP 或 HTTPS 图片地址。',
  tags: '最多 30 个标签，每个不超过 60 个字符。',
  categories: '最多 10 个分类，每个不超过 60 个字符。',
  excerpt: '摘要不能超过 1000 个字符。',
  license: '内容许可不能超过 200 个字符。',
};
const fieldLabels: Record<string, string> = {
  title: '标题',
  path: '公开路径',
  body: '正文长度',
  cover: '封面地址',
  tags: '标签',
  categories: '分类',
  excerpt: '摘要',
  license: '内容许可',
};
const issueLabel = (issue: {
  path: readonly PropertyKey[];
  message: string;
}) => {
  const field = String(issue.path[0]);
  return (
    fieldLabels[field] ||
    (field === 'features'
      ? `扩展设置（${issue.path.slice(1).join(' · ') || issue.message}）`
      : '其它必填项')
  );
};
// Autosave returns without saving while the draft is incomplete. The notice keeps
// the reason visible until the draft parses again, so a paused draft is never read
// as a saved one.
const autosaveBlocked = computed(() => {
  if (!dirty.value || saving.value || pendingSave.value) return [];
  const result = ContentInputSchema.safeParse(content.value);
  return result.success
    ? []
    : [...new Set(result.error.issues.map((issue) => issueLabel(issue)))];
});
const tagsText = ref(''),
  categoriesText = ref('');
const tags = computed({
  get: () => tagsText.value,
  set: (v: string) => {
    tagsText.value = v;
    content.value.tags = v
      .split(/[,，]/)
      .map((s) => s.trim())
      .filter(Boolean);
  },
});
const categories = computed({
  get: () => categoriesText.value,
  set: (v: string) => {
    categoriesText.value = v;
    content.value.categories = v
      .split(/[,，]/)
      .map((s) => s.trim())
      .filter(Boolean);
  },
});
function syncTaxonomy() {
  tagsText.value = content.value.tags.join(', ');
  categoriesText.value = content.value.categories.join(', ');
}
const seo = computed({
  get: () =>
    content.value.features?.seo || {
      title: '',
      description: '',
      canonical: '',
      noindex: false,
    },
  set: (value) => {
    content.value.features = {
      ...ContentFeaturesSchema.parse({}),
      ...content.value.features,
      seo: value,
    };
  },
});
const publishDate = computed({
  get: () => {
    if (!content.value.publishedAt) return '';
    const d = new Date(content.value.publishedAt);
    return new Date(d.getTime() - d.getTimezoneOffset() * 60000)
      .toISOString()
      .slice(0, 16);
  },
  set: (value: string) => {
    content.value.publishedAt = value ? new Date(value).toISOString() : null;
  },
});
async function load() {
  if (skipNextLoad) {
    skipNextLoad = false;
    return;
  }
  const version = ++loadVersion,
    id = props.id;
  clearTimeout(autosaveTimer);
  uploads.value = [];
  mediaAnchor = undefined;
  conflictServer.value = null;
  saving.value = false;
  autoPaused.value = false;
  saveConflict.value = false;
  recovery.value = null;
  recoveryChoices.value = [];
  selectedRecoveryKey.value = '';
  pendingSave.value = null;
  templateUse.value = null;
  pendingReview.value = null;
  editorMode.value = id ? 'source' : 'visual';
  editorSwitching.value = false;
  editorLoadError.value = '';
  composing.value = false;
  showTemplates.value = false;
  showAssets.value = false;
  owner.value = currentOwner();
  loading.value = true;
  ready.value = false;
  record.value = null;
  error.value = null;
  message.value = '';
  historical.value = null;
  createUnknown.value = false;
  aiJob.value = null;
  clearTimeout(aiTimer);
  void api<PluginState[]>('/admin/writing/plugins')
    .then((value) => {
      if (version === loadVersion) plugins.value = value;
    })
    .catch((e) => {
      if (version === loadVersion) error.value = e;
    });
  try {
    const [loaded, history] = id
      ? await Promise.all([
          api<AdminContent>(`/admin/contents/${id}`),
          api<Revision[]>(`/admin/contents/${id}/revisions`),
        ])
      : [null, []];
    if (version !== loadVersion) return;
    record.value = loaded;
    content.value = loaded
      ? { ...clone(loaded.content), baseRevision: loaded.revision }
      : empty();
    content.value.features = {
      ...ContentFeaturesSchema.parse({}),
      ...content.value.features,
    };
    if (props.kind === 'link' && !content.value.features.link)
      content.value.features.link = { url: '', group: '朋友', logo: '' };
    chosenRevision.value = loaded?.revision || 0;
    revisions.value = history;
    syncTaxonomy();
    baseline.value = JSON.stringify(content.value);
    ready.value = true;
    compareFrom.value =
      history.length > 1 ? history[1].revision : loaded?.revision || 0;
    compareTo.value = 0;
    offerRecovery();
  } catch (e) {
    if (version === loadVersion) error.value = e;
  } finally {
    if (version === loadVersion) loading.value = false;
  }
}
async function save(automatic = false) {
  if (
    busy.value ||
    saving.value ||
    composing.value ||
    editorSwitching.value ||
    saveConflict.value ||
    recovery.value ||
    pluginDisabled.value ||
    !session.value ||
    currentOwner() !== owner.value
  )
    return;
  fieldErrors.value = {};
  const result = ContentInputSchema.safeParse(content.value);
  if (!result.success && !pendingSave.value) {
    // An automatic save never opens the blocking error; autosaveBlocked names the
    // unfinished fields instead and stays until the draft parses again.
    if (automatic) return;
    for (const issue of result.error.issues) {
      const field = String(issue.path[0]);
      fieldErrors.value[field] =
        fieldNames[field] ||
        (field === 'features'
          ? `请检查${issue.path.slice(1).join(' · ')}：${issue.message}`
          : '请检查此项内容。');
    }
    error.value = new ApiFailure(
      400,
      'VALIDATION',
      Object.values(fieldErrors.value).join(' '),
      result.error.flatten(),
    );
    return;
  }
  saving.value = true;
  error.value = null;
  autoPaused.value = false;
  const version = loadVersion,
    oldKey = recoveryKey(owner.value, draftId());
  if (!pendingSave.value) {
    if (!result.success) {
      saving.value = false;
      return;
    }
    pendingSave.value = {
      operationId: crypto.randomUUID(),
      ...(record.value ? { contentId: record.value.id } : {}),
      content: clone(result.data),
      ...(!record.value && templateUse.value ? templateUse.value : {}),
    };
  }
  const request = clone(pendingSave.value),
    localAtSubmission = JSON.stringify(request.content);
  persistRecovery();
  try {
    const receipt = await api<AdminContent | null>(
      `/admin/writing/operations/${request.operationId}`,
    );
    const saved =
      receipt ||
      (await send<AdminContent>('/admin/writing/save', 'POST', request));
    if (version !== loadVersion || currentOwner() !== owner.value) return;
    if (receipt) {
      const latest = await api<AdminContent>(`/admin/contents/${saved.id}`);
      if (version !== loadVersion || currentOwner() !== owner.value) return;
      if (latest.revision > saved.revision) {
        record.value = latest;
        conflictServer.value = latest;
        chosenRevision.value = latest.revision;
        pendingSave.value = null;
        createUnknown.value = false;
        content.value = { ...content.value, baseRevision: saved.revision };
        baseline.value = JSON.stringify({
          ...clone(latest.content),
          baseRevision: latest.revision,
        });
        saveConflict.value = true;
        autoPaused.value = true;
        error.value = new ApiFailure(
          409,
          'REVISION_CONFLICT',
          '之前的保存已成功，但服务器随后又有更新；请对照后合并。',
        );
        if (!props.id) {
          skipNextLoad = true;
          allowNavigation = true;
          await router.replace(`/${section.value}/${saved.id}`);
          allowNavigation = false;
          try {
            localStorage.removeItem(oldKey);
          } catch {
            // A copy that outlives its save is offered again on the next visit,
            // so the author has to know the cleanup did not happen.
            recoveryWarning.value = '无法移除这份已保存内容的恢复副本。';
          }
        }
        persistRecovery();
        return;
      }
    }
    const wasNew = !record.value;
    // Compare normalized inputs: defaults and baseRevision must not hide edits made during a request.
    const current = ContentInputSchema.safeParse(content.value);
    const changedDuringSave =
      !current.success || JSON.stringify(current.data) !== localAtSubmission;
    record.value = saved;
    pendingSave.value = null;
    createUnknown.value = false;
    const savedDraft = {
      ...clone(saved.content),
      baseRevision: saved.revision,
    };
    if (changedDuringSave)
      content.value = { ...content.value, baseRevision: saved.revision };
    else {
      content.value = savedDraft;
      syncTaxonomy();
    }
    baseline.value = JSON.stringify(savedDraft);
    chosenRevision.value = saved.revision;
    message.value = changedDuringSave
      ? '已保存上一刻的草稿，后续修改正在等待保存。'
      : `草稿已保存 · ${dateText(saved.updatedAt)}`;
    if (wasNew) {
      skipNextLoad = true;
      allowNavigation = true;
      await router.replace(`/${section.value}/${saved.id}`);
      allowNavigation = false;
      try {
        localStorage.removeItem(oldKey);
      } catch {
        recoveryWarning.value = '无法移除这份已保存内容的恢复副本。';
      }
    }
    persistRecovery();
    try {
      revisions.value = await api(`/admin/contents/${saved.id}/revisions`);
    } catch {
      message.value += ' 修订列表暂时无法刷新。';
    }
  } catch (e) {
    if (version !== loadVersion) return;
    error.value = e;
    autoPaused.value = true;
    if (e instanceof ApiFailure && e.status >= 400 && e.status < 500) {
      pendingSave.value = null;
      saveConflict.value = e.code === 'REVISION_CONFLICT';
    } else createUnknown.value = !record.value;
    persistRecovery();
  } finally {
    if (version === loadVersion) {
      saving.value = false;
      if (!autoPaused.value) scheduleAutosave();
    }
  }
}

async function publish() {
  if (!permissions.value.publish) return;
  if (
    busy.value ||
    saving.value ||
    !ready.value ||
    !record.value ||
    record.value.withdrawn ||
    pluginDisabled.value
  )
    return;
  const detail = dirty.value ? '当前未保存的修改不会包含在本次发布中。' : '';
  if (!(await confirmAction(`发布选中的已保存版本？${detail}`))) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  const revision = chosenRevision.value;
  try {
    const receipt = await publications.queue(
      {
        selections: [{ id: record.value.id, revision }],
        ...(permissions.value.override
          ? { reason: publishReason.value.trim() }
          : {}),
      },
      `content:${record.value.id}:${revision}`,
    );
    publishReason.value = '';
    message.value = receipt.resolved
      ? '已加入发布队列，可在发布记录查看进度。'
      : '这次发布之前已经提交过，已找回原任务，未重复发布。';
    record.value.publishedRevision = revision;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function withdraw() {
  if (!permissions.value.override) return;
  if (
    !record.value ||
    saving.value ||
    !(await confirmAction(
      '撤回这篇内容？系统将生成清理发布，包含它的历史版本将禁止回滚。',
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/contents/${record.value.id}/withdraw`, 'POST');
    message.value = '撤回已加入发布队列，请查看发布记录确认各站点结果。';
    record.value.withdrawn = true;
    record.value.publishedRevision = null;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function restore(revision: Revision) {
  if (
    dirty.value &&
    !(await confirmAction('用这个历史版本替换当前未保存的编辑？'))
  )
    return;
  content.value = {
    ...clone(revision.content),
    baseRevision: record.value!.revision,
  };
  content.value.features = {
    ...ContentFeaturesSchema.parse({}),
    ...content.value.features,
  };
  if (props.kind === 'link' && !content.value.features.link)
    content.value.features.link = { url: '', group: '朋友', logo: '' };
  syncTaxonomy();
  historical.value = null;
  message.value = '已载入历史内容，保存后会创建新版本。';
}
async function insert(item: MediaItem) {
  mobilePanel.value = 'edit';
  showMedia.value = false;
  await nextTick();
  if (mediaAnchor) {
    const inserted = editor.value?.insertAt(
      mediaAnchor,
      imageText(item, content.value.format),
    );
    editor.value?.release(mediaAnchor);
    mediaAnchor = undefined;
    if (!inserted)
      message.value = '原插入位置已改变，请在正文中选择位置后重新选择图片';
  } else editor.value?.insert(imageText(item, content.value.format));
}

function chooseTemplate(template: string) {
  if (props.kind !== 'page') return;
  const path = (
    {
      guestbook: '/ly',
      links: '/links',
      moments: '/moments',
      photos: '/photos',
      feeds: '/friends',
    } as Record<string, string>
  )[template];
  if (path) content.value.path = path;
}
function downloadContentDraft() {
  downloadLocal(
    `${content.value.title || '未命名'}-草稿.json`,
    JSON.stringify(content.value, null, 2),
    'application/json',
  );
}
function downloadDraft() {
  downloadLocal(
    `${content.value.title || '未命名草稿'}.${content.value.format === 'html' ? 'html' : 'md'}`,
    content.value.body,
  );
}
const conflictServer = ref<AdminContent | null>(null);
const conflictDiff = computed(() =>
  conflictServer.value
    ? revisionDifference(conflictServer.value.content, content.value)
    : null,
);
async function inspectConflict() {
  if (!record.value) return;
  try {
    conflictServer.value = await api(`/admin/contents/${record.value.id}`);
  } catch (e) {
    error.value = e;
  }
}
async function keepMyEdits() {
  if (
    !conflictServer.value ||
    !(await confirmAction(
      '已对照服务器最新版本，确定将当前编辑保存为新的草稿？',
    ))
  )
    return;
  record.value = conflictServer.value;
  content.value.baseRevision = conflictServer.value.revision;
  saveConflict.value = false;
  autoPaused.value = false;
  pendingSave.value = null;
  await save(false);
}
async function reload() {
  if (
    dirty.value &&
    !(await confirmAction('放弃当前未保存修改，重新读取服务器上的最新版本？'))
  )
    return;
  try {
    localStorage.removeItem(recoveryKey(owner.value, draftId()));
  } catch {
    recoveryWarning.value =
      '无法移除这份恢复副本，读取最新版本后请再检查本机副本。';
  }
  await load();
}
function confirmLeave() {
  if (allowNavigation) return true;
  if (
    busy.value ||
    saving.value ||
    uploads.value.some((x) => x.state === 'uploading')
  )
    return false;
  return !dirty.value || confirmAction('还有未保存的修改，确定离开编辑器？');
}
function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value || uploads.value.length || pendingSave.value) {
    persistRecovery();
    event.preventDefault();
    event.returnValue = '';
  }
}
function shortcut(event: KeyboardEvent) {
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') {
    event.preventDefault();
    if (ready.value && !busy.value) void save();
  }
}
onBeforeRouteLeave(confirmLeave);
onBeforeRouteUpdate(confirmLeave);
watch(() => [props.id, props.kind], load, { immediate: true });
watch(content, scheduleAutosave, { deep: true });
watch(
  () => content.value.format,
  (value) => {
    if (value === 'html' && editorMode.value === 'visual')
      void switchEditor('source');
  },
);
watch([busy, recovery, pluginDisabled, composing, editorSwitching], () => {
  if (!busy.value && !recovery.value && !pluginDisabled.value) {
    for (const batch of new Set(uploads.value.map(uploadBatch)))
      flushUploads(batch);
    scheduleAutosave();
  }
});
watch(
  () => currentOwner(),
  (username) => {
    clearTimeout(autosaveTimer);
    if (username && username !== owner.value) void load();
    else if (username) scheduleAutosave();
  },
);
onMounted(() => {
  window.addEventListener('beforeunload', beforeUnload);
  window.addEventListener('keydown', shortcut);
});
onBeforeUnmount(() => {
  loadVersion++;
  clearTimeout(aiTimer);
  clearTimeout(autosaveTimer);
  persistRecovery();
  window.removeEventListener('beforeunload', beforeUnload);
  window.removeEventListener('keydown', shortcut);
});
</script>
<template>
  <header class="page-header editor-header">
    <div>
      <RouterLink class="back-link" :to="`/${section}`"
        >← {{ meta.title }}</RouterLink
      >
      <h1>
        {{ record ? '编辑' + meta.singular : meta.create }}
      </h1>
    </div>
    <div class="actions">
      <span class="save-state" role="status">{{
        saving
          ? '正在保存…'
          : busy
            ? '正在处理…'
            : saveConflict
              ? '保存已暂停：版本冲突'
              : autoPaused
                ? '自动保存已暂停'
                : dirty
                  ? ContentInputSchema.safeParse(content).success
                    ? '等待自动保存'
                    : '自动保存已暂停：待补全必填项'
                  : record
                    ? '已保存'
                    : ''
      }}</span
      ><button
        @click="save(false)"
        :disabled="
          busy ||
          saving ||
          composing ||
          editorSwitching ||
          !ready ||
          saveConflict ||
          !!recovery ||
          pluginDisabled
        "
      >
        保存草稿</button
      ><button
        v-if="permissions.publish"
        class="primary"
        @click="publish"
        :disabled="
          busy ||
          saving ||
          !ready ||
          !record ||
          record.withdrawn ||
          !chosenRevision ||
          pluginDisabled
        "
      >
        发布已保存版本</button
      ><button
        @click="submitReview"
        :disabled="
          busy ||
          saving ||
          composing ||
          !ready ||
          !!recovery ||
          saveConflict ||
          pluginDisabled ||
          !!record?.withdrawn
        "
      >
        提交审核
      </button>
    </div>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="pluginDisabled" class="notice">
    {{ meta.title }}功能已停用，现有草稿保留。<RouterLink
      v-if="permissions.manageSite"
      :to="`/plugins?plugin=${meta.plugin}`"
      >启用功能</RouterLink
    >后可继续保存和发布。
  </p>
  <p v-if="message" class="notice" role="status">
    {{ message }}
    <RouterLink v-if="message.includes('审核')" to="/reviews"
      >查看审核进度</RouterLink
    >
    <RouterLink v-if="message.includes('发布')" to="/releases"
      >查看发布记录</RouterLink
    >
  </p>
  <div v-if="saveConflict" class="notice">
    <p>
      服务器已有更新，你的编辑仍保留在这里。先下载完整草稿，再读取最新版本进行合并。
    </p>
    <div class="actions">
      <button @click="downloadContentDraft">下载完整草稿</button>
      <button @click="inspectConflict">对照服务器最新版本</button>
      <button @click="reload">读取最新版本</button>
    </div>
  </div>
  <div v-if="saveConflict && conflictServer && conflictDiff" class="notice">
    <p>服务器版本 {{ conflictServer.revision }} 与当前编辑的差异</p>
    <p v-for="field in conflictDiff.fields" :key="field.path">
      {{ metadataLabel(field.path) }}：{{ field.before }} → {{ field.after }}
    </p>
    <div v-if="conflictDiff.bodyChanged" class="compare-body">
      <section>
        <h3>服务器正文变化部分</h3>
        <pre>{{ conflictDiff.before.slice(0, 30000) }}</pre>
      </section>
      <section>
        <h3>当前编辑变化部分</h3>
        <pre>{{ conflictDiff.after.slice(0, 30000) }}</pre>
      </section>
    </div>
    <button @click="keepMyEdits" :disabled="saving">
      使用当前编辑建立新草稿
    </button>
  </div>
  <div v-if="createUnknown" class="notice">
    <p>
      新建请求的结果尚未核对，编辑和恢复副本仍保留。再次保存会先核对同一次操作，避免重复创建。
    </p>
    <button @click="save(false)" :disabled="saving">核对并继续保存</button>
    <button @click="downloadContentDraft">下载完整草稿</button>
  </div>
  <p v-if="autosaveBlocked.length" class="notice" role="status">
    自动保存已暂停：{{
      autosaveBlocked.join('、')
    }}还没填写完整。当前修改只保存在这台设备的恢复副本里，补全后会自动继续保存。<button
      @click="downloadContentDraft"
    >
      下载完整草稿
    </button>
  </p>
  <p v-if="recoveryWarning" class="notice" role="status">
    {{ recoveryWarning }}
    <button @click="downloadContentDraft">下载完整草稿</button>
  </p>
  <p v-if="recoveryNotice" class="notice" role="status">
    {{ recoveryNotice }}
  </p>
  <div v-if="recovery" class="notice">
    <p>此账号有未完成的编辑副本，恢复前可选择来源。</p>
    <label
      >恢复副本<select
        :value="selectedRecoveryKey"
        @change="selectRecovery(($event.target as HTMLSelectElement).value)"
      >
        <option
          v-for="item in recoveryChoices"
          :key="item.key"
          :value="item.key"
        >
          {{ dateText(item.draft.updatedAt) }} ·
          {{ item.ownDocument ? '本页面副本' : '其他页面副本' }} ·
          {{ item.draft.content.title || '未命名草稿' }}
        </option>
      </select></label
    >
    <p class="muted">
      选择要继续编辑的副本；若服务器已有新版，请先核对并合并修改。
    </p>
    <button @click="restoreRecovery">恢复编辑</button>
    <button @click="discardRecovery">丢弃所选副本</button>
  </div>
  <button
    v-if="!recovery && recoveryChoices.length"
    @click="selectRecovery(recoveryChoices[0]!.key)"
  >
    查看本机恢复副本（{{ recoveryChoices.length }}）
  </button>
  <PublishReason
    v-if="record && permissions.override"
    v-model="publishReason"
    :disabled="busy || saving"
    :required="
      error instanceof ApiFailure && error.code === 'OVERRIDE_REASON_REQUIRED'
    "
  />
  <p v-if="record && session?.role === 'editor'" class="muted">
    发布所选修订前须通过审核。<RouterLink to="/reviews"
      >查看投稿审核</RouterLink
    >
  </p>
  <p v-if="loading" role="status">正在读取内容…</p>
  <button v-else-if="!ready" @click="load">重新读取</button>
  <template v-if="ready"
    ><p v-if="record?.withdrawn" class="notice">
      这篇内容已申请撤回，可继续保存草稿；如需重新公开，请新建内容。
    </p>
    <fieldset
      class="editor-fields"
      :disabled="busy || pluginDisabled || !!recovery"
    >
      <label class="title-field"
        >{{
          kind === 'link'
            ? '网站名称'
            : kind === 'album'
              ? '相册名称'
              : kind === 'moment'
                ? '瞬间标题'
                : '标题'
        }}<input
          v-model="content.title"
          maxlength="240"
          :placeholder="
            kind === 'link'
              ? '朋友的网站叫什么'
              : kind === 'album'
                ? '为这组照片取个名字'
                : kind === 'moment'
                  ? '用一句话记下此刻'
                  : '给这篇内容起个标题'
          "
          :aria-invalid="!!fieldErrors.title"
          :aria-describedby="fieldErrors.title ? 'title-error' : undefined"
        /><small
          id="title-error"
          v-if="fieldErrors.title"
          class="field-error"
          >{{ fieldErrors.title }}</small
        ></label
      >
      <ContentFeaturesEditor
        v-if="content.features"
        v-model="content.features"
        :kind="kind"
        @template="chooseTemplate"
        :disabled="busy || pluginDisabled"
      />
      <div class="field-row">
        <label class="grow"
          >公开路径<input
            v-model="content.path"
            placeholder="/archives/my-post"
            :aria-invalid="!!fieldErrors.path"
            :aria-describedby="fieldErrors.path ? 'path-error' : undefined"
          /><small
            id="path-error"
            v-if="fieldErrors.path"
            class="field-error"
            >{{ fieldErrors.path }}</small
          ></label
        ><label
          >正文格式<select v-model="content.format">
            <option value="markdown">Markdown</option>
            <option value="html">HTML 原稿</option>
          </select></label
        >
      </div>
      <p v-if="content.format === 'html'" class="notice">
        保留 HTML
        原稿编辑，切换格式不会自动转换正文。保存会创建新版本，旧版本可从修订记录恢复。
      </p>
      <StorageSelect
        v-model="uploadStoragePolicyId"
        kind="image"
        label="新图片保存到"
        :disabled="uploads.some((task) => task.state === 'uploading')"
        @ready="uploadStorageReady = $event"
      />
      <div class="editor-tools">
        <div class="editor-mode" role="group" aria-label="正文编辑模式">
          <button
            type="button"
            :aria-pressed="editorMode === 'visual'"
            :disabled="
              content.format !== 'markdown' || composing || editorSwitching
            "
            @click="switchEditor('visual')"
          >
            可视化</button
          ><button
            type="button"
            :aria-pressed="editorMode === 'source'"
            :disabled="composing || editorSwitching"
            @click="switchEditor('source')"
          >
            源码
          </button>
        </div>
        <button type="button" @click="showTemplates = !showTemplates">
          {{ showTemplates ? '收起模板' : '写作模板' }}
        </button>
        <button type="button" @click="toggleAssets">
          {{ showAssets ? '收起附件' : '插入音视频或附件' }}
        </button>
        <button type="button" @click="toggleMedia">
          {{ showMedia ? '收起媒体' : '插入图片' }}</button
        ><button type="button" @click="downloadDraft">下载正文</button
        ><button
          v-if="kind === 'post' && permissions.manageSite"
          type="button"
          :disabled="
            !record ||
            dirty ||
            !ai?.enabled ||
            !ai.configured ||
            (!!aiJob && ['queued', 'running'].includes(aiJob.state))
          "
          @click="summarize"
        >
          生成阅读摘要
        </button>
        <div class="mobile-tabs" aria-label="编辑视图">
          <button
            type="button"
            :aria-pressed="mobilePanel === 'edit'"
            @click="mobilePanel = 'edit'"
          >
            编辑</button
          ><button
            type="button"
            :aria-pressed="mobilePanel === 'preview'"
            @click="mobilePanel = 'preview'"
          >
            预览
          </button>
        </div>
      </div>
      <div v-if="editorLoadError" class="notice" role="alert">
        <p>{{ editorLoadError }}</p>
        <button type="button" @click="downloadContentDraft">
          下载完整草稿
        </button>
        <button type="button" @click="reloadEditorPage">重新加载页面</button>
      </div>
      <p
        v-if="
          kind === 'post' &&
          permissions.manageSite &&
          (!ai?.enabled || !ai.configured)
        "
        class="muted"
      >
        <RouterLink to="/plugins?plugin=ai">配置 AI 摘要</RouterLink
        >后，可为已保存的正文生成摘要。
      </p>
      <p v-if="aiJob" class="notice" role="status">
        {{
          aiJob.state === 'succeeded'
            ? '摘要已保存为新草稿。读取最新版本后查看，尚未发布。'
            : aiJob.state === 'failed'
              ? '摘要未能生成，可在任务记录查看原因。'
              : '正在为已保存的第 ' +
                aiRevision +
                ' 版生成摘要；期间可继续编辑，结果不会覆盖后续修订。'
        }}
        <button
          v-if="aiJob.state === 'succeeded'"
          type="button"
          @click="reload"
        >
          读取最新版本</button
        ><RouterLink to="/plugins?tab=jobs&plugin=ai">查看摘要任务</RouterLink>
      </p>
      <MediaPicker
        v-if="showMedia"
        selectable
        delegate-uploads
        v-model:storage-policy-id="uploadStoragePolicyId"
        @files="selectedFiles"
        @select="insert"
      />
      <div v-if="uploads.length" class="upload-tasks" role="status">
        <p v-for="task in uploads" :key="task.operationId">
          {{ task.name }} ·
          {{
            task.state === 'uploading'
              ? `正在上传 ${task.progress}%`
              : task.state === 'ready'
                ? '已上传，等待按选择顺序插入'
                : task.error || '等待上传'
          }}
          <button
            v-if="task.state === 'failed'"
            type="button"
            @click="runUpload(task)"
          >
            核对并重试</button
          ><button
            v-if="task.state === 'ready' && task.anchor.valid === false"
            type="button"
            @click="selectUploadPosition(task)"
          >
            上传完成，在当前位置插入</button
          ><button
            v-if="task.state === 'failed' || task.state === 'ready'"
            type="button"
            @click="cancelUpload(task)"
          >
            取消插入
          </button>
        </p>
      </div>
      <TemplatePicker
        v-if="showTemplates"
        :content="content"
        :allow-apply="!record"
        @apply="applyWritingTemplate"
        @close="showTemplates = false"
      />
      <AssetPicker
        v-if="showAssets"
        :kinds="['audio', 'video', 'pdf']"
        @select="insertAsset"
      />
      <div
        :class="[
          'editor-grid',
          `show-${mobilePanel}`,
          { 'compact-editor': kind === 'moment' || kind === 'link' },
        ]"
      >
        <section class="source-panel">
          <div class="panel-heading">
            <span>{{
              kind === 'link'
                ? '网站介绍'
                : kind === 'album'
                  ? '相册介绍'
                  : kind === 'moment'
                    ? '此刻想说'
                    : '正文'
            }}</span
            ><span class="muted"
              >{{ content.body.length.toLocaleString() }} 字符</span
            >
          </div>
          <component
            :is="
              editorMode === 'visual' && content.format === 'markdown'
                ? VisualEditor
                : CodeEditor
            "
            ref="editor"
            v-model="content.body"
            :format="content.format"
            :disabled="busy || pluginDisabled || !!recovery"
            @upload="uploadFiles"
            @composition="composing = $event"
            @source="switchEditor('source', $event)"
            @ready="editorReady"
            @failed="editorSwitching = false"
          />
        </section>
        <Preview
          :body="content.body"
          :format="content.format"
          :title="content.title"
        />
      </div>
      <details class="settings-section">
        <summary>搜索展示</summary>
        <div class="form-grid">
          <label
            >搜索标题<input
              :value="seo.title"
              maxlength="240"
              :placeholder="content.title"
              @input="
                seo = {
                  ...seo,
                  title: ($event.target as HTMLInputElement).value,
                }
              " /></label
          ><label
            >规范网址<input
              :value="seo.canonical"
              type="url"
              placeholder="留空使用当前公开网址"
              @input="
                seo = {
                  ...seo,
                  canonical: ($event.target as HTMLInputElement).value,
                }
              " /></label
          ><label class="full-width"
            >搜索描述<textarea
              :value="seo.description"
              maxlength="1000"
              rows="3"
              :placeholder="content.excerpt || '留空使用阅读摘要或站点描述'"
              @input="
                seo = {
                  ...seo,
                  description: ($event.target as HTMLTextAreaElement).value,
                }
              "
            /></label
          ><label class="checkbox-label"
            ><input
              :checked="seo.noindex"
              type="checkbox"
              @change="
                seo = {
                  ...seo,
                  noindex: ($event.target as HTMLInputElement).checked,
                }
              "
            />请求搜索引擎不收录此内容</label
          >
        </div>
        <small
          >保存并发布所选版本后生效；不收录设置不会限制读者直接访问。</small
        >
      </details>
      <details class="settings-section">
        <summary>内容信息</summary>
        <div class="form-grid">
          <label class="full-width"
            >摘要<textarea
              v-model="content.excerpt"
              rows="3"
              maxlength="1000"
            /></label
          ><label
            >分类<input
              v-model="categories"
              placeholder="多个分类以逗号分隔" /></label
          ><label
            >标签<input
              v-model="tags"
              placeholder="多个标签以逗号分隔" /></label
          ><label class="full-width"
            >封面图片地址<input
              v-model="content.cover"
              type="url"
              placeholder="https://" /></label
          ><label
            >显示发布时间<input
              v-model="publishDate"
              type="datetime-local"
            /><small>留空时使用首次发布时间；不会定时发布。</small></label
          ><label
            >内容许可<input v-model="content.license" maxlength="200" /></label
          ><label class="checkbox-label"
            ><input
              v-model="content.commentEnabled"
              type="checkbox"
            />允许留言</label
          >
        </div>
      </details>
    </fieldset>
    <SchedulePublish
      v-if="record && permissions.publish"
      :content-id="record.id"
      :revision="chosenRevision"
      :disabled="busy || saving || record.withdrawn || pluginDisabled"
    />
    <details v-if="record" class="settings-section">
      <summary>
        {{ session?.role === 'author' ? '修订记录' : '修订记录与发布版本' }}
      </summary>
      <p v-if="permissions.publish" class="muted">
        选择一个已保存版本用于发布，或把历史内容载入编辑器后继续修改。
      </p>
      <div class="field-row">
        <label
          >对比起点<select v-model.number="compareFrom">
            <option v-for="r in revisions" :key="r.revision" :value="r.revision">
              版本 {{ r.revision }}
            </option>
          </select></label
        ><label
          >对比终点<select v-model.number="compareTo">
            <option :value="0">当前编辑内容</option>
            <option v-for="r in revisions" :key="r.revision" :value="r.revision">
              版本 {{ r.revision }}
            </option>
          </select></label
        >
      </div>
      <div v-if="comparison" class="revision-comparison">
        <p v-if="!comparison.bodyChanged && !comparison.fields.length">
          正文与内容信息相同。
        </p>
        <template v-if="comparison.bodyChanged"
          ><p>正文从第 {{ comparison.startLine }} 行开始变化</p>
          <div class="compare-body">
            <section>
              <h3>修改前</h3>
              <pre>{{ comparison.before.slice(0, 30000) || '（空）' }}</pre>
            </section>
            <section>
              <h3>修改后</h3>
              <pre>{{ comparison.after.slice(0, 30000) || '（空）' }}</pre>
            </section>
          </div>
          <p
            v-if="
              comparison.before.length > 30000 ||
              comparison.after.length > 30000
            "
          >
            此处显示前 30000 字符，可载入对应版本查看完整正文。
          </p></template
        >
        <table v-if="comparison.fields.length">
          <thead>
            <tr>
              <th>内容信息</th>
              <th>修改前</th>
              <th>修改后</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="field in comparison.fields" :key="field.path">
              <th>{{ metadataLabel(field.path) }}</th>
              <td>{{ field.before }}</td>
              <td>{{ field.after }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="revision-list">
        <div
          v-for="revision in revisions"
          :key="revision.revision"
          class="revision-row"
        >
          <label class="checkbox-label"
            ><input
              v-if="permissions.publish"
              v-model.number="chosenRevision"
              type="radio"
              name="revision"
              :disabled="busy"
              :value="revision.revision"
            />版本 {{ revision.revision }} · {{ dateText(revision.createdAt) }}
            <span v-if="record.publishedRevision === revision.revision"
              >（上次选定）</span
            ></label
          >
          <div class="actions">
            <button
              @click="
                historical =
                  historical === revision.content ? null : revision.content
              "
            >
              查看正文</button
            ><button @click="restore(revision)" :disabled="busy">
              载入编辑
            </button>
          </div>
        </div>
      </div>
      <Preview
        v-if="historical"
        :body="historical.body"
        :format="historical.format"
        :title="historical.title"
      />
      <details>
        <summary>内容标识</summary>
        <code>{{ record.id }}</code>
      </details>
    </details>
    <div
      v-if="
        permissions.manageSite &&
        record?.publishedRevision !== null &&
        record &&
        !record.withdrawn
      "
      class="withdraw-area"
    >
      <button class="danger-text" @click="withdraw" :disabled="busy || saving">
        撤回公开内容
      </button>
    </div>
  </template>
</template>

<style scoped>
.editor-mode {
  display: flex;
  gap: 0.2rem;
}
.editor-mode button[aria-pressed='true'] {
  background: var(--accent, #286044);
  color: white;
  border-color: var(--accent, #286044);
}

.compare-body {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 1rem;
}
.compare-body pre {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  max-height: 28rem;
  overflow: auto;
  background: var(--surface, #f5f6f3);
  padding: 1rem;
}
.revision-comparison td {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  max-width: 30rem;
}
.revision-comparison {
  overflow: auto;
}
@media (max-width: 700px) {
  .compare-body {
    grid-template-columns: 1fr;
  }
}
</style>

<script setup lang="ts">
import {
  computed,
  nextTick,
  onBeforeUnmount,
  onMounted,
  ref,
  watch,
} from 'vue';
import { onBeforeRouteLeave, useRoute, useRouter } from 'vue-router';
import type {
  InstalledTheme,
  ThemeOptions,
  ThemePreview,
  ThemeSnapshot,
  ThemeState,
  ThemeSetting,
  ThemeSettingsSchema,
} from '../../../../packages/contracts/src/themes';
import {
  api,
  ApiFailure,
  dateText,
  downloadLocal,
  send,
  session,
  sizeText,
} from '../api';
import { confirmAction } from '../confirmation';
import { initialThemeOptions, themeOptionErrors } from '../theme-form';
import ErrorMessage from '../components/ErrorMessage.vue';
import { publicationPermissions } from '../publication-permissions';

import PublishReason from '../components/PublishReason.vue';
import ThemeFields from '../components/ThemeFields.vue';
import { migrateThemeOptions } from '../../../../packages/theme-tools/src/settings';

const permissions = computed(() => publicationPermissions(session.value?.role));
const publishReason = ref('');

const route = useRoute(),
  router = useRouter();
const state = ref<ThemeState | null>(null),
  loading = ref(false),
  busy = ref('');
const error = ref<unknown>(null),
  loadError = ref<unknown>(null),
  message = ref('');
const editingDigest = ref(''),
  options = ref<ThemeOptions>({}),
  baseline = ref(''),
  configRevision = ref(0);
const fieldErrors = ref<Record<string, string>>({}),
  configConflict = ref(false),
  selectionConflict = ref(false);
const removedFields = ref<string[]>([]);
const resetFields = ref<string[]>([]),
  copySource = ref('');
const showInstall = ref(false),
  uploadFile = ref<File | null>(null),
  trusted = ref(false),
  uploadInput = ref<HTMLInputElement>();
const preview = ref<ThemePreview | null>(null),
  previewError = ref<unknown>(null),
  previewChecking = ref(false),
  previewFresh = ref(false);
const previewAccess = ref<{ url: string; expiresAt: string } | null>(null),
  accessUsed = ref(false),
  now = ref(Date.now());
let stateRequest = 0,
  previewRequest = 0,
  destroyed = false,
  refreshes = 0;
let timer: ReturnType<typeof setInterval>;
const editingTheme = computed(() =>
  state.value?.themes.find(
    (theme) => theme.packageDigest === editingDigest.value,
  ),
);
const selectedTheme = computed(() =>
  state.value?.themes.find(
    (theme) => theme.packageDigest === state.value?.selectedDigest,
  ),
);
const dirty = computed(
  () =>
    !!editingTheme.value && JSON.stringify(options.value) !== baseline.value,
);
const selectionChanged = computed(
  () => !!state.value && editingDigest.value !== state.value.selectedDigest,
);
const installed = computed(
  () => state.value?.themes.filter((theme) => theme.enabled) || [],
);
const unavailableThemes = computed(
  () => state.value?.themes.filter((theme) => !theme.enabled) || [],
);
const otherThemes = computed(() =>
  installed.value.filter(
    (theme) => theme.packageDigest !== editingDigest.value,
  ),
);
function olderVersion(source: string, target: string) {
  const a = source.split('.').map(Number),
    b = target.split('.').map(Number);
  for (let i = 0; i < 3; i++) {
    if (a[i] !== b[i]) return a[i]! < b[i]!;
  }
  return false;
}
const copySources = computed(
  () =>
    state.value?.themes.filter(
      (theme) =>
        theme.manifest.id === editingTheme.value?.manifest.id &&
        olderVersion(
          theme.manifest.version,
          editingTheme.value!.manifest.version,
        ) &&
        theme.packageDigest !== editingDigest.value,
    ) || [],
);
const previewExpired = computed(
  () =>
    !!preview.value &&
    (preview.value.state === 'expired' ||
      Date.parse(preview.value.expiresAt) <= now.value),
);
const previewStale = computed(() => {
  const item = preview.value,
    current = state.value;
  if (!item || !current) return false;
  const theme = current.themes.find(
    (t) => t.packageDigest === item.theme.packageDigest,
  );
  return (
    item.stale ||
    item.theme.packageDigest !== current.selectedDigest ||
    !theme ||
    theme.config.revision !== item.theme.configRevision
  );
});
const previewInProgress = computed(
  () =>
    !!preview.value &&
    ['queued', 'building'].includes(preview.value.state) &&
    !previewExpired.value &&
    !previewStale.value,
);
const canGenerate = computed(
  () =>
    permissions.value.manageSite &&
    !!editingTheme.value?.enabled &&
    !!state.value?.previewAvailable &&
    !dirty.value &&
    !selectionChanged.value &&
    !previewInProgress.value &&
    !busy.value &&
    !loading.value,
);
const canUsePreview = computed(
  () =>
    preview.value?.state === 'ready' &&
    !previewExpired.value &&
    !previewStale.value &&
    previewFresh.value &&
    !selectionChanged.value &&
    !dirty.value &&
    !!state.value?.previewAvailable,
);
const accessReady = computed(
  () =>
    !!previewAccess.value &&
    !accessUsed.value &&
    Date.parse(previewAccess.value.expiresAt) > now.value &&
    canUsePreview.value,
);
const canPublish = computed(
  () =>
    permissions.value.manageSite &&
    canUsePreview.value &&
    !busy.value &&
    !previewChecking.value &&
    !preview.value?.publishedReleaseId,
);
const previewLabel = computed(() => {
  if (!preview.value) return '';
  if (previewExpired.value) return '预览已过期';
  if (previewStale.value) return '需要重新预览';
  return {
    queued: '等待生成',
    building: '正在生成网站',
    ready: '可以查看网站',
    failed: '预览生成失败',
    expired: '预览已过期',
  }[preview.value.state];
});

function themeName(snapshot: ThemeSnapshot | null) {
  if (!snapshot) return '原有外观';
  return (
    state.value?.themes.find(
      (theme) => theme.packageDigest === snapshot.packageDigest,
    )?.manifest.name || '历史主题'
  );
}
function targetName(target: string) {
  return /cloudflare|^cf(?:-|$)/i.test(target)
    ? 'Cloudflare'
    : /edgeone|^eo(?:-|$)/i.test(target)
      ? 'EdgeOne'
      : target;
}
function targetStatus(value: string) {
  return (
    (
      {
        succeeded: '已上线',
        failed: '发布失败',
        unknown: '结果待核对',
        verifying: '正在核对',
        uploading: '正在上传',
        queued: '等待发布',
      } as Record<string, string>
    )[value] || '尚未确认'
  );
}
function readOptions(theme: InstalledTheme) {
  editingDigest.value = theme.packageDigest;
  options.value = initialThemeOptions(theme);
  baseline.value = JSON.stringify(options.value);
  configRevision.value = theme.config.revision;
  fieldErrors.value = {};
  configConflict.value = false;
  resetFields.value = [];
  removedFields.value = [];
  copySource.value = '';
}
function applyState(next: ThemeState, preserveDraft = true) {
  const oldSelection = state.value?.selectedDigest,
    keep = preserveDraft && dirty.value;
  state.value = next;
  if (
    keep &&
    next.themes.some((theme) => theme.packageDigest === editingDigest.value)
  )
    return;
  const selected = next.themes.find(
    (theme) => theme.enabled && theme.packageDigest === next.selectedDigest,
  );
  const open = next.themes.find(
    (theme) => theme.enabled && theme.packageDigest === editingDigest.value,
  );
  const theme =
    !preserveDraft || !open || oldSelection !== next.selectedDigest
      ? selected
      : open;
  if (
    theme &&
    (!preserveDraft ||
      theme.packageDigest !== editingDigest.value ||
      theme.config.revision !== configRevision.value)
  )
    readOptions(theme);
  else if (theme) return;
  else editingDigest.value = '';
}
function updateTheme(theme: InstalledTheme) {
  if (!state.value) return;
  const index = state.value.themes.findIndex(
    (item) => item.packageDigest === theme.packageDigest,
  );
  if (index === -1) state.value.themes.push(theme);
  else state.value.themes[index] = theme;
}
function begin(action: string) {
  busy.value = action;
  stateRequest++;
  previewRequest++;
  previewChecking.value = false;
  error.value = null;
  message.value = '';
  resetFields.value = [];
  removedFields.value = [];
}
function invalidatePreview() {
  previewRequest++;
  previewChecking.value = false;
  if (preview.value) preview.value = { ...preview.value, stale: true };
  previewAccess.value = null;
  previewFresh.value = false;
}
async function refreshState(preserveDraft = true, silent = false) {
  if (!silent) loading.value = true;
  const request = ++stateRequest;
  try {
    const result = await api<ThemeState>('/admin/themes');
    if (request !== stateRequest || destroyed) return;
    applyState(result, preserveDraft);
    loadError.value = null;
    selectionConflict.value = false;
  } catch (e) {
    if (request === stateRequest && !destroyed) loadError.value = e;
  } finally {
    if (!silent) loading.value = false;
  }
}
async function refreshPreview(id = preview.value?.id) {
  if (!id) return;
  const request = ++previewRequest;
  previewChecking.value = true;
  try {
    const result = await api<ThemePreview>(
      `/admin/theme-previews/${encodeURIComponent(id)}`,
    );
    if (request !== previewRequest || destroyed) return;
    preview.value = result;
    previewError.value = null;
    previewFresh.value = true;
  } catch (e) {
    if (request === previewRequest && !destroyed) {
      previewError.value = e;
      previewFresh.value = false;
    }
  } finally {
    if (request === previewRequest) previewChecking.value = false;
  }
}
async function discardChanges(text: string) {
  return !dirty.value || (await confirmAction(text));
}
async function selectTheme(theme: InstalledTheme) {
  if (
    !state.value ||
    busy.value ||
    !(await discardChanges('切换外观草稿会放弃当前未保存的配置，确定继续？'))
  )
    return;
  begin('select');
  try {
    const result = await send<ThemeState>('/admin/themes/selection', 'PUT', {
      packageDigest: theme.packageDigest,
      baseRevision: state.value.selectionRevision,
    });
    invalidatePreview();
    applyState(result, false);
    message.value = `已选择 ${theme.manifest.name}，可调整配置并预览。`;
    await nextTick();
    document
      .getElementById('theme-configuration')
      ?.scrollIntoView({ block: 'start', behavior: 'auto' });
  } catch (e) {
    error.value = e;
    selectionConflict.value =
      e instanceof ApiFailure && e.code === 'THEME_SELECTION_CONFLICT';
  } finally {
    busy.value = '';
  }
}
async function saveConfig() {
  const theme = editingTheme.value;
  if (!theme?.enabled || busy.value) return;
  fieldErrors.value = themeOptionErrors(theme.settingsSchema, options.value);
  if (Object.keys(fieldErrors.value).length) {
    error.value = new Error('请检查标出的外观配置。');
    await nextTick();
    document
      .querySelector<HTMLElement>('#theme-configuration [aria-invalid="true"]')
      ?.focus();
    return;
  }
  begin('save');
  try {
    const result = await send<InstalledTheme>(
      `/admin/themes/${theme.packageDigest}/config`,
      'PUT',
      { baseRevision: configRevision.value, options: options.value },
    );
    updateTheme(result);
    readOptions(result);
    invalidatePreview();
    message.value = '外观配置已保存，生成网站预览后可以发布。';
  } catch (e) {
    error.value = e;
    configConflict.value =
      e instanceof ApiFailure && e.code === 'THEME_CONFIG_CONFLICT';
  } finally {
    busy.value = '';
  }
}
function downloadConfig() {
  downloadLocal(
    `${editingTheme.value?.manifest.id || 'theme'}-config.json`,
    JSON.stringify(options.value, null, 2),
    'application/json',
  );
}
async function reloadDraft() {
  if (
    busy.value ||
    !(await discardChanges(
      '读取最新外观草稿会替换当前未保存的配置，确定继续？',
    ))
  )
    return;
  await refreshState(false);
  if (!loadError.value) {
    error.value = null;
    configConflict.value = false;
    selectionConflict.value = false;
  }
}
function configurationLabel(schema: ThemeSettingsSchema, path: string) {
  let properties = schema.properties,
    field: ThemeSetting | undefined;
  return path
    .replace(/\[(\d+)\]/g, '.$1')
    .split('.')
    .map((part) => {
      if (/^\d+$/.test(part)) {
        field = field?.items;
        properties = field?.properties || {};
        return `第 ${Number(part) + 1} 项`;
      }
      field = properties[part];
      properties = field?.properties || {};
      return field?.title || part;
    })
    .join(' / ');
}
async function copyConfig() {
  const theme = editingTheme.value,
    source = copySources.value.find(
      (item) => item.packageDigest === copySource.value,
    );
  if (
    !theme ||
    !source ||
    busy.value ||
    !(await confirmAction(
      `沿用 ${source.manifest.name} ${source.manifest.version} 的配置到当前草稿？未保存修改将被替换，请检查差异后再保存。`,
    ))
  )
    return;
  begin('copy');
  try {
    const result = migrateThemeOptions(
      theme.settingsSchema,
      source.config.options,
    );
    options.value = result.options;
    fieldErrors.value = {};
    resetFields.value = result.resetFields.map((path) =>
      configurationLabel(theme.settingsSchema, path),
    );
    removedFields.value = result.removedFields.map((path) =>
      configurationLabel(source.settingsSchema, path),
    );
    invalidatePreview();
    message.value = '旧版配置已载入当前草稿。检查后保存，再预览网站。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = '';
  }
}
async function openInstall(toggle = false) {
  showInstall.value = toggle ? !showInstall.value : true;
  if (showInstall.value) {
    await nextTick();
    document
      .getElementById('theme-install')
      ?.scrollIntoView({ block: 'start', behavior: 'auto' });
    uploadInput.value?.focus({ preventScroll: true });
  }
}
function sameSavedAppearance(snapshot: ThemeSnapshot | null) {
  if (
    !snapshot ||
    !selectedTheme.value ||
    snapshot.packageDigest !== selectedTheme.value.packageDigest
  )
    return false;
  const stable = (value: ThemeOptions) =>
    JSON.stringify(
      Object.entries(value).sort(([a], [b]) => a.localeCompare(b)),
    );
  return (
    stable(snapshot.options) ===
    stable(initialThemeOptions(selectedTheme.value))
  );
}
function chooseUpload(event: Event) {
  uploadFile.value = (event.target as HTMLInputElement).files?.[0] || null;
  trusted.value = false;
}
async function installTheme() {
  if (!uploadFile.value || !trusted.value || busy.value) return;
  if (!uploadFile.value.name.endsWith('.sedge-theme.zip')) {
    error.value = new Error('请选择 .sedge-theme.zip 格式的主题包。');
    return;
  }
  const form = new FormData();
  form.set('file', uploadFile.value);
  form.set('trusted', 'true');
  begin('install');
  try {
    const theme = await api<InstalledTheme>('/admin/themes/install', {
      method: 'POST',
      body: form,
    });
    updateTheme(theme);
    uploadFile.value = null;
    trusted.value = false;
    if (uploadInput.value) uploadInput.value.value = '';
    showInstall.value = false;
    message.value = `已安装 ${theme.manifest.name} ${theme.manifest.version}，可从主题列表选择。`;
    await refreshState(true, true);
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = '';
  }
}
async function uninstallTheme(theme: InstalledTheme) {
  if (
    !state.value ||
    busy.value ||
    theme.packageDigest === state.value.selectedDigest ||
    !(await confirmAction(
      `卸载 ${theme.manifest.name} ${theme.manifest.version}？它将从可选主题中移除，已发布的网站不会随之更换外观。`,
    ))
  )
    return;
  if (
    editingDigest.value === theme.packageDigest &&
    !(await discardChanges('此主题还有未保存的配置。放弃修改并卸载？'))
  )
    return;
  begin('uninstall');
  try {
    await send(`/admin/themes/${theme.packageDigest}`, 'DELETE');
    updateTheme({ ...theme, enabled: false });
    applyState(state.value);
    message.value = `已卸载 ${theme.manifest.name} ${theme.manifest.version}。`;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = '';
  }
}
async function generatePreview() {
  if (!canGenerate.value || !state.value || !editingTheme.value) return;
  begin('preview');
  previewRequest++;
  previewChecking.value = false;
  previewAccess.value = null;
  try {
    const result = await send<ThemePreview>('/admin/theme-previews', 'POST', {
      packageDigest: editingTheme.value.packageDigest,
      configRevision: configRevision.value,
      selectionRevision: state.value.selectionRevision,
    });
    preview.value = result;
    previewFresh.value = true;
    previewError.value = null;
    await router.replace({ query: { ...route.query, preview: result.id } });
    await nextTick();
    document
      .getElementById('theme-preview-title')
      ?.scrollIntoView({ block: 'start', behavior: 'auto' });
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = '';
  }
}
async function prepareAccess() {
  if (!canUsePreview.value || !preview.value || busy.value) return;
  begin('access');
  try {
    const result = await send<{ url: string; expiresAt: string }>(
      `/admin/theme-previews/${preview.value.id}/access`,
      'POST',
    );
    const url = new URL(result.url);
    if (
      !['http:', 'https:'].includes(url.protocol) ||
      url.hostname === window.location.hostname
    )
      throw new Error('预览地址不可用，请检查独立预览服务设置。');
    previewAccess.value = result;
    accessUsed.value = false;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = '';
  }
}
async function publishPreview() {
  if (!canPublish.value || !preview.value) return;
  const id = preview.value.id;
  if (
    !(await confirmAction(
      `将预览中的 ${themeName(preview.value.theme)} ${preview.value.theme.version} 发布到网站？发布进度会按站点分别记录。`,
    ))
  )
    return;
  begin('publish');
  try {
    const result = await send<{ releaseId: string; generation: number }>(
      `/admin/theme-previews/${id}/publish`,
      'POST',
      { reason: publishReason.value.trim() },
    );
    publishReason.value = '';
    if (preview.value?.id === id)
      preview.value = {
        ...preview.value,
        publishedReleaseId: result.releaseId,
      };
    message.value = '外观更新已加入发布队列，请在发布记录查看各站点结果。';
    await refreshState(true, true);
  } catch (e) {
    error.value = e;
    await refreshPreview(id);
  } finally {
    busy.value = '';
  }
}
async function restoreTheme(releaseId: string) {
  if (
    !state.value ||
    busy.value ||
    !(await confirmAction(
      '将这次发布的外观恢复为草稿？当前外观配置将被替换，网站内容选择保持不变。',
    ))
  )
    return;
  begin('restore');
  try {
    const result = await send<ThemeState>('/admin/themes/restore', 'POST', {
      releaseId,
      baseRevision: state.value.selectionRevision,
    });
    invalidatePreview();
    applyState(result, false);
    message.value = '历史外观已载入，预览后可以发布到网站。';
    await nextTick();
    document
      .getElementById('theme-configuration')
      ?.scrollIntoView({ block: 'start', behavior: 'auto' });
  } catch (e) {
    error.value = e;
    selectionConflict.value =
      e instanceof ApiFailure && e.code === 'THEME_SELECTION_CONFLICT';
  } finally {
    busy.value = '';
  }
}
function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value) {
    event.preventDefault();
    event.returnValue = '';
  }
}
onBeforeRouteLeave(
  () =>
    !busy.value &&
    (!dirty.value || confirmAction('外观配置还未保存，确定离开？')),
);
watch(
  () => route.query.preview,
  (value) => {
    const id = typeof value === 'string' ? value : undefined;
    if (id && preview.value?.id === id) return;
    previewRequest++;
    previewChecking.value = false;
    preview.value = null;
    previewFresh.value = false;
    previewAccess.value = null;
    previewError.value = null;
    if (id) void refreshPreview(id);
  },
  { immediate: true },
);
watch(session, (value, old) => {
  if (value && !old && !busy.value) {
    void refreshState();
    void refreshPreview();
  }
});
onMounted(() => {
  void refreshState();
  window.addEventListener('beforeunload', beforeUnload);
  timer = setInterval(() => {
    now.value = Date.now();
    if (document.hidden || busy.value || !session.value) return;
    if (
      !previewChecking.value &&
      preview.value &&
      !previewExpired.value &&
      preview.value.state !== 'failed'
    )
      void refreshPreview();
    if (++refreshes % 3 === 0) void refreshState(true, true);
  }, 3000);
});
onBeforeUnmount(() => {
  destroyed = true;
  stateRequest++;
  previewRequest++;
  clearInterval(timer);
  window.removeEventListener('beforeunload', beforeUnload);
});
</script>

<template>
  <header class="page-header">
    <h1>主题与外观</h1>
    <div class="actions">
      <a class="button" href="#theme-library">更换主题</a
      ><button :disabled="!!busy" @click="openInstall(true)">
        {{ showInstall ? '收起安装' : '安装主题' }}</button
      ><button :disabled="loading || !!busy" @click="refreshState()">
        {{ loading ? '正在读取…' : '刷新状态' }}
      </button>
    </div>
  </header>
  <ErrorMessage :error="error || loadError" />
  <p v-if="message" class="notice" role="status">
    {{ message }}
    <RouterLink v-if="message.includes('队列')" to="/releases"
      >查看发布记录</RouterLink
    >
  </p>
  <div v-if="configConflict" class="notice">
    <p>
      配置没有被覆盖，你的修改仍保留在这里。可先下载当前配置，再读取最新外观草稿进行合并。
    </p>
    <div class="actions">
      <button @click="downloadConfig">下载当前配置</button
      ><button :disabled="!!busy || loading" @click="reloadDraft">
        读取最新外观草稿
      </button>
    </div>
  </div>
  <div v-else-if="selectionConflict" class="notice">
    <p>请先重新读取主题状态，再选择或恢复外观。</p>
    <button :disabled="!!busy || loading" @click="refreshState()">
      重新读取主题状态
    </button>
  </div>
  <section
    v-if="showInstall"
    id="theme-install"
    class="theme-install form-section"
    aria-labelledby="theme-install-title"
  >
    <h2 id="theme-install-title">安装主题包</h2>
    <form @submit.prevent="installTheme">
      <fieldset :disabled="!!busy">
        <label
          >主题归档（.sedge-theme.zip）<input
            ref="uploadInput"
            type="file"
            accept=".sedge-theme.zip,application/zip"
            required
            @change="chooseUpload"
        /></label>
        <p v-if="uploadFile" class="muted">
          {{ uploadFile.name }} · {{ sizeText(uploadFile.size) }}
        </p>
        <p>主题包含会运行的模板与网页脚本，请只安装你信任来源的主题包。</p>
        <label class="checkbox-label"
          ><input
            v-model="trusted"
            type="checkbox"
            required
          />我已确认本次主题包的来源可信</label
        ><button class="primary" :disabled="!uploadFile || !trusted || !!busy">
          {{ busy === 'install' ? '正在安装…' : '上传并安装' }}
        </button>
      </fieldset>
    </form>
  </section>
  <p v-if="loading && !state" class="empty" role="status">
    正在读取主题与网站外观…
  </p>
  <button v-else-if="!state" :disabled="loading" @click="refreshState()">
    重新读取主题
  </button>
  <template v-if="state">
    <section class="theme-current" aria-labelledby="theme-current-title">
      <h2 id="theme-current-title">当前网站</h2>
      <p v-if="!state.current.length" class="muted">
        还没有已确认的外观发布。选择主题并预览后，可以发布到网站。
      </p>
      <div v-else class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>站点</th>
              <th>外观</th>
              <th>状态</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="current in state.current" :key="current.target">
              <td>{{ targetName(current.target) }}</td>
              <td>
                {{ themeName(current.theme) }}
                <span v-if="current.theme" class="muted">{{
                  current.theme.version
                }}</span>
                <small
                  v-if="!sameSavedAppearance(current.theme)"
                  class="theme-current-difference"
                  >与保存的外观草稿不同</small
                >
              </td>
              <td>{{ targetStatus(current.state) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <RouterLink
        v-if="state.current.length"
        class="theme-release-link"
        to="/releases"
        >查看各站点发布记录</RouterLink
      >
    </section>
    <div v-if="editingTheme" class="theme-workspace">
      <section
        id="theme-configuration"
        class="theme-configuration"
        aria-labelledby="theme-draft-title"
      >
        <div class="theme-section-heading">
          <div>
            <span class="muted">{{
              selectionChanged ? '正在编辑的配置' : '准备中的外观'
            }}</span>
            <h2 id="theme-draft-title">
              {{ editingTheme.manifest.name }}
              <small>{{ editingTheme.manifest.version }}</small>
            </h2>
          </div>
          <span class="save-state" role="status">{{
            busy === 'save' ? '正在保存…' : dirty ? '尚未保存' : '配置已保存'
          }}</span>
        </div>
        <p v-if="selectionChanged" class="notice">
          准备中的主题已改为
          {{
            selectedTheme?.manifest.name || '其他主题'
          }}。这里的配置修改仍保留，可保存后读取当前外观草稿。<button
            :disabled="!!busy || loading"
            @click="reloadDraft"
          >
            读取当前外观草稿
          </button>
        </p>
        <div v-if="!editingTheme.enabled" class="notice">
          <p>
            此主题已在其他窗口卸载，当前配置仍保留。可下载配置后选择其他主题。
          </p>
          <button @click="downloadConfig">下载当前配置</button>
        </div>
        <form @submit.prevent="saveConfig">
          <fieldset :disabled="!!busy || loading || !editingTheme.enabled">
            <ThemeFields
              :key="editingTheme.packageDigest"
              v-model="options"
              :schema="editingTheme.settingsSchema"
              :errors="fieldErrors"
              :disabled="!!busy || loading || !editingTheme.enabled"
            />
            <div class="actions theme-config-actions">
              <button
                :disabled="!dirty || !!busy || loading || !editingTheme.enabled"
              >
                {{ busy === 'save' ? '正在保存…' : '保存外观配置' }}</button
              ><button
                type="button"
                class="primary"
                :disabled="!canGenerate"
                @click="generatePreview"
              >
                {{
                  busy === 'preview'
                    ? '正在安排预览…'
                    : previewInProgress
                      ? '正在生成网站…'
                      : '预览网站'
                }}
              </button>
            </div>
          </fieldset>
        </form>
        <p class="muted theme-draft-hint">
          外观草稿在发布后才会用于网站；网站预览沿用已选定发布的文章版本。
        </p>
        <p v-if="dirty" class="muted">先保存配置，再生成网站预览。</p>
        <p v-if="!state.previewAvailable" class="notice">
          网站预览暂不可用。请由站点维护者配置独立预览服务后刷新；当前配置仍可保存。
        </p>
        <details v-if="copySources.length" class="settings-section">
          <summary>沿用旧版配置</summary>
          <div class="theme-copy-row">
            <label
              >配置来源<select v-model="copySource" :disabled="!!busy">
                <option value="">选择已安装的版本</option>
                <option
                  v-for="source in copySources"
                  :key="source.packageDigest"
                  :value="source.packageDigest"
                >
                  {{ source.manifest.name }} {{ source.manifest.version }}
                </option>
              </select></label
            ><button
              :disabled="!copySource || !!busy || !editingTheme.enabled"
              @click="copyConfig"
            >
              载入当前草稿
            </button>
          </div>
        </details>
        <div v-if="resetFields.length" class="notice">
          <p>以下配置恢复为此版本的默认值，请检查后保存：</p>
          <ul>
            <li v-for="field in resetFields" :key="field">{{ field }}</li>
          </ul>
        </div>
        <div v-if="removedFields.length" class="notice">
          <p>此版本不再使用以下旧配置：</p>
          <ul>
            <li v-for="field in removedFields" :key="field">{{ field }}</li>
          </ul>
        </div>
        <details class="settings-section">
          <summary>主题详情</summary>
          <dl class="theme-details">
            <dt>作者</dt>
            <dd>{{ editingTheme.manifest.author || '未提供' }}</dd>
            <dt>许可证</dt>
            <dd>{{ editingTheme.manifest.license }}</dd>
            <dt>安装时间</dt>
            <dd>{{ dateText(editingTheme.installedAt) }}</dd>
            <dt>主题标识</dt>
            <dd>
              <code>{{ editingTheme.manifest.id }}</code>
            </dd>
            <dt>包摘要</dt>
            <dd>
              <code>{{ editingTheme.packageDigest }}</code>
            </dd>
            <dt>配置版本</dt>
            <dd>{{ configRevision }}</dd>
          </dl>
        </details>
      </section>
      <aside class="theme-preview-area" aria-labelledby="theme-preview-title">
        <img
          v-if="editingTheme.screenshotUrl"
          class="theme-screenshot"
          :src="editingTheme.screenshotUrl"
          :alt="`${editingTheme.manifest.name} 主题截图`"
          loading="lazy"
        />
        <p v-else class="theme-no-screenshot">此主题未提供截图</p>
        <section class="theme-preview-status">
          <h2 id="theme-preview-title">网站预览</h2>
          <p v-if="!preview && !previewChecking && !previewError" class="muted">
            保存配置后生成预览，查看首页、文章、归档与搜索，再决定发布。
          </p>
          <p v-if="previewChecking && !preview" role="status">正在读取预览…</p>
          <ErrorMessage :error="previewError" />
          <p v-if="previewError" class="muted">
            暂时无法核对预览状态，重新读取后再发布。
          </p>
          <button
            v-if="previewError"
            :disabled="previewChecking || !!busy"
            @click="
              refreshPreview(
                typeof route.query.preview === 'string'
                  ? route.query.preview
                  : preview?.id,
              )
            "
          >
            重新读取预览
          </button>
          <template v-if="preview">
            <p class="theme-preview-label" role="status">{{ previewLabel }}</p>
            <p class="muted">
              {{ themeName(preview.theme) }} {{ preview.theme.version }} ·
              {{ preview.contentCount }} 篇内容
            </p>
            <p v-if="previewExpired" class="notice">
              预览已过期，请重新生成后查看或发布。
            </p>
            <p v-else-if="previewStale" class="notice">
              主题、配置或发布内容已改变，请使用当前保存的配置重新预览。
            </p>
            <p
              v-else-if="
                preview.state === 'queued' || preview.state === 'building'
              "
              class="muted"
            >
              网站正在准备中，完成后可打开查看。离开此页后仍会继续生成。
            </p>
            <p v-else-if="preview.state === 'failed'" class="notice">
              网站预览未能生成。可检查详情后重新生成。
            </p>
            <p v-else-if="preview.state === 'ready'" class="muted">
              可查看至 {{ dateText(preview.expiresAt) }}。
            </p>
            <PublishReason
              v-if="permissions.override && !preview.publishedReleaseId"
              v-model="publishReason"
              :disabled="!!busy"
              :required="
                error instanceof ApiFailure &&
                error.code === 'OVERRIDE_REASON_REQUIRED'
              "
            />
            <div class="actions theme-preview-actions">
              <button
                v-if="!accessReady"
                :disabled="!canUsePreview || !!busy"
                @click="prepareAccess"
              >
                {{ busy === 'access' ? '正在准备入口…' : '准备预览入口' }}
              </button>
              <a
                v-else
                class="button"
                :href="previewAccess!.url"
                target="_blank"
                rel="noopener noreferrer"
                @click="accessUsed = true"
                >在新窗口打开预览 ↗</a
              >
              <button
                v-if="permissions.manageSite && !preview.publishedReleaseId"
                class="primary"
                :disabled="!canPublish"
                @click="publishPreview"
              >
                {{ busy === 'publish' ? '正在提交发布…' : '发布此预览' }}
              </button>
              <button
                v-if="
                  previewExpired || previewStale || preview.state === 'failed'
                "
                :disabled="!canGenerate"
                @click="generatePreview"
              >
                重新生成预览
              </button>
            </div>
            <p v-if="preview.publishedReleaseId" class="notice">
              此预览已加入发布队列。<RouterLink to="/releases"
                >查看发布结果</RouterLink
              >
            </p>
            <details class="settings-section">
              <summary>预览详情</summary>
              <p>创建时间：{{ dateText(preview.createdAt) }}</p>
              <p>
                预览标识：<code>{{ preview.id }}</code>
              </p>
              <p>配置版本：{{ preview.theme.configRevision }}</p>
              <pre v-if="preview.error">{{ preview.error }}</pre>
              <button
                :disabled="previewChecking || !!busy"
                @click="refreshPreview()"
              >
                刷新预览状态
              </button>
            </details>
          </template>
        </section>
      </aside>
    </div>
    <section
      id="theme-library"
      class="theme-library"
      aria-labelledby="theme-library-title"
    >
      <div class="theme-section-heading">
        <h2 id="theme-library-title">更换主题</h2>
        <button :disabled="!!busy" @click="openInstall()">安装主题包</button>
      </div>
      <p v-if="!otherThemes.length" class="muted">
        没有其他可选主题。可安装新的主题包后在这里选择。
      </p>
      <ul v-else class="theme-catalog">
        <li v-for="theme in otherThemes" :key="theme.packageDigest">
          <img
            v-if="theme.screenshotUrl"
            class="theme-screenshot"
            :src="theme.screenshotUrl"
            :alt="`${theme.manifest.name} 主题截图`"
            loading="lazy"
          />
          <div v-else class="theme-no-screenshot">此主题未提供截图</div>
          <div class="theme-catalog-info">
            <h3>
              {{ theme.manifest.name }}
              <small>{{ theme.manifest.version }}</small>
            </h3>
            <p v-if="theme.manifest.description" class="muted">
              {{ theme.manifest.description }}
            </p>
            <div class="actions">
              <button :disabled="!!busy || loading" @click="selectTheme(theme)">
                {{
                  state.selectedDigest === theme.packageDigest
                    ? '配置当前选择'
                    : '选择并配置'
                }}</button
              ><button
                class="danger-text"
                :disabled="
                  !!busy || theme.packageDigest === state.selectedDigest
                "
                @click="uninstallTheme(theme)"
              >
                卸载
              </button>
            </div>
            <details>
              <summary>主题信息</summary>
              <p>
                {{ theme.manifest.author || '作者未提供' }} ·
                {{ theme.manifest.license }}
              </p>
              <p>
                <code>{{ theme.manifest.id }}</code>
              </p>
              <p>安装于 {{ dateText(theme.installedAt) }}</p>
            </details>
          </div>
        </li>
      </ul>
      <details v-if="unavailableThemes.length" class="settings-section">
        <summary>已卸载的主题</summary>
        <p class="muted">
          历史发布需要的文件仍保留。如需再次选择，请重新安装对应主题包。
        </p>
        <ul>
          <li v-for="theme in unavailableThemes" :key="theme.packageDigest">
            {{ theme.manifest.name }} {{ theme.manifest.version }}
          </li>
        </ul>
      </details>
    </section>
    <section class="theme-history" aria-labelledby="theme-history-title">
      <h2 id="theme-history-title">恢复历史外观</h2>
      <p v-if="!state.history.length" class="muted">
        发布外观后，可在这里恢复之前的主题与配置。
      </p>
      <div v-else class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>记录时间</th>
              <th>外观</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in state.history" :key="item.releaseId">
              <td>{{ dateText(item.createdAt) }}</td>
              <td>
                {{ themeName(item.theme) }}
                <span class="muted">{{ item.theme.version }}</span>
              </td>
              <td>
                <button
                  :disabled="!!busy || loading"
                  @click="restoreTheme(item.releaseId)"
                >
                  恢复为外观草稿
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </template>
</template>

<style>
@layer components {
  .theme-current {
    padding-bottom: 26px;
    border-bottom: 1px solid var(--line);
    margin-bottom: 32px;
  }
  .theme-current h2 {
    font-size: 17px;
    margin-bottom: 10px;
  }
  .theme-current table {
    margin-bottom: 10px;
  }
  .theme-current-difference {
    display: block;
    margin-top: 3px;
  }
  .theme-release-link {
    font-size: 14px;
  }
  .theme-workspace {
    display: grid;
    grid-template-columns: minmax(0, 1.45fr) minmax(260px, 1fr);
    gap: 38px;
    align-items: start;
  }
  .theme-section-heading {
    display: flex;
    align-items: start;
    justify-content: space-between;
    gap: 18px;
    margin-bottom: 22px;
  }
  .theme-section-heading h2 {
    margin: 5px 0 0;
  }
  .theme-section-heading .save-state {
    padding-top: 5px;
  }
  .theme-configuration,
  .theme-preview-area {
    min-width: 0;
  }
  .theme-configuration {
    scroll-margin-top: 24px;
  }
  .theme-field-group {
    border-top: 1px solid var(--line);
    padding: 22px 0;
  }
  .theme-field-group h3 {
    font-size: 15px;
    margin: 0 0 20px;
  }
  .theme-field {
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .theme-field .field-error {
    margin: 0;
  }
  .theme-number-control {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .theme-number-control input[type='range'] {
    min-width: 0;
    padding: 0;
    border: 0;
    accent-color: var(--accent);
  }
  .theme-number-control input[type='range'] + input {
    width: 105px;
    flex: none;
  }
  .theme-media-control {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .theme-media-control input {
    flex: 1;
    min-width: 0;
  }
  .theme-media-control button {
    flex: none;
  }
  .theme-config-actions {
    margin: 10px 0 16px;
  }
  .theme-draft-hint {
    font-size: 14px;
  }
  .theme-screenshot,
  .theme-no-screenshot {
    width: 100%;
    aspect-ratio: 16 / 10;
    object-fit: cover;
    object-position: top;
    border: 1px solid var(--line);
    border-radius: 3px;
    background: var(--soft);
  }
  .theme-no-screenshot {
    display: flex;
    align-items: center;
    justify-content: center;
    color: var(--muted);
    font-size: 14px;
    padding: 20px;
  }
  .theme-preview-status {
    padding-top: 24px;
  }
  .theme-preview-status h2 {
    font-size: 19px;
    margin-bottom: 14px;
  }
  .theme-preview-label {
    font-weight: 600;
    margin-bottom: 5px;
  }
  .theme-preview-actions {
    margin: 18px 0;
    align-items: stretch;
  }
  .theme-preview-actions > * {
    flex: 1 1 100%;
  }
  .theme-copy-row {
    display: flex;
    gap: 12px;
    align-items: end;
  }
  .theme-copy-row label {
    flex: 1;
  }
  .theme-copy-row button {
    flex: none;
  }
  .theme-details {
    display: grid;
    grid-template-columns: 82px minmax(0, 1fr);
    gap: 12px;
    font-size: 14px;
  }
  .theme-details dt {
    color: var(--muted);
  }
  .theme-details dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .theme-install fieldset {
    display: grid;
    gap: 14px;
    max-width: 650px;
  }
  .theme-install fieldset > button {
    justify-self: start;
  }
  .theme-install p {
    margin-bottom: 0;
  }
  .theme-library,
  .theme-history {
    margin-top: 44px;
    padding-top: 30px;
    border-top: 1px solid var(--line);
    scroll-margin-top: 24px;
  }
  .theme-catalog {
    list-style: none;
    padding: 0;
    margin: 0;
  }
  .theme-catalog > li {
    display: grid;
    grid-template-columns: 240px minmax(0, 1fr);
    gap: 24px;
    padding: 24px 0;
    border-bottom: 1px solid var(--line);
  }
  .theme-catalog > li:first-child {
    padding-top: 0;
  }
  .theme-catalog > li:last-child {
    border-bottom: 0;
  }
  .theme-catalog-info {
    min-width: 0;
  }
  .theme-catalog h3 {
    font-size: 19px;
    margin: 0 0 10px;
  }
  .theme-catalog details {
    font-size: 14px;
  }
  .theme-catalog details p {
    margin-bottom: 8px;
  }
}
@layer responsive {
  @media (max-width: 1100px) {
    .theme-workspace {
      grid-template-columns: minmax(0, 1fr);
    }
    .theme-preview-area {
      display: grid;
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
      gap: 24px;
    }
    .theme-preview-status {
      padding-top: 0;
    }
  }
  @media (max-width: 620px) {
    .theme-preview-area {
      grid-template-columns: minmax(0, 1fr);
    }
    .theme-catalog > li {
      grid-template-columns: minmax(0, 1fr);
      gap: 16px;
    }
    .theme-copy-row,
    .theme-media-control {
      flex-direction: column;
      align-items: stretch;
    }
    .theme-section-heading {
      flex-wrap: wrap;
    }
    .theme-details {
      grid-template-columns: 70px minmax(0, 1fr);
    }
  }
}
</style>

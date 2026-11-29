<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount } from 'vue';
import { onBeforeRouteLeave } from 'vue-router';
import { api, send, ApiFailure } from '../api';
import { confirmAction } from '../confirmation';
import ErrorMessage from '../components/ErrorMessage.vue';

type Engine = 'baidu' | 'indexnow' | 'google';
interface Settings {
  enabled: boolean;
  engines: Partial<Record<Engine, boolean>>;
  indexNowKeyLocation: string;
  proxy: string;
  googleAcknowledged: boolean;
}
interface Payload {
  settings: Settings;
  revision: number;
  credentials: Record<Engine, boolean>;
  limits?: Limits;
}
interface Limits {
  maxUrls: number;
  maxAttempts: number;
  googleBatch: number;
  googleNote: string;
  credentialDir: string;
}
const ENGINES: { id: Engine; name: string; file: string }[] = [
  { id: 'baidu', name: '百度', file: 'baidu.token' },
  { id: 'indexnow', name: '必应 / IndexNow', file: 'indexnow.key' },
  { id: 'google', name: 'Google', file: 'google-service-account.json' },
];

const settings = ref<Settings | null>(null),
  revision = ref(0),
  credentials = ref<Record<Engine, boolean>>({
    baidu: false,
    indexnow: false,
    google: false,
  }),
  limits = ref<Limits | null>(null),
  baseline = ref(''),
  loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null),
  message = ref('');

const dirty = computed(
  () => !!settings.value && JSON.stringify(settings.value) !== baseline.value,
);
async function load() {
  loading.value = true;
  error.value = null;
  try {
    const data = await api<Payload>('/admin/search-push');
    settings.value = {
      ...data.settings,
      engines: { ...(data.settings.engines || {}) },
    };
    revision.value = data.revision;
    credentials.value = data.credentials;
    if (data.limits) limits.value = data.limits;
    baseline.value = JSON.stringify(settings.value);
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function save() {
  if (!settings.value || busy.value) return;
  if (
    settings.value.enabled &&
    settings.value.engines.google &&
    !settings.value.googleAcknowledged
  ) {
    error.value = new ApiFailure(
      400,
      'GOOGLE_ACK',
      '启用 Google 前请先确认“普通文章不保证收录”。',
    );
    return;
  }
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    const data = await send<Payload>('/admin/search-push', 'PUT', {
      settings: settings.value,
      revision: revision.value,
    });
    settings.value = {
      ...data.settings,
      engines: { ...data.settings.engines },
    };
    revision.value = data.revision;
    credentials.value = data.credentials;
    baseline.value = JSON.stringify(settings.value);
    message.value = '推送设置已保存，下一次发布成功后生效。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value) {
    event.preventDefault();
    event.returnValue = '';
  }
}
onBeforeRouteLeave(
  () => !dirty.value || confirmAction('推送设置尚未保存，确定离开？'),
);
onMounted(() => {
  void load();
  window.addEventListener('beforeunload', beforeUnload);
});
onBeforeUnmount(() => {
  window.removeEventListener('beforeunload', beforeUnload);
});
</script>

<template>
  <header class="page-header">
    <h1>搜索推送</h1>
    <div class="actions">
      <span v-if="dirty" class="muted">尚未保存</span
      ><button @click="save" :disabled="busy || !settings">
        {{ busy ? '正在处理…' : '保存设置' }}
      </button>
    </div>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">{{ message }}</p>
  <p v-if="loading" role="status">正在读取推送设置…</p>
  <button v-if="!loading && !settings" @click="load">重新读取</button>

  <form v-if="settings" class="settings-form" @submit.prevent="save">
    <fieldset :disabled="busy">
      <section class="form-section">
        <h2>推送开关</h2>
        <p class="muted">
          发布全部目标成功后才推送，且只推本次新增或变更的地址（上限
          {{ limits?.maxUrls ?? 200 }} 条）。失败最多重试
          {{ limits?.maxAttempts ?? 3 }} 次；引擎明确拒绝时不再重试。
        </p>
        <label class="checkbox-field"
          ><input
            v-model="settings.enabled"
            type="checkbox"
          />启用搜索推送</label
        >
        <div v-if="settings.enabled" class="form-grid">
          <label v-for="engine in ENGINES" :key="engine.id">
            <span class="checkbox-field"
              ><input v-model="settings.engines[engine.id]" type="checkbox" />{{
                engine.name
              }}</span
            >
            <small v-if="credentials[engine.id]" class="muted"
              >凭据已就绪</small
            >
            <small v-else class="muted"
              >未检测到 {{ engine.file }}，推送时会跳过</small
            >
          </label>
        </div>
      </section>

      <section
        v-if="settings.enabled && settings.engines.google"
        class="form-section"
      >
        <h2>Google 的现实边界</h2>
        <p class="notice">
          {{ limits?.googleNote }}
        </p>
        <label class="checkbox-field"
          ><input
            v-model="settings.googleAcknowledged"
            type="checkbox"
          />我已了解 Google 不保证收录，仍要启用</label
        >
        <p class="muted">
          每次只提交最新的 {{ limits?.googleBatch ?? 5 }} 条，其余留给后续发布。
        </p>
      </section>

      <section v-if="settings.enabled" class="form-section">
        <h2>高级</h2>
        <div class="form-grid">
          <label class="full-width"
            >IndexNow 密钥地址<input
              v-model="settings.indexNowKeyLocation"
              type="url"
              placeholder="https://example.com/indexnow-key.txt"
            /><small class="muted">留空时由引擎按密钥自动推导。</small></label
          >
          <label class="full-width"
            >Google 代理<input
              v-model="settings.proxy"
              type="url"
              placeholder="http://127.0.0.1:10881"
            /><small class="muted"
              >只对 Google 生效；百度与 IndexNow 始终直连。只支持
              HTTP(S)，不能带账号密码与路径。</small
            ></label
          >
        </div>
      </section>

      <section class="form-section">
        <h2>凭据</h2>
        <p class="muted">
          令牌与服务账号放在服务器的
          <code>{{ limits?.credentialDir }}</code>
          目录，不会写入数据库，也不会出现在日志里。改完文件不需要重启。
        </p>
        <ul>
          <li v-for="engine in ENGINES" :key="engine.id">
            {{ engine.name }}：<code>{{ engine.file }}</code>
            <span class="muted">{{
              credentials[engine.id] ? '（已检测到）' : '（未检测到）'
            }}</span>
          </li>
        </ul>
      </section>
    </fieldset>
  </form>
</template>

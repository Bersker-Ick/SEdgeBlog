<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, onBeforeUnmount } from 'vue';
import { onBeforeRouteLeave } from 'vue-router';
import {
  SiteSettingsSchema,
  type SiteSettings,
} from '../../../../packages/contracts/src/index';
import { api, send, ApiFailure } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
const settings = ref<SiteSettings | null>(null),
  baseline = ref(''),
  busy = ref(false),
  loading = ref(false),
  error = ref<unknown>(null),
  message = ref('');
const dirty = computed(
  () => !!settings.value && JSON.stringify(settings.value) !== baseline.value,
);
async function load() {
  loading.value = true;
  error.value = null;
  try {
    settings.value = await api('/admin/settings');
    baseline.value = JSON.stringify(settings.value);
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function save() {
  const parsed = SiteSettingsSchema.safeParse(settings.value);
  if (!parsed.success) {
    error.value = new ApiFailure(
      400,
      'VALIDATION',
      '请检查站点信息与导航地址。',
      parsed.error.flatten(),
    );
    return;
  }
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    settings.value = await send('/admin/settings', 'PUT', parsed.data);
    baseline.value = JSON.stringify(settings.value);
    message.value = '设置已保存，发布后会更新公开页面。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function publish() {
  if (dirty.value) {
    error.value = new Error('请先保存设置，再更新公开页面。');
    return;
  }
  busy.value = true;
  error.value = null;
  try {
    await send('/admin/publish', 'POST', { selections: [] });
    message.value = '设置更新已加入发布队列。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function move(index: number, direction: number) {
  const nav = settings.value!.navigation;
  const target = index + direction;
  if (target < 0 || target >= nav.length) return;
  [nav[index], nav[target]] = [nav[target]!, nav[index]!];
}
function beforeUnload(event: BeforeUnloadEvent) {
  if (dirty.value) {
    event.preventDefault();
    event.returnValue = '';
  }
}
onBeforeRouteLeave(
  () => !dirty.value || confirmAction('设置还未保存，确定离开？'),
);
onMounted(() => {
  void load();
  window.addEventListener('beforeunload', beforeUnload);
});
onBeforeUnmount(() => window.removeEventListener('beforeunload', beforeUnload));
</script>
<template>
  <header class="page-header">
    <h1>外观与设置</h1>
    <div class="actions">
      <span v-if="dirty" class="muted">尚未保存</span
      ><button @click="save" :disabled="busy || !settings">
        {{ busy ? '正在处理…' : '保存设置' }}</button
      ><button
        class="primary"
        @click="publish"
        :disabled="busy || !settings || dirty"
      >
        更新公开页面
      </button>
    </div>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">
    {{ message }}
    <RouterLink v-if="message.includes('队列')" to="/releases"
      >查看发布记录</RouterLink
    >
  </p>
  <p v-if="loading" role="status">正在读取设置…</p>
  <button v-if="!loading && !settings" @click="load">重新读取</button>
  <form v-if="settings" @submit.prevent="save" class="settings-form">
    <fieldset :disabled="busy">
      <section class="form-section">
        <h2>站点信息</h2>
        <div class="form-grid">
          <label
            >站点名称<input
              v-model="settings.title"
              required
              maxlength="100" /></label
          ><label>作者<input v-model="settings.author" maxlength="100" /></label
          ><label class="full-width"
            >站点简介<textarea
              v-model="settings.description"
              rows="3"
              maxlength="400"
            /></label
          ><label class="full-width"
            >头像地址<input
              v-model="settings.avatar"
              type="url"
              placeholder="https://" /></label
          ><label class="full-width"
            >页脚文字<textarea
              v-model="settings.footer"
              rows="2"
              maxlength="500"
            />
          </label>
        </div>
      </section>
      <section class="form-section">
        <h2>阅读外观</h2>
        <div class="form-grid">
          <label
            >强调色
            <div class="color-control">
              <input
                type="color"
                v-model="settings.accent"
                aria-label="选择强调色"
              /><input
                v-model="settings.accent"
                pattern="#[0-9a-fA-F]{6}"
                aria-label="强调色十六进制值"
              /></div></label
          ><label
            >每页文章数<input
              v-model.number="settings.pageSize"
              type="number"
              min="5"
              max="30"
          /></label>
        </div>
      </section>
      <section class="form-section">
        <h2>顶部导航</h2>
        <div
          v-for="(item, index) in settings.navigation"
          :key="index"
          class="navigation-row"
        >
          <label
            >名称<input v-model="item.label" required maxlength="30" /></label
          ><label class="grow"
            >地址<input
              v-model="item.href"
              required
              placeholder="/archives 或 https://"
          /></label>
          <div class="actions">
            <button
              type="button"
              @click="move(index, -1)"
              :disabled="index === 0"
              :aria-label="`上移 ${item.label}`"
            >
              上移</button
            ><button
              type="button"
              @click="move(index, 1)"
              :disabled="index === settings.navigation.length - 1"
              :aria-label="`下移 ${item.label}`"
            >
              下移</button
            ><button
              type="button"
              @click="settings.navigation.splice(index, 1)"
              :aria-label="`移除 ${item.label}`"
            >
              移除
            </button>
          </div>
        </div>
        <button
          type="button"
          @click="settings.navigation.push({ label: '', href: '/' })"
          :disabled="settings.navigation.length >= 12"
        >
          添加导航
        </button>
      </section>
      <details class="settings-section">
        <summary>站点地址与互动服务</summary>
        <div class="form-grid">
          <label class="full-width"
            >公开站点地址<input
              v-model="settings.siteUrl"
              type="url"
              required
            /><small>用于文章规范地址与订阅链接。</small></label
          ><label class="full-width"
            >互动服务地址<input v-model="settings.apiUrl" type="url" /><small
              >读者留言与点赞使用的地址。留空时使用公开站点的同源地址。</small
            ></label
          >
        </div>
      </details>
    </fieldset>
  </form>
</template>

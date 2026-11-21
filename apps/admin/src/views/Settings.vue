<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, onBeforeUnmount } from 'vue';
import { onBeforeRouteLeave } from 'vue-router';
import { SiteSettingsSchema, type SiteSettings } from '@sedge/contracts';
import { api, send, session, ApiFailure } from '../api';
import { bindPublicationQueue } from '../publication-bindings';
import ErrorMessage from '../components/ErrorMessage.vue';
import NavigationEditor from '../components/NavigationEditor.vue';
import ScanPolicySettings from '../components/ScanPolicySettings.vue';
const settings = ref<SiteSettings | null>(null),
  baseline = ref(''),
  busy = ref(false),
  loading = ref(false),
  error = ref<unknown>(null),
  message = ref('');
const safeDomainsText = ref(''),
  donateImagesText = ref('');
const crypto = globalThis.crypto;
const publications = bindPublicationQueue({
  storage: localStorage,
  send,
  api,
  session,
  ApiFailure,
  newOperationId: () => crypto.randomUUID(),
});
function enhancementLines(
  name: 'safeLinkDomains' | 'donateImages',
  text: string,
) {
  if (settings.value?.enhancements)
    settings.value.enhancements[name] = text
      .split(/\r?\n/)
      .map((x) => x.trim())
      .filter(Boolean);
}
const dirty = computed(
  () => !!settings.value && JSON.stringify(settings.value) !== baseline.value,
);
async function load() {
  loading.value = true;
  error.value = null;
  try {
    settings.value = await api('/admin/settings');
    settings.value!.authors ??= [];
    settings.value!.categoryDefinitions ??= [];
    settings.value!.locale ??= 'zh-CN';
    settings.value!.adminUrl ??= '';
    settings.value!.enhancements ??= {
      navigation: false,
      pwa: false,
      codeFold: false,
      imageFold: false,
      safeLinks: false,
      safeLinkDomains: [],
      donateImages: [],
    };
    safeDomainsText.value =
      settings.value!.enhancements.safeLinkDomains.join('\n');
    donateImagesText.value =
      settings.value!.enhancements.donateImages.join('\n');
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
    const receipt = await publications.queue({ selections: [] }, 'settings');
    message.value = receipt.resolved
      ? '设置更新已加入发布队列。'
      : '这次发布之前已经提交过，已找回原任务，未重复发布。';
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
    <h1>站点设置</h1>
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
        <h2>文章列表</h2>
        <div class="form-grid">
          <label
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
        <NavigationEditor v-model="settings.navigation" :disabled="busy" />
      </section>
      <section class="form-section">
        <h2>作者</h2>
        <p v-if="!settings.authors?.length" class="muted">
          未单独指定作者的内容使用站点默认作者。
        </p>
        <div
          v-for="(author, index) in settings.authors"
          :key="index"
          class="ordered-item"
        >
          <div class="form-grid">
            <label
              >姓名<input
                v-model="author.name"
                required
                maxlength="100" /></label
            ><label>个人网站<input v-model="author.website" type="url" /></label
            ><label class="full-width"
              >头像地址<input v-model="author.avatar" type="url" /></label
            ><label class="full-width"
              >简介<textarea v-model="author.bio" maxlength="500" rows="2" />
            </label>
          </div>
          <details>
            <summary>作者标记</summary>
            <label
              >内容引用标记<input
                v-model="author.id"
                required
                maxlength="80"
              /><small>已被文章使用的标记应保持不变。</small></label
            >
          </details>
          <button type="button" @click="settings.authors!.splice(index, 1)">
            移除作者
          </button>
        </div>
        <button
          type="button"
          :disabled="(settings.authors?.length || 0) >= 50"
          @click="
            (settings.authors ??= []).push({
              id: crypto.randomUUID(),
              name: '',
              website: '',
              avatar: '',
              bio: '',
            })
          "
        >
          添加作者
        </button>
      </section>
      <section class="form-section">
        <h2>分类介绍</h2>
        <p class="muted">整理文章分类的层级、介绍与颜色。</p>
        <div
          v-for="(category, index) in settings.categoryDefinitions"
          :key="index"
          class="ordered-item"
        >
          <div class="form-grid">
            <label
              >分类名称<input
                v-model="category.name"
                required
                maxlength="60" /></label
            ><label
              >上级分类<select v-model="category.parent">
                <option value="">无上级分类</option>
                <option
                  v-for="parent in settings.categoryDefinitions!.filter(
                    (x) => x.name && x.name !== category.name,
                  )"
                  :key="parent.name"
                  :value="parent.name"
                >
                  {{ parent.name }}
                </option>
              </select></label
            ><label
              >分类颜色<input v-model="category.color" type="color" /></label
            ><label class="full-width"
              >分类介绍<textarea
                v-model="category.description"
                maxlength="500"
                rows="2"
              />
            </label>
          </div>
          <button
            type="button"
            @click="settings.categoryDefinitions!.splice(index, 1)"
          >
            移除分类介绍
          </button>
        </div>
        <button
          type="button"
          :disabled="(settings.categoryDefinitions?.length || 0) >= 200"
          @click="
            (settings.categoryDefinitions ??= []).push({
              name: '',
              parent: '',
              description: '',
              color: '#236957',
            })
          "
        >
          添加分类介绍
        </button>
      </section>
      <section v-if="settings.enhancements" class="form-section">
        <h2>阅读与访问</h2>
        <div class="form-grid">
          <label
            >默认语言<select v-model="settings.locale">
              <option value="zh-CN">简体中文</option>
              <option value="en">English</option>
            </select></label
          >
          <label class="checkbox-label"
            ><input
              v-model="settings.enhancements.navigation"
              type="checkbox"
            />连续页面导航</label
          ><label class="checkbox-label"
            ><input
              v-model="settings.enhancements.pwa"
              type="checkbox"
            />允许安装与离线阅读</label
          ><label class="checkbox-label"
            ><input
              v-model="settings.enhancements.codeFold"
              type="checkbox"
            />折叠长代码</label
          ><label class="checkbox-label"
            ><input
              v-model="settings.enhancements.imageFold"
              type="checkbox"
            />折叠正文图片</label
          ><label class="checkbox-label"
            ><input
              v-model="settings.enhancements.safeLinks"
              type="checkbox"
            />访问外部网站前显示提示</label
          >
          <label v-if="settings.enhancements.safeLinks" class="full-width"
            >无需提示的域名<textarea
              v-model="safeDomainsText"
              rows="3"
              placeholder="每行一个域名，例如 example.com"
              @input="enhancementLines('safeLinkDomains', safeDomainsText)"
            />
          </label>
          <label class="full-width"
            >赞赏图片地址<textarea
              v-model="donateImagesText"
              rows="3"
              placeholder="每行一个 HTTP(S) 图片地址，最多 4 张"
              @input="enhancementLines('donateImages', donateImagesText)"
            />
          </label>
        </div>
        <p v-if="settings.enhancements.pwa" class="muted">
          离线副本在设备上保留，内容撤回后需设备联网更新，才能移除其缓存。
        </p>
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
          ><label class="full-width"
            >管理后台地址<input v-model="settings.adminUrl" type="url" /><small
              >公开站导航右侧“登录”入口指向的地址，例如
              https://admin.example.com。留空则不显示该入口。</small
            ></label
          >
        </div>
      </details>
    </fieldset>
  </form>
  <ScanPolicySettings v-if="settings" />
</template>

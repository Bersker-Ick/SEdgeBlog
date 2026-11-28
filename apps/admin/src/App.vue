<script setup lang="ts">
import { ref, onMounted, watch } from 'vue';
import { useRouter, useRoute } from 'vue-router';
import { api, send, session, ApiFailure } from './api';
import Login from './components/Login.vue';
import ErrorMessage from './components/ErrorMessage.vue';
import ConfirmDialog from './components/ConfirmDialog.vue';
import { confirmAction } from './confirmation';
import { pageLoadFailed } from './page-loading';
const router = useRouter(),
  route = useRoute();
const loading = ref(true),
  entered = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
// Preserve drafts while the same account reauthenticates, but never reuse another
// account's mounted pages (which can contain private cached records).
const workspaceIdentity = ref('');
watch(session, (value) => {
  if (value) {
    workspaceIdentity.value = `${value.accountId || value.username}:${value.role || ''}`;
    entered.value = true;
  }
});
async function bootstrap() {
  loading.value = true;
  error.value = null;
  try {
    session.value = await api('/admin/session');
  } catch (e) {
    if (!(e instanceof ApiFailure && e.status === 401)) error.value = e;
  } finally {
    loading.value = false;
  }
}
async function logout() {
  if (!(await confirmAction('退出当前写作会话？请先保存正在编辑的内容。')))
    return;
  busy.value = true;
  error.value = null;
  try {
    await send('/auth/logout', 'POST');
    session.value = null;
    entered.value = false;
    await router.replace('/posts');
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
onMounted(bootstrap);
function reloadWorkspace() {
  window.location.reload();
}
</script>
<template>
  <ConfirmDialog />
  <div v-if="loading" class="login-wrap" role="status">正在打开工作台…</div>
  <div v-else-if="!session" class="login-wrap">
    <Login
      :entered="entered"
      @authenticated="
        (value) => {
          session = value;
        }
      "
    />
  </div>
  <div
    v-if="entered"
    v-show="session"
    :key="workspaceIdentity"
    class="app-shell"
  >
    <a href="#main" class="skip-link">跳到主要内容</a>
    <aside class="sidebar">
      <a class="brand" href="/admin/">SEdgeBlog<span>写作工作台</span></a>
      <nav aria-label="工作台导航">
        <RouterLink
          to="/posts"
          :class="{ 'is-active': route.path.startsWith('/posts') }"
          >文章</RouterLink
        ><RouterLink
          to="/pages"
          :class="{ 'is-active': route.path.startsWith('/pages') }"
          >独立页面</RouterLink
        >
        <RouterLink
          to="/links"
          :class="{ 'is-active': route.path.startsWith('/links') }"
          >友链</RouterLink
        ><RouterLink
          to="/moments"
          :class="{ 'is-active': route.path.startsWith('/moments') }"
          >瞬间</RouterLink
        ><RouterLink
          to="/albums"
          :class="{ 'is-active': route.path.startsWith('/albums') }"
          >相册</RouterLink
        ><RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/feeds"
          >订阅源</RouterLink
        ><RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/plugins"
          >扩展功能</RouterLink
        >
        <RouterLink v-if="session?.role !== 'author'" to="/comments"
          >留言审核</RouterLink
        ><RouterLink to="/media">媒体</RouterLink>
        <RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/themes"
          >主题与外观</RouterLink
        >
        <RouterLink v-if="session?.role !== 'author'" to="/releases"
          >发布记录</RouterLink
        ><RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/builder"
          >本机构建器</RouterLink
        ><RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/settings"
          >站点设置</RouterLink
        >
        <RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/settings/search-push"
          >搜索推送</RouterLink
        >
        <RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/storage"
          >存储位置</RouterLink
        >
        <RouterLink v-if="session?.role === 'owner'" to="/backups"
          >备份与导出</RouterLink
        >
        <RouterLink v-if="session?.role === 'owner'" to="/updates"
          >系统更新</RouterLink
        >
        <RouterLink v-if="session?.role === 'owner'" to="/operations"
          >日常维护</RouterLink
        >
        <RouterLink
          v-if="['owner', 'admin'].includes(session?.role || '')"
          to="/accounts"
          >团队</RouterLink
        >
        <RouterLink to="/ai">AI 连接</RouterLink>
        <RouterLink to="/security">账号安全</RouterLink>
        <RouterLink to="/reviews">投稿审核</RouterLink>
        <RouterLink to="/analytics">访问统计</RouterLink>
      </nav>
      <div class="account">
        <span>{{ session?.username }}</span
        ><button @click="logout" :disabled="busy">退出</button>
      </div>
    </aside>
    <main id="main" tabindex="-1">
      <div v-if="pageLoadFailed" class="notice" role="alert">
        <p>页面暂时无法打开。请先保存当前修改，再重新加载页面。</p>
        <button type="button" @click="reloadWorkspace">重新加载页面</button>
      </div>
      <ErrorMessage v-if="session" :error="error" /><RouterView />
    </main>
  </div>
</template>

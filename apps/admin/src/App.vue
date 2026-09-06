<script setup lang="ts">
import { ref, onMounted, watch } from 'vue';
import { useRouter, useRoute } from 'vue-router';
import { api, send, session, ApiFailure } from './api';
import ErrorMessage from './components/ErrorMessage.vue';
import ConfirmDialog from './components/ConfirmDialog.vue';
import { confirmAction } from './confirmation';
const router = useRouter(),
  route = useRoute();
const loading = ref(true),
  entered = ref(false),
  busy = ref(false),
  error = ref<unknown>(null);
const username = ref(''),
  password = ref('');
watch(session, (value) => {
  if (value) entered.value = true;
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
async function login() {
  busy.value = true;
  error.value = null;
  try {
    session.value = await send('/auth/login', 'POST', {
      username: username.value,
      password: password.value,
    });
    password.value = '';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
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
</script>
<template>
  <ConfirmDialog />
  <div v-if="loading" class="login-wrap" role="status">正在打开工作台…</div>
  <div v-else-if="!session" class="login-wrap">
    <form class="login-form" @submit.prevent="login">
      <span class="brand">SEdgeBlog</span>
      <h1>{{ entered ? '继续写作' : '登录工作台' }}</h1>
      <p v-if="entered" class="muted">会话已结束。重新登录后可继续当前编辑。</p>
      <ErrorMessage :error="error" />
      <label
        >用户名<input
          v-model="username"
          autocomplete="username"
          required
          autofocus
      /></label>
      <label
        >密码<input
          v-model="password"
          type="password"
          autocomplete="current-password"
          required
      /></label>
      <button class="primary" :disabled="busy">
        {{ busy ? '正在登录…' : '登录' }}
      </button>
    </form>
  </div>
  <div v-if="entered" v-show="session" class="app-shell">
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
        ><RouterLink to="/feeds">订阅源</RouterLink
        ><RouterLink to="/plugins">扩展功能</RouterLink>
        <RouterLink to="/comments">留言审核</RouterLink
        ><RouterLink to="/media">媒体</RouterLink>
        <RouterLink to="/themes">主题与外观</RouterLink>
        <RouterLink to="/releases">发布记录</RouterLink
        ><RouterLink to="/settings">站点设置</RouterLink>
        <RouterLink to="/backups">备份与导出</RouterLink>
        <RouterLink to="/operations">日常维护</RouterLink>
        <RouterLink to="/accounts">账号</RouterLink>
      </nav>
      <div class="account">
        <span>{{ session?.username }}</span
        ><button @click="logout" :disabled="busy">退出</button>
      </div>
    </aside>
    <main id="main" tabindex="-1">
      <ErrorMessage v-if="session" :error="error" /><RouterView />
    </main>
  </div>
</template>

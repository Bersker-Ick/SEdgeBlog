<script setup lang="ts">
import { ref, onMounted } from 'vue';
import { api, send, session, dateText } from '../api';
import { confirmAction } from '../confirmation';
import ErrorMessage from '../components/ErrorMessage.vue';
const accounts = ref<{ username: string }[]>([]),
  sessions = ref<{ id: string; expiresAt: string; current: boolean }[]>([]);
const currentPassword = ref(''),
  password = ref(''),
  username = ref(''),
  newPassword = ref(''),
  busy = ref(false),
  error = ref<unknown>(null),
  message = ref('');
async function load() {
  try {
    [accounts.value, sessions.value] = await Promise.all([
      api<typeof accounts.value>('/admin/accounts'),
      api<typeof sessions.value>('/admin/account/sessions'),
    ]);
  } catch (e) {
    error.value = e;
  }
}
async function act(fn: () => Promise<void>) {
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await fn();
    currentPassword.value = '';
    if (session.value) await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function changePassword() {
  if (
    !(await confirmAction(
      '修改密码后，所有设备上的此账号都需要重新登录。继续？',
    ))
  )
    return;
  await act(async () => {
    await send('/admin/accounts/password', 'PUT', {
      currentPassword: currentPassword.value,
      password: password.value,
    });
    password.value = '';
    session.value = null;
  });
}
async function create() {
  await act(async () => {
    await send('/admin/accounts', 'POST', {
      username: username.value,
      password: newPassword.value,
      currentPassword: currentPassword.value,
    });
    username.value = '';
    newPassword.value = '';
    message.value = '管理账号已创建。';
  });
}
async function remove(name: string) {
  if (!(await confirmAction(`删除管理账号「${name}」并退出它的所有会话？`)))
    return;
  await act(async () => {
    await send(`/admin/accounts/${encodeURIComponent(name)}`, 'DELETE', {
      currentPassword: currentPassword.value,
    });
    message.value = '账号已删除。';
  });
}
async function revoke(item: { id: string; current: boolean }) {
  if (!(await confirmAction('结束这个登录会话？'))) return;
  await act(async () => {
    await send(`/admin/account/sessions/${item.id}`, 'DELETE');
    if (item.current) session.value = null;
  });
}
onMounted(load);
</script>
<template>
  <header class="page-header"><h1>账号</h1></header>
  <ErrorMessage :error="error" />
  <p v-if="message" role="status">{{ message }}</p>
  <fieldset :disabled="busy" class="account-fields">
    <label
      >当前密码<input
        type="password"
        v-model="currentPassword"
        autocomplete="current-password"
      /><small>修改密码、创建和删除账号时需要验证。</small></label
    >
    <section class="settings-section">
      <h2>修改我的密码</h2>
      <form @submit.prevent="changePassword">
        <label
          >新密码<input
            type="password"
            v-model="password"
            minlength="12"
            maxlength="200"
            autocomplete="new-password"
            required /></label
        ><button :disabled="!currentPassword">修改密码</button>
      </form>
    </section>
    <section class="settings-section">
      <h2>管理账号</h2>
      <p class="muted">管理账号可以编辑内容、发布站点和修改设置。</p>
      <ul>
        <li v-for="item in accounts" :key="item.username">
          {{ item.username }}
          <span v-if="item.username === session?.username">（当前账号）</span
          ><button
            v-else
            class="danger-text"
            :disabled="!currentPassword"
            @click="remove(item.username)"
          >
            删除账号
          </button>
        </li>
      </ul>
      <details>
        <summary>新增管理账号</summary>
        <form @submit.prevent="create">
          <label
            >用户名<input
              v-model="username"
              required
              maxlength="80"
              autocomplete="off" /></label
          ><label
            >初始密码<input
              type="password"
              v-model="newPassword"
              minlength="12"
              maxlength="200"
              autocomplete="new-password"
              required /></label
          ><button :disabled="!currentPassword">创建账号</button>
        </form>
      </details>
    </section>
    <section class="settings-section">
      <h2>我的登录会话</h2>
      <ul>
        <li v-for="item in sessions" :key="item.id">
          <span
            >{{ item.current ? '当前会话' : '其他会话' }} ·
            {{ dateText(item.expiresAt) }} 到期</span
          ><button @click="revoke(item)">结束会话</button>
        </li>
      </ul>
    </section>
  </fieldset>
</template>
<style scoped>
.account-fields {
  border: 0;
  padding: 0;
  max-width: 760px;
}
form {
  display: grid;
  gap: 14px;
  max-width: 460px;
}
form button {
  justify-self: start;
}
li {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 0;
}
ul {
  padding: 0;
  list-style: none;
}
</style>

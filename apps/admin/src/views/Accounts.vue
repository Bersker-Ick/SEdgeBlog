<script setup lang="ts">
import { ref, onMounted, computed } from 'vue';
import { api, send, session } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import { confirmAction } from '../confirmation';
type Role = 'owner' | 'admin' | 'editor' | 'author';
type Account = {
  id: string;
  username: string;
  role: Role;
  status: string;
  version: number;
  contentCount: number;
  mediaCount: number;
};
const accounts = ref<Account[]>([]),
  currentPassword = ref(''),
  username = ref(''),
  password = ref(''),
  role = ref<Role>('author'),
  busy = ref(false),
  error = ref<unknown>(null),
  message = ref(''),
  transferTo = ref(''),
  selected = ref<Account | null>(null),
  nextRole = ref<Role>('author');
const labels: Record<Role, string> = {
  owner: '所有者',
  admin: '管理员',
  editor: '编辑',
  author: '作者',
};
const allowedRoles = computed<Role[]>(() =>
  session.value?.role === 'owner'
    ? ['author', 'editor', 'admin', 'owner']
    : ['author', 'editor'],
);
async function load() {
  try {
    accounts.value = await api('/admin/accounts');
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
    selected.value = null;
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function create() {
  await act(async () => {
    await send('/admin/accounts', 'POST', {
      username: username.value,
      password: password.value,
      currentPassword: currentPassword.value,
      role: role.value,
    });
    username.value = '';
    password.value = '';
    message.value = '账号已创建。';
  });
}
async function changeRole() {
  if (!selected.value) return;
  const item = selected.value;
  if (
    !(await confirmAction(
      `将「${item.username}」设为${labels[nextRole.value]}？该账号需要重新登录。`,
    ))
  )
    return;
  await act(async () => {
    await send(`/admin/accounts/${item.id}/role`, 'PATCH', {
      operationId: crypto.randomUUID(),
      baseVersion: item.version,
      value: nextRole.value,
    });
    message.value = '角色已更新。';
  });
}
async function toggle(item: Account) {
  if (
    !(await confirmAction(
      `${item.status === 'active' ? '停用' : '启用'}「${item.username}」？`,
    ))
  )
    return;
  await act(async () => {
    await send(`/admin/accounts/${item.id}/status`, 'PATCH', {
      operationId: crypto.randomUUID(),
      baseVersion: item.version,
      value: item.status === 'active' ? 'disabled' : 'active',
    });
    message.value = '账号状态已更新。';
  });
}
async function remove() {
  if (!selected.value) return;
  const item = selected.value;
  if (
    !(await confirmAction(
      `删除「${item.username}」？其内容和素材将交给所选账号，历史署名保留。`,
    ))
  )
    return;
  await act(async () => {
    await send(
      `/admin/accounts/${encodeURIComponent(item.username)}`,
      'DELETE',
      {
        currentPassword: currentPassword.value,
        ...(transferTo.value ? { transferTo: transferTo.value } : {}),
      },
    );
    message.value = '账号已删除。';
  });
}
function edit(item: Account) {
  selected.value = item;
  nextRole.value = item.role;
  transferTo.value = '';
}
onMounted(load);
</script>
<template>
  <header class="page-header">
    <h1>团队</h1>
    <RouterLink to="/security">我的账号安全</RouterLink>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" role="status">{{ message }}</p>
  <div class="table-scroll">
    <table>
      <thead>
        <tr>
          <th>账号</th>
          <th>角色</th>
          <th>状态</th>
          <th>内容</th>
          <th>素材</th>
          <th>操作</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="item in accounts" :key="item.id">
          <td>
            {{ item.username }}
            <small v-if="item.id === session?.accountId">（我）</small>
          </td>
          <td>{{ labels[item.role] }}</td>
          <td>{{ item.status === 'active' ? '可登录' : '已停用' }}</td>
          <td>{{ item.contentCount }}</td>
          <td>{{ item.mediaCount }}</td>
          <td>
            <button :disabled="busy" @click="edit(item)">管理</button
            ><button
              v-if="item.id !== session?.accountId"
              :disabled="busy"
              @click="toggle(item)"
            >
              {{ item.status === 'active' ? '停用' : '启用' }}
            </button>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
  <section v-if="selected" class="settings-section">
    <h2>管理 {{ selected.username }}</h2>
    <form @submit.prevent="changeRole">
      <label
        >角色<select v-model="nextRole">
          <option v-for="r in allowedRoles" :key="r" :value="r">
            {{ labels[r] }}
          </option>
        </select></label
      ><button :disabled="busy || nextRole === selected.role">更新角色</button>
    </form>
    <details v-if="selected.id !== session?.accountId">
      <summary>删除账号</summary>
      <form @submit.prevent="remove">
        <label v-if="selected.contentCount || selected.mediaCount"
          >内容和素材交给<select v-model="transferTo" required>
            <option value="" disabled>选择接收账号</option>
            <option
              v-for="item in accounts.filter(
                (x) => x.id !== selected?.id && x.status === 'active',
              )"
              :key="item.id"
              :value="item.id"
            >
              {{ item.username }}
            </option>
          </select></label
        ><label
          >我的当前密码<input
            v-model="currentPassword"
            type="password"
            autocomplete="current-password"
            required /></label
        ><button :disabled="busy" class="danger-text">删除账号</button>
      </form>
    </details>
  </section>
  <details class="settings-section">
    <summary>新增成员</summary>
    <form @submit.prevent="create">
      <label
        >用户名<input
          v-model="username"
          required
          maxlength="80"
          autocomplete="off" /></label
      ><label
        >角色<select v-model="role">
          <option v-for="r in allowedRoles" :key="r" :value="r">
            {{ labels[r] }}
          </option>
        </select></label
      ><label
        >初始密码<input
          v-model="password"
          type="password"
          required
          minlength="12"
          maxlength="200"
          autocomplete="new-password" /></label
      ><label
        >我的当前密码<input
          v-model="currentPassword"
          type="password"
          required
          autocomplete="current-password" /></label
      ><button class="primary" :disabled="busy">创建账号</button>
    </form>
  </details>
</template>
<style scoped>
.table-scroll {
  overflow-x: auto;
}
table {
  width: 100%;
  text-align: left;
}
th,
td {
  padding: 14px 8px;
  border-bottom: 1px solid var(--border);
}
td button + button {
  margin-left: 8px;
}
form {
  display: grid;
  gap: 14px;
  max-width: 460px;
  margin: 20px 0;
}
form button {
  justify-self: start;
}
summary {
  cursor: pointer;
  padding: 12px 0;
}
</style>

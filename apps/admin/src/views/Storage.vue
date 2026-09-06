<script setup lang="ts">
import {
  computed,
  ref,
  reactive,
  watch,
  onMounted,
  onUnmounted,
  nextTick,
} from 'vue';
import type {
  StoragePolicyPage,
  StoragePolicyView,
  StorageDriver,
  StorageConfig,
  StoragePolicyInput,
} from '../../../../packages/contracts/src/storage';
import { StorageConfigSchema } from '../../../../packages/contracts/src/storage';
import { api, send, session } from '../api';
import { storageDriverNames, storageKindNames } from '../storage';
import ErrorMessage from '../components/ErrorMessage.vue';
const data = ref<StoragePolicyPage | null>(null),
  loading = ref(false),
  busy = ref(false),
  error = ref<unknown>(null),
  message = ref(''),
  editing = ref(false),
  current = ref<StoragePolicyView | null>(null),
  nameInput = ref<HTMLInputElement | null>(null);
const form = reactive({
  name: '',
  driver: 'local-bundle' as StorageDriver,
  config: StorageConfigSchema.parse({}),
  enabled: true,
  allowedRoles: [
    'owner',
    'admin',
    'editor',
    'author',
  ] as StoragePolicyInput['allowedRoles'],
  allowedKinds: [
    'image',
    'audio',
    'video',
    'pdf',
  ] as StoragePolicyInput['allowedKinds'],
});
const credentialsMode = ref<'keep' | 'reference' | 'replace'>('reference'),
  credentials = reactive({
    accessKeyId: '',
    secretAccessKey: '',
    sessionToken: '',
  });
const roleNames = {
  owner: '所有者',
  admin: '管理员',
  editor: '编辑',
  author: '作者',
};
const external = computed(() => form.driver !== 'local-bundle');
let generation = 0,
  disposed = false,
  pending: { value: string; id: string } | undefined;
const pendingProbes = ref<Record<string, string>>({});
function probeKey(id: string, mode: 'read' | 'write') {
  const account = session.value?.accountId || session.value?.username;
  if (!account) throw Error('请先登录');
  return `sedge:storage-probe:${location.origin}:${account}:${id}:${mode}`;
}
function readPendingProbes(items: StoragePolicyView[]) {
  const records: Record<string, string> = {};
  for (const item of items)
    for (const mode of ['read', 'write'] as const) {
      const operationId = localStorage.getItem(probeKey(item.id, mode));
      if (operationId && /^[a-f0-9-]{36}$/.test(operationId))
        records[`${item.id}:${mode}`] = operationId;
    }
  pendingProbes.value = records;
}
function probeOperation(item: StoragePolicyView, mode: 'read' | 'write') {
  const key = `${item.id}:${mode}`,
    storageKey = probeKey(item.id, mode);
  const existing = localStorage.getItem(storageKey);
  const operationId =
    existing && /^[a-f0-9-]{36}$/.test(existing)
      ? existing
      : crypto.randomUUID();
  localStorage.setItem(storageKey, operationId);
  pendingProbes.value[key] = operationId;
  return operationId;
}
function requiresWriteProbe(item: StoragePolicyView) {
  return 'requiresWriteProbe' in item && item.requiresWriteProbe === true;
}
function clearCredentials() {
  credentials.accessKeyId = '';
  credentials.secretAccessKey = '';
  credentials.sessionToken = '';
}
function operation(value: unknown) {
  const text = JSON.stringify(value);
  if (!pending || pending.value !== text)
    pending = { value: text, id: crypto.randomUUID() };
  return pending.id;
}
async function load() {
  const turn = ++generation;
  loading.value = true;
  error.value = null;
  try {
    const result = await api<StoragePolicyPage>('/admin/storage-policies');
    if (!disposed && turn === generation) {
      data.value = result;
      if (result.canManage) readPendingProbes(result.items);
    }
  } catch (e) {
    if (turn === generation) error.value = e;
  } finally {
    if (turn === generation) loading.value = false;
  }
}
async function edit(item: StoragePolicyView | null) {
  if (!data.value?.canManage) return;
  current.value = item;
  Object.assign(form, {
    name: item?.name || '',
    driver: item?.driver || 'local-bundle',
    config: StorageConfigSchema.parse(item?.config || {}),
    enabled: item?.enabled ?? true,
    allowedRoles: [
      ...(item?.allowedRoles || ['owner', 'admin', 'editor', 'author']),
    ],
    allowedKinds: [
      ...(item?.allowedKinds || ['image', 'audio', 'video', 'pdf']),
    ],
  });
  credentialsMode.value = item?.credentialsConfigured ? 'keep' : 'reference';
  clearCredentials();
  pending = undefined;
  error.value = null;
  message.value = '';
  editing.value = true;
  await nextTick();
  nameInput.value?.focus();
}
function close() {
  editing.value = false;
  current.value = null;
  clearCredentials();
  pending = undefined;
}
function configForSave(): StorageConfig {
  const config = { ...form.config };
  if (!external.value) return StorageConfigSchema.parse({});
  if (credentialsMode.value === 'replace') config.credentialRef = '';
  return config;
}
async function save() {
  if (!data.value?.canManage || busy.value) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  const account = session.value?.accountId;
  try {
    const value = {
      name: form.name.trim(),
      config: configForSave(),
      allowedRoles: [...form.allowedRoles],
      allowedKinds: [...form.allowedKinds],
      enabled: form.enabled,
      ...(current.value
        ? { baseRevision: current.value.revision }
        : { driver: form.driver }),
      ...(external.value && credentialsMode.value === 'replace'
        ? {
            credentials: {
              accessKeyId: credentials.accessKeyId.trim(),
              secretAccessKey: credentials.secretAccessKey,
              ...(credentials.sessionToken
                ? { sessionToken: credentials.sessionToken }
                : {}),
            },
          }
        : {}),
    };
    const updated = await send<StoragePolicyView>(
      current.value
        ? `/admin/storage-policies/${current.value.id}`
        : '/admin/storage-policies',
      current.value ? 'PATCH' : 'POST',
      { ...value, operationId: operation(value) },
    );
    if (account !== session.value?.accountId) return;
    clearCredentials();
    close();
    await load();
    message.value = `${updated.name}已保存`;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function setDefault(item: StoragePolicyView) {
  if (!data.value?.canManage || busy.value) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/storage-policies/${item.id}/default`, 'POST', {
      operationId: operation({
        action: 'default',
        id: item.id,
        baseRevision: item.revision,
      }),
      baseRevision: item.revision,
    });
    pending = undefined;
    await load();
    message.value = `新上传默认保存到${item.name}`;
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function probe(item: StoragePolicyView, mode: 'read' | 'write') {
  if (!data.value?.canManage || busy.value) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  const account = session.value?.accountId || session.value?.username;
  try {
    const storageKey = probeKey(item.id, mode);
    const result = await send<{
      ok: boolean;
      message: string;
      retrySameOperation?: boolean;
    }>(`/admin/storage-policies/${item.id}/probe`, 'POST', {
      operationId: probeOperation(item, mode),
      mode,
    });
    if (account !== (session.value?.accountId || session.value?.username))
      return;
    message.value = result.message;
    if (!result.retrySameOperation) {
      localStorage.removeItem(storageKey);
      delete pendingProbes.value[`${item.id}:${mode}`];
    }
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}

watch(
  () => form.driver,
  (driver, previous) => {
    if (driver !== previous && !current.value) {
      clearCredentials();
      form.config = StorageConfigSchema.parse({});
      credentialsMode.value = 'reference';
    }
  },
);
watch(
  () => session.value?.accountId || session.value?.username,
  () => {
    generation++;
    data.value = null;
    pendingProbes.value = {};
    close();
    message.value = '';
    if (session.value) void load();
  },
);
onMounted(load);
onUnmounted(() => {
  disposed = true;
  generation++;
  clearCredentials();
});
</script>
<template>
  <header class="page-header">
    <h1>存储位置</h1>
    <div class="actions">
      <button :disabled="loading || busy" @click="load">刷新</button
      ><button
        v-if="data?.canManage && !editing"
        class="primary"
        @click="edit(null)"
      >
        添加存储位置
      </button>
    </div>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">{{ message }}</p>
  <p v-if="loading && !data" role="status">正在读取存储位置…</p>
  <p v-else-if="data && !data.canManage" class="notice">
    当前账号可在上传时选择获准的存储位置。连接设置由所有者或管理员管理。
  </p>
  <template v-if="data?.canManage">
    <p v-if="!editing" class="muted">
      默认位置用于新上传；已有素材的地址保持原样。需要移动素材时，在素材详情中转存。
    </p>
    <form v-if="editing" class="storage-form" @submit.prevent="save">
      <div class="form-heading">
        <h2>{{ current ? '编辑存储位置' : '添加存储位置' }}</h2>
        <button type="button" :disabled="busy" @click="close">取消</button>
      </div>
      <fieldset :disabled="busy">
        <legend class="sr-only">存储位置设置</legend>
        <div class="form-grid">
          <label
            >名称<input
              ref="nameInput"
              v-model="form.name"
              required
              maxlength="100"
              placeholder="例如：文章图片、随站素材" /></label
          ><label
            >保存方式<select v-model="form.driver" :disabled="!!current">
              <option
                v-for="(label, driver) in storageDriverNames"
                :key="driver"
                :value="driver"
              >
                {{ label }}
              </option>
            </select></label
          >
        </div>
        <p v-if="!external" class="notice">
          文件保存在本机，并随文章部署到站点。图片处理和附件检查完成后可用于写作；部署时会检查整站容量，超过限制的文件需转存或缩小。
        </p>
        <template v-else>
          <h3>连接设置</h3>
          <div class="form-grid">
            <label
              >存储桶<input
                v-model="form.config.bucket"
                required
                maxlength="200"
                :placeholder="
                  form.driver === 'cos' ? 'BucketName-APPID' : 'Bucket 名称'
                "
                autocomplete="off" /></label
            ><label
              >地域 / Region<input
                v-model="form.config.region"
                :required="form.driver !== 'oss'"
                maxlength="100"
                :placeholder="
                  form.driver === 'cos'
                    ? 'ap-shanghai'
                    : form.driver === 's3'
                      ? 'us-east-1'
                      : 'oss-cn-shanghai'
                "
                autocomplete="off" /></label
            ><label class="wide"
              >API Endpoint<input
                v-model="form.config.endpoint"
                type="url"
                :required="form.driver === 's3'"
                maxlength="1000"
                placeholder="https://…"
                autocomplete="off" /></label
            ><label class="wide"
              >公开媒体地址<input
                v-model="form.config.publicBaseUrl"
                type="url"
                required
                maxlength="1000"
                placeholder="https://media.example.com"
                autocomplete="off" /></label
            ><label
              >对象前缀<input
                v-model="form.config.prefix"
                maxlength="240"
                placeholder="sedge"
                autocomplete="off" /></label
            ><label v-if="form.driver === 's3'" class="check"
              ><input
                v-model="form.config.forcePathStyle"
                type="checkbox"
              />使用 Path-style 地址</label
            >
          </div>
          <p class="muted">
            公开媒体地址用于读者访问。请使用与工作台不同的来源；附件还需符合文件类型、下载和分段读取要求。
          </p>
          <h3>访问凭据</h3>
          <label
            >凭据来源<select v-model="credentialsMode">
              <option v-if="current?.credentialsConfigured" value="keep">
                保留已配置凭据
              </option>
              <option value="reference">使用服务器秘密引用</option>
              <option value="replace">填写新的访问凭据</option>
            </select></label
          >
          <label v-if="credentialsMode === 'reference'"
            >秘密引用<input
              v-model="form.config.credentialRef"
              required
              maxlength="100"
              autocomplete="off"
              placeholder="例如 env:MEDIA_COS"
          /></label>
          <p v-if="credentialsMode === 'reference'" class="muted">
            例如 env:MEDIA_COS 对应服务器的 SEDGE_STORAGE_CREDENTIALS_MEDIA_COS
            秘密配置；这里填写引用，不填写密钥。
          </p>
          <div
            v-else-if="credentialsMode === 'replace'"
            class="form-grid credentials"
          >
            <label
              >{{ form.driver === 'cos' ? 'SecretId' : 'Access Key ID'
              }}<input
                v-model="credentials.accessKeyId"
                type="password"
                autocomplete="new-password"
                required
                maxlength="500"
                spellcheck="false" /></label
            ><label
              >{{ form.driver === 'cos' ? 'SecretKey' : 'Secret Access Key'
              }}<input
                v-model="credentials.secretAccessKey"
                type="password"
                autocomplete="new-password"
                required
                maxlength="1000"
                spellcheck="false" /></label
            ><label class="wide"
              >临时会话令牌（可选）<input
                v-model="credentials.sessionToken"
                type="password"
                autocomplete="new-password"
                maxlength="10000"
                spellcheck="false"
            /></label>
            <p class="muted wide">
              凭据仅用于本次保存，保存后不会回显。服务器需配置独立密钥环；临时凭据到期后需要更新。
            </p>
          </div>
        </template>
        <h3>上传权限</h3>
        <fieldset class="choices">
          <legend>可使用的成员</legend>
          <label v-for="(label, role) in roleNames" :key="role" class="check"
            ><input
              v-model="form.allowedRoles"
              type="checkbox"
              :value="role"
            />{{ label }}</label
          >
        </fieldset>
        <fieldset class="choices">
          <legend>允许的文件类型</legend>
          <label
            v-for="(label, kind) in storageKindNames"
            :key="kind"
            class="check"
            ><input
              v-model="form.allowedKinds"
              type="checkbox"
              :value="kind"
            />{{ label }}</label
          >
        </fieldset>
        <label class="check"
          ><input v-model="form.enabled" type="checkbox" />允许新上传</label
        >
        <p v-if="!form.enabled" class="muted">
          停用后不再接受新上传，已有素材及配置历史保留。
        </p>
        <div class="actions">
          <button
            class="primary"
            :disabled="
              busy || !form.allowedRoles.length || !form.allowedKinds.length
            "
          >
            {{ busy ? '正在保存…' : '保存位置' }}
          </button>
        </div>
      </fieldset>
    </form>
    <div v-else-if="data.items.length" class="table-scroll">
      <table>
        <thead>
          <tr>
            <th scope="col">位置</th>
            <th scope="col">保存方式</th>
            <th scope="col">可用范围</th>
            <th scope="col">状态</th>
            <th scope="col">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="item in data.items" :key="item.id">
            <td>
              <strong>{{ item.name }}</strong
              ><small v-if="item.isDefault">默认上传位置</small>
            </td>
            <td>{{ storageDriverNames[item.driver] }}</td>
            <td>
              {{
                item.allowedKinds
                  .map((kind) => storageKindNames[kind])
                  .join('、')
              }}<small>{{
                item.allowedRoles.map((role) => roleNames[role]).join('、')
              }}</small>
            </td>
            <td>
              {{
                !item.enabled
                  ? '已停用'
                  : requiresWriteProbe(item)
                    ? '先完成写入测试'
                    : '接受新上传'
              }}<small v-if="item.driver !== 'local-bundle'">{{
                item.credentialsConfigured ? '凭据已设置' : '需要配置凭据'
              }}</small>
            </td>
            <td>
              <div class="actions">
                <button :disabled="busy" @click="edit(item)">编辑</button
                ><button
                  v-if="!item.isDefault && item.enabled"
                  :disabled="busy"
                  @click="setDefault(item)"
                >
                  设为默认</button
                ><button :disabled="busy" @click="probe(item, 'read')">
                  {{
                    pendingProbes[`${item.id}:read`]
                      ? '继续核对读取'
                      : '检查读取'
                  }}</button
                ><button
                  v-if="item.driver !== 'local-bundle'"
                  :disabled="busy || !item.enabled"
                  @click="probe(item, 'write')"
                >
                  {{
                    pendingProbes[`${item.id}:write`]
                      ? '继续核对并清理'
                      : '测试写入并清理'
                  }}
                </button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-else-if="!editing" class="empty">
      还没有存储位置。添加一个位置后，即可上传素材。
    </p>
    <p
      v-if="
        !editing && data.items.some((item) => item.driver !== 'local-bundle')
      "
      class="muted"
    >
      “测试写入并清理”只创建本次唯一测试文件，并在核对归属后清理。
    </p>
  </template>
</template>
<style scoped>
.actions {
  display: flex;
  gap: 0.6rem;
  align-items: center;
  flex-wrap: wrap;
}
.muted {
  color: var(--muted);
  font-size: 0.875rem;
  line-height: 1.6;
}
.table-scroll {
  overflow: auto;
}
table {
  border-collapse: collapse;
  width: 100%;
}
th,
td {
  padding: 0.85rem 0.65rem;
  border-bottom: 1px solid var(--line);
  text-align: left;
  vertical-align: top;
}
th {
  font-size: 0.8rem;
  color: var(--muted);
  font-weight: 600;
}
td {
  font-size: 0.875rem;
}
td small {
  display: block;
  margin-top: 0.35rem;
  color: var(--muted);
}
.storage-form {
  max-width: 56rem;
}
.form-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
}
.form-heading h2 {
  font-size: 1.15rem;
}
.form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 1rem;
}
label {
  display: flex;
  flex-direction: column;
  gap: 0.4rem;
  margin: 0.5rem 0;
}
label.check {
  flex-direction: row;
  align-items: center;
  gap: 0.5rem;
}
input[type='checkbox'] {
  width: 1.1rem;
  height: 1.1rem;
  min-height: 0;
}
.wide {
  grid-column: 1/-1;
}
fieldset {
  border: 0;
  padding: 0;
  margin: 0;
}
fieldset.choices {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem 1.2rem;
  margin: 0.8rem 0;
}
.choices legend {
  padding: 0;
  margin-bottom: 0.25rem;
  font-size: 0.875rem;
}
h3 {
  font-size: 1rem;
  margin: 1.6rem 0 0.6rem;
}
input,
select {
  min-width: 0;
  max-width: 100%;
}
button,
select,
input:not([type='checkbox']) {
  min-height: 44px;
}
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
}
.empty {
  padding: 2rem 0;
  color: var(--muted);
}
@media (max-width: 650px) {
  .form-grid {
    grid-template-columns: 1fr;
  }
  .page-header {
    align-items: flex-start;
  }
  .actions {
    gap: 0.4rem;
  }
}
</style>

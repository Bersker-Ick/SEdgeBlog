<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue';
import {
  UpdateSourceProfileSchema,
  type UpdateSourceProfile,
  type UpdateSourceList,
  type SourceProbeResult,
  type SourceChangePlan,
} from '../../../../packages/contracts/src/updates';
import { api, send, session, dateText } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import UpdateVerification from '../components/UpdateVerification.vue';
import { confirmAction } from '../confirmation';
const state = ref<UpdateSourceList | null>(null),
  draft = ref<UpdateSourceProfile | null>(null);
const error = ref<unknown>(null),
  busy = ref(false),
  probe = ref<SourceProbeResult | null>(null),
  plan = ref<SourceChangePlan | null>(null),
  verified = ref(false),
  message = ref('');
const owner = computed(() => session.value?.role === 'owner');
const baseUrl = ref(''),
  splitArtifacts = ref(false);
const applyRequests = new Map<string, string>();
const mappingTexts = ref<Record<string, string>>({});
watch(
  draft,
  () => {
    probe.value = null;
    plan.value = null;
    verified.value = false;
  },
  { deep: true },
);
watch(
  [baseUrl, mappingTexts, splitArtifacts],
  () => {
    probe.value = null;
    plan.value = null;
    verified.value = false;
  },
  { deep: true },
);
async function action(fn: () => Promise<void>) {
  if (busy.value) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await fn();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function load() {
  state.value = await api<UpdateSourceList>('/admin/updates/sources');
  const current =
    state.value.profiles.find(
      (p) => p.revision === state.value?.activeRevision,
    ) || state.value.profiles[0];
  if (current) edit(current);
}
function edit(profile: UpdateSourceProfile) {
  draft.value = JSON.parse(JSON.stringify(profile));
  baseUrl.value = profile.metadata[0]?.baseUrl || '';
  splitArtifacts.value = profile.artifacts[0]?.baseUrl !== baseUrl.value;
  mappingTexts.value = Object.fromEntries(
    profile.images.map((endpoint) => [
      endpoint.id,
      endpoint.repositoryMappings
        .map((p) => `${p.logical} = ${p.physical}`)
        .join('\n'),
    ]),
  );
}
function addImage() {
  if (!draft.value || draft.value.images.length >= 3) return;
  const id = crypto.randomUUID();
  draft.value.images.push({
    id,
    registryOrigin: '',
    repositoryMappings: [],
    tokenOrigins: [],
  });
  mappingTexts.value[id] = '';
}
function addEndpoint(kind: 'metadata' | 'artifacts') {
  if (!draft.value || draft.value[kind].length >= 3) return;
  draft.value[kind].push({
    id: crypto.randomUUID(),
    kind: draft.value.mode,
    baseUrl: '',
    redirectOrigins: [],
  });
}
function moveEndpoint(
  kind: 'metadata' | 'artifacts' | 'images',
  index: number,
) {
  if (!draft.value || index < 1) return;
  draft.value.metadata[0]!.baseUrl = baseUrl.value;
  const list = draft.value[kind];
  [list[index - 1], list[index]] = [list[index]!, list[index - 1]!];
  baseUrl.value = draft.value.metadata[0]!.baseUrl;
}

function setMode() {
  if (!draft.value) return;
  draft.value.metadata.forEach((p) => {
    p.kind = draft.value!.mode;
  });
  draft.value.artifacts.forEach((p) => {
    p.kind = draft.value!.mode;
  });
}
function candidate() {
  if (!draft.value)
    throw new Error('请先在服务器登记实例的发行信任与初始来源。');
  const value = JSON.parse(JSON.stringify(draft.value)) as UpdateSourceProfile;
  value.metadata[0]!.baseUrl = baseUrl.value;
  if (!splitArtifacts.value) value.artifacts[0]!.baseUrl = baseUrl.value;
  for (const image of value.images)
    image.repositoryMappings = (mappingTexts.value[image.id] || '')
      .split('\n')
      .filter((line) => line.trim())
      .map((line) => {
        const parts = line.split('=');
        if (parts.length !== 2 || !parts[0]?.trim() || !parts[1]?.trim())
          throw new Error('镜像映射每行填写“原仓库 = 下载仓库”。');
        return { logical: parts[0].trim(), physical: parts[1].trim() };
      });
  for (const endpoint of [
    ...value.metadata,
    ...value.artifacts,
    ...value.images,
  ])
    if (!endpoint.credentialRef) delete endpoint.credentialRef;
  const parsed = UpdateSourceProfileSchema.safeParse(value);
  if (!parsed.success)
    throw new Error(
      '请检查地址、镜像映射和下载预算。地址需为不含密码或查询参数的 HTTPS 地址。',
    );
  return parsed.data;
}
async function test() {
  await action(async () => {
    const value = candidate();
    probe.value = await send<SourceProbeResult>(
      '/admin/updates/sources/probe',
      'POST',
      {
        operationId: crypto.randomUUID(),
        candidate: value,
        maxProbeBytes: value.policy.maxProbeBytes,
      },
    );
    plan.value = null;
  });
}
async function prepare() {
  await action(async () => {
    if (!state.value || !probe.value) return;
    plan.value = await send<SourceChangePlan>(
      '/admin/updates/sources/plans',
      'POST',
      {
        operationId: crypto.randomUUID(),
        baseRevision: state.value.activeRevision,
        candidate: candidate(),
        probeId: probe.value.probeId,
      },
    );
  });
}
async function apply() {
  if (
    !plan.value ||
    !verified.value ||
    !(await confirmAction(
      '保存并启用这份更新来源？尚未安装的更新需要重新规划。',
    ))
  )
    return;
  await action(async () => {
    const id = applyRequests.get(plan.value!.digest) || crypto.randomUUID();
    applyRequests.set(plan.value!.digest, id);
    await send('/admin/updates/sources/apply', 'POST', {
      operationId: id,
      planId: plan.value!.planId,
      digest: plan.value!.digest,
    });
    await load();
    probe.value = null;
    plan.value = null;
    verified.value = false;
    message.value = '已启用更新来源。';
  });
}
onMounted(() => {
  if (owner.value) void action(load);
});
</script>
<template>
  <header class="page-header">
    <h1>更新来源</h1>
    <RouterLink to="/updates">返回系统更新</RouterLink>
  </header>
  <p v-if="!owner" class="notice">只有站点所有者可以管理更新来源。</p>
  <template v-else>
    <ErrorMessage :error="error" />
    <p v-if="message" role="status">{{ message }}</p>
    <p v-if="busy" role="status">正在处理…</p>
    <p v-if="state && !draft" class="notice">
      请先在服务器启用在线更新并登记初始来源，然后重新读取。
    </p>
    <button v-if="!draft" :disabled="busy" @click="action(load)">
      重新读取
    </button>
    <form v-if="draft" @submit.prevent="test">
      <fieldset :disabled="busy">
        <label v-if="state && state.profiles.length > 1"
          >已登记来源<select
            :value="draft.id"
            @change="
              edit(
                state!.profiles.find(
                  (p) => p.id === ($event.target as HTMLSelectElement).value,
                )!,
              )
            "
          >
            <option
              v-for="profile in state.profiles"
              :key="profile.id"
              :value="profile.id"
            >
              {{ profile.name }}
            </option>
          </select></label
        >
        <label
          >名称<input v-model="draft.name" required maxlength="100"
        /></label>
        <label
          >下载方式<select v-model="draft.mode" @change="setMode">
            <option value="github-native">GitHub 直连</option>
            <option value="github-prefix">GitHub 镜像</option>
            <option value="sedge-static-v1">自定义目录</option>
          </select></label
        >
        <label
          >版本目录地址<input
            v-model="baseUrl"
            type="url"
            required
            autocomplete="off"
        /></label>
        <details class="settings-section">
          <summary>附件、容器镜像与候选顺序</summary>
          <p class="muted">从上至下尝试候选。附件来源需同时提供签名。</p>
          <div
            v-for="(endpoint, index) in draft.metadata"
            :key="endpoint.id"
            class="settings-section"
          >
            <label v-if="index > 0"
              >备用目录 {{ index }}<input v-model="endpoint.baseUrl" type="url"
            /></label>
            <label
              >目录格式<select v-model="endpoint.kind">
                <option value="github-native">GitHub 直连</option>
                <option value="github-prefix">GitHub 前缀镜像</option>
                <option value="sedge-static-v1">标准更新目录</option>
              </select></label
            >
            <label
              >已登记凭据名称（可留空）<input
                v-model="endpoint.credentialRef"
                autocomplete="off"
            /></label>
            <div v-if="index > 0" class="actions">
              <button type="button" @click="moveEndpoint('metadata', index)">
                优先使用此目录</button
              ><button type="button" @click="draft.metadata.splice(index, 1)">
                移除备用目录
              </button>
            </div>
          </div>
          <button
            v-if="draft.metadata.length < 3"
            type="button"
            @click="addEndpoint('metadata')"
          >
            添加备用目录
          </button>
          <label class="check"
            ><input
              v-model="splitArtifacts"
              type="checkbox"
            />附件使用独立地址</label
          >
          <template v-if="splitArtifacts"
            ><div
              v-for="(endpoint, index) in draft.artifacts"
              :key="endpoint.id"
              class="settings-section"
            >
              <label
                >附件地址 {{ index + 1
                }}<input v-model="endpoint.baseUrl" type="url"
              /></label>
              <label
                >附件格式<select v-model="endpoint.kind">
                  <option value="github-native">GitHub 直连</option>
                  <option value="github-prefix">GitHub 前缀镜像</option>
                  <option value="sedge-static-v1">标准更新目录</option>
                </select></label
              >
              <label
                >已登记凭据名称（可留空）<input
                  v-model="endpoint.credentialRef"
                  autocomplete="off"
              /></label>
              <div v-if="index > 0" class="actions">
                <button type="button" @click="moveEndpoint('artifacts', index)">
                  优先使用此来源</button
                ><button
                  type="button"
                  @click="draft.artifacts.splice(index, 1)"
                >
                  移除备用来源
                </button>
              </div>
            </div>
            <button
              v-if="draft.artifacts.length < 3"
              type="button"
              @click="addEndpoint('artifacts')"
            >
              添加备用附件来源
            </button></template
          >
          <div
            v-for="(endpoint, index) in draft.images"
            :key="endpoint.id"
            class="settings-section"
          >
            <label
              >容器镜像地址 {{ index + 1
              }}<input v-model="endpoint.registryOrigin" type="url"
            /></label>
            <label
              >仓库映射（每行：原仓库 = 下载仓库）<textarea
                v-model="mappingTexts[endpoint.id]"
                rows="6"
                spellcheck="false"
              />
            </label>
            <label
              >已登记凭据名称（可留空）<input
                v-model="endpoint.credentialRef"
                autocomplete="off"
            /></label>
            <div class="actions">
              <button
                v-if="index > 0"
                type="button"
                @click="moveEndpoint('images', index)"
              >
                优先使用此镜像</button
              ><button type="button" @click="draft.images.splice(index, 1)">
                移除此镜像
              </button>
            </div>
          </div>
          <button
            v-if="draft.images.length < 3"
            type="button"
            @click="addImage"
          >
            添加容器镜像来源
          </button>
          <label
            >单次连接超时（秒）<input
              v-model.number="draft.policy.timeoutSeconds"
              type="number"
              min="5"
              max="300"
          /></label>
          <label class="check"
            ><input
              v-model="draft.policy.allowGithubFallback"
              type="checkbox"
            />允许回退到 GitHub</label
          >
          <label
            >测试流量上限（字节）<input
              v-model.number="draft.policy.maxProbeBytes"
              type="number"
              min="0"
              step="1"
          /></label>
          <label
            >下载流量上限（字节）<input
              v-model.number="draft.policy.maxDownloadBytes"
              type="number"
              min="0"
              step="1"
          /></label>
        </details>
        <button type="submit">测试连通与内容</button>
      </fieldset>
    </form>
    <section v-if="probe" class="settings-section">
      <h2>测试结果</h2>
      <p>
        测试于 {{ dateText(probe.observedAt) }}，有效至
        {{ dateText(probe.expiresAt) }}
      </p>
      <div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>内容</th>
              <th>结果</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="(label, key) in {
                metadata: '版本目录',
                artifacts: '附件与签名',
                images: '容器镜像',
              }"
              :key="key"
            >
              <td>{{ label }}</td>
              <td>
                {{
                  probe.checks.find((p) => p.id === key)?.state === 'ok'
                    ? '可用'
                    : '不可用'
                }}
                <p>{{ probe.checks.find((p) => p.id === key)?.message }}</p>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <button
        :disabled="
          busy ||
          !['metadata', 'artifacts', 'images'].every((id) =>
            probe!.checks.some((p) => p.id === id && p.state === 'ok'),
          ) ||
          Date.parse(probe.expiresAt) <= Date.now()
        "
        @click="prepare"
      >
        查看保存影响
      </button>
    </section>
    <section v-if="plan" class="settings-section">
      <h2>确认来源变更</h2>
      <p class="update-copy">后续检查与下载将使用以上来源，已有安装计划需要重新生成。</p>
      <p>确认有效至 {{ dateText(plan.expiresAt) }}</p>
      <UpdateVerification v-if="!verified" @verified="verified = true" /><button
        v-else
        :disabled="busy || Date.parse(plan.expiresAt) <= Date.now()"
        @click="apply"
      >
        保存并启用
      </button>
      <details>
        <summary>计划详情</summary>
        <p>{{ plan.planId }}</p>
        <p>{{ plan.digest }}</p>
      </details>
    </section>
  </template>
</template>

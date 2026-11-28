<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import type {
  BuilderDevice,
  BuilderTaskSummary,
  SiteSettings,
} from '@sedge/contracts';
import { api, send, ApiFailure } from '../api';
import { confirmAction } from '../confirmation';
import ErrorMessage from '../components/ErrorMessage.vue';

const settings = ref<SiteSettings | null>(null);
const devices = ref<BuilderDevice[]>([]);
const tasks = ref<BuilderTaskSummary[]>([]);
const pairing = ref<{ code: string; expiresAt: string } | null>(null);
const placement = ref<'local' | 'builder'>('local');
const fallback = ref(false);
const busy = ref(false);
const error = ref<unknown>(null);
const message = ref('');

const builderSelected = computed(() => placement.value === 'builder');

async function load() {
  error.value = null;
  try {
    const [loadedSettings, loadedDevices, loadedTasks] = await Promise.all([
      api<SiteSettings>('/admin/settings'),
      api<{ devices: BuilderDevice[] }>('/admin/builder/devices'),
      api<{ tasks: BuilderTaskSummary[] }>('/admin/builder/tasks?limit=20'),
    ]);
    settings.value = loadedSettings;
    placement.value = loadedSettings.build?.placement ?? 'local';
    fallback.value = loadedSettings.build?.allowLocalFallback ?? false;
    devices.value = loadedDevices.devices;
    tasks.value = loadedTasks.tasks;
  } catch (failure) {
    error.value = failure;
  }
}

async function savePlacement() {
  if (!settings.value) return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    settings.value = await send<SiteSettings>('/admin/settings', 'PUT', {
      ...settings.value,
      build: {
        placement: placement.value,
        allowLocalFallback: fallback.value,
      },
    });
    message.value = '构建位置已保存';
  } catch (failure) {
    error.value = failure;
  } finally {
    busy.value = false;
  }
}

async function createCode() {
  busy.value = true;
  error.value = null;
  try {
    pairing.value = await send<{ code: string; expiresAt: string }>(
      '/admin/builder/pairing-codes',
      'POST',
      {},
    );
  } catch (failure) {
    error.value = failure;
  } finally {
    busy.value = false;
  }
}

async function revoke(device: BuilderDevice) {
  if (
    !(await confirmAction(
      `撤销「${device.name || device.id}」？撤销后这台设备必须重新配对才能领取任务。`,
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  try {
    await send(`/admin/builder/devices/${device.id}`, 'DELETE');
    message.value = '设备已撤销';
    await load();
  } catch (failure) {
    error.value = failure;
  } finally {
    busy.value = false;
  }
}

async function copyCode() {
  if (!pairing.value) return;
  try {
    await navigator.clipboard.writeText(pairing.value.code);
    message.value = '配对码已复制';
  } catch {
    message.value = '复制失败，请手动选择配对码';
  }
}

function statusText(device: BuilderDevice) {
  return (
    {
      online: '在线',
      offline: '离线',
      drifted: '版本不一致',
      revoked: '已撤销',
    }[device.status] ?? device.status
  );
}

function stateText(state: string) {
  return (
    {
      queued: '排队中',
      claimed: '设备构建中',
      uploaded: '已上传',
      verified: '已通过校验',
      failed: '失败',
      expired: '已过期',
      cancelled: '已取消',
    }[state] ?? state
  );
}

function shortCommit(commit: string) {
  return commit ? commit.slice(0, 8) : '未知';
}

function timeText(value: string) {
  return value ? new Date(value).toLocaleString() : '—';
}

onMounted(load);
</script>

<template>
  <section class="form-section">
    <h1>本机构建器</h1>
    <p class="muted">
      发布需要构建静态站点时，把「bundle.json + theme.zip 进、静态产物 zip
      出」交给已配对的 Windows 设备执行；服务器只负责冻结、校验、合并媒体、部署与状态机。
    </p>
    <ErrorMessage v-if="error" :error="error" />
    <p v-if="message" class="notice" role="status">{{ message }}</p>
  </section>

  <section class="form-section">
    <h2>构建位置</h2>
    <div class="form-grid">
      <label class="checkbox-label">
        <input v-model="placement" type="radio" value="local" />
        服务器执行器（默认）
      </label>
      <label class="checkbox-label">
        <input v-model="placement" type="radio" value="builder" />
        本机构建器
      </label>
      <label class="checkbox-label">
        <input v-model="fallback" type="checkbox" :disabled="!builderSelected" />
        构建器不可用时回退到服务器构建
      </label>
    </div>
    <p class="muted">
      关闭回退时，若没有在线且版本一致的设备，发布会直接失败，而不是在服务器上构建。
      当前设置：{{ builderSelected ? '本机构建器' : '服务器执行器' }}。
    </p>
    <button :disabled="busy || !settings" @click="savePlacement">保存构建位置</button>
    <p v-if="error instanceof ApiFailure && error.code === 'STEP_UP_REQUIRED'" class="notice">
      保存构建位置需要重新验证登录方式，请按提示完成后重试。
    </p>
  </section>

  <section class="form-section">
    <h2>配对新设备</h2>
    <p class="muted">
      生成一次性配对码（10 分钟有效，仅可使用一次），在设备上执行
      <code>sedge-builder pair --server &lt;地址&gt; --code &lt;配对码&gt;</code>。
    </p>
    <button :disabled="busy" @click="createCode">生成配对码</button>
    <p v-if="pairing" class="notice">
      配对码：<code>{{ pairing.code }}</code>（{{ timeText(pairing.expiresAt) }} 过期）
      <button @click="copyCode">复制</button>
    </p>
  </section>

  <section class="form-section">
    <h2>已配对设备</h2>
    <table v-if="devices.length">
      <thead>
        <tr>
          <th>名称</th>
          <th>平台</th>
          <th>提交</th>
          <th>状态</th>
          <th>最近心跳</th>
          <th>当前任务</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="device in devices" :key="device.id">
          <td>{{ device.name || '未命名设备' }}</td>
          <td>{{ device.platform }} / {{ device.arch }}（Node {{ device.nodeVersion }}）</td>
          <td><code>{{ shortCommit(device.commit) }}</code></td>
          <td>{{ statusText(device) }}</td>
          <td>{{ timeText(device.lastSeenAt) }}</td>
          <td>
            <template v-if="device.currentTask">
              {{ device.currentTask.releaseId }} · {{ stateText(device.currentTask.state) }}
            </template>
            <template v-else>—</template>
          </td>
          <td>
            <button
              v-if="device.status !== 'revoked'"
              :disabled="busy"
              @click="revoke(device)"
            >
              撤销
            </button>
          </td>
        </tr>
      </tbody>
    </table>
    <p v-else class="empty">还没有配对设备。生成配对码后，在设备上执行配对命令。</p>
  </section>

  <section class="form-section">
    <h2>最近构建任务</h2>
    <table v-if="tasks.length">
      <thead>
        <tr>
          <th>发布</th>
          <th>状态</th>
          <th>尝试</th>
          <th>设备</th>
          <th>更新时间</th>
          <th>失败原因</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="task in tasks" :key="task.id">
          <td>{{ task.releaseId }}</td>
          <td>{{ stateText(task.state) }}</td>
          <td>{{ task.attempt }}</td>
          <td>{{ task.deviceName || '—' }}</td>
          <td>{{ timeText(task.updatedAt) }}</td>
          <td>{{ task.errorMessage || task.errorCode || '—' }}</td>
        </tr>
      </tbody>
    </table>
    <p v-else class="empty">还没有构建任务。</p>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, onMounted } from 'vue';
import { api, send, download, dateText, sizeText, ApiFailure } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
interface Backup {
  id: string;
  createdAt: string;
  size: number;
  format?: 'tar.gz' | 'sqlite';
  mediaCount?: number;
  releaseCount?: number;
  themeCount?: number;
  runtimeRecovery?: {
    required: string[];
    preservedDescriptors: string[];
    imagesIncluded: boolean;
  };
}
const items = ref<Backup[]>([]),
  busy = ref(false),
  error = ref<unknown>(null),
  message = ref('');
const transfer = ref<{
  name: string;
  received: number;
  total: number | null;
  controller: AbortController;
} | null>(null);
const transferLabel = computed(() =>
  transfer.value?.total
    ? `${sizeText(transfer.value.received)} / ${sizeText(transfer.value.total)}`
    : transfer.value
      ? sizeText(transfer.value.received)
      : '',
);
async function load() {
  busy.value = true;
  error.value = null;
  try {
    items.value = await api('/admin/backups');
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function create() {
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    const backup = await send<Backup>('/admin/backups', 'POST');
    items.value.unshift(backup);
    message.value = '备份已创建，可以下载保存。';
    if (
      backup.runtimeRecovery?.required.some(
        (digest) =>
          !backup.runtimeRecovery!.preservedDescriptors.includes(digest),
      )
    )
      message.value +=
        ' 部分主题构建环境尚未登记保留记录，请按恢复说明另存构建环境。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function save(path: string, name: string) {
  error.value = null;
  message.value = '';
  const controller = new AbortController();
  transfer.value = { name, received: 0, total: null, controller };
  try {
    await download(path, name, {
      signal: controller.signal,
      suggestedName: name,
      onProgress: ({ received, total }) => {
        if (transfer.value)
          transfer.value = { ...transfer.value, received, total };
      },
    });
    message.value = `已保存 ${name}。请确认文件完整后再删除服务器上的副本。`;
  } catch (e) {
    if (e instanceof DOMException && e.name === 'AbortError')
      message.value = '下载已取消，未完成的文件不完整，请重新下载。';
    else error.value = e;
  } finally {
    transfer.value = null;
  }
}
function getBackup(item: Backup) {
  return save(
    `/admin/backups/${item.id}`,
    `sedgeblog-${item.id}.${item.format === 'tar.gz' ? 'tar.gz' : 'sqlite'}`,
  );
}
function exportData() {
  return save(
    '/admin/export',
    `sedgeblog-export-${new Date().toISOString().slice(0, 10)}.json`,
  );
}
function cancelTransfer() {
  transfer.value?.controller.abort();
}
onMounted(load);
</script>
<template>
  <header class="page-header">
    <h1>备份与导出</h1>
    <button class="primary" @click="create" :disabled="busy || !!transfer">
      {{ busy ? '正在处理…' : '创建备份' }}
    </button>
  </header>
  <p class="muted">
    <RouterLink to="/operations">设置自动备份与查看维护告警</RouterLink>
  </p>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">{{ message }}</p>
  <div v-if="transfer" class="notice" role="status">
    <p>
      正在下载 {{ transfer.name
      }}<span v-if="transferLabel"> · {{ transferLabel }}</span>
    </p>
    <button @click="cancelTransfer">取消下载</button>
  </div>
  <p v-if="busy && !transfer" class="muted">正在处理…</p>
  <p class="muted">备份与导出包含草稿及留言联系信息，请存放在私有位置。</p>
  <section class="form-section">
    <h2>站点备份</h2>
    <p v-if="!busy && !error && !items.length" class="empty">
      还没有备份。创建后可下载到其他设备妥善保存。
    </p>
    <div v-else class="table-wrap">
      <table>
        <thead>
          <tr>
            <th>创建时间</th>
            <th>大小</th>
            <th>格式</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="item in items" :key="item.id">
            <td>{{ dateText(item.createdAt) }}</td>
            <td>{{ sizeText(item.size) }}</td>
            <td>{{ item.format === 'tar.gz' ? '完整备份包' : '数据库' }}</td>
            <td>
              <button
                @click="getBackup(item)"
                :disabled="busy || transfer !== null"
              >
                下载备份
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <details class="settings-section">
      <summary>恢复网站</summary>
      <p>
        恢复需在服务器停止写入后由管理员执行。恢复命令与校验步骤见项目的运维说明。
      </p>
      <p>
        完整备份包包含数据库、本系统上传的图片、主题包及配置、构建源码与最近的发布包。旧文章引用的外部图片仍依赖原来源；历史数据库备份不包含图片文件。
      </p>
      <p>
        主题构建环境镜像需由服务器管理员按版本单独保留，恢复时先加载对应环境，再重新构建网站。具体操作见项目的主题构建与恢复说明。
      </p>
    </details>
  </section>
  <section class="form-section">
    <h2>通用数据导出</h2>
    <p>
      下载文章原稿、修订、留言、媒体记录、站点设置与主题配置，便于迁移或自行保存。主题源码和图片文件请使用站点备份。
    </p>
    <button @click="exportData" :disabled="busy || transfer !== null">
      下载 JSON 数据
    </button>
  </section>
</template>

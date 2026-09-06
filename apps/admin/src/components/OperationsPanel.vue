<script setup lang="ts">
import { ref, onMounted, onUnmounted } from 'vue';
import { api, send, dateText, sizeText } from '../api';
import ErrorMessage from './ErrorMessage.vue';
import type { OperationsState } from '../../../../packages/contracts/src/operations';
withDefaults(defineProps<{ mode?: 'all' | 'backups' }>(), { mode: 'all' });
const state = ref<OperationsState | null>(null),
  error = ref<unknown>(null),
  busy = ref(false),
  message = ref('');
const labels: Record<string, string> = {
  queued: '等待执行',
  running: '正在备份',
  uploading: '正在异地保存',
  checking: '正在核对',
  succeeded: '已完成',
  failed: '未完成',
  unknown: '结果待核对',
};
let operationId = '',
  disposed = false;
async function load() {
  try {
    const data = await api<OperationsState>('/admin/operations');
    if (!disposed) state.value = data;
  } catch (e) {
    if (!disposed) error.value = e;
  }
}
onMounted(load);
onUnmounted(() => (disposed = true));
async function act(kind: string, id?: string) {
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    if (kind === 'save') {
      await send('/admin/operations', 'PUT', {
        baseRevision: state.value!.revision,
        settings: state.value!.settings,
      });
      message.value = '维护设置已保存';
    } else if (kind === 'backup') {
      operationId ||= crypto.randomUUID();
      await send('/admin/operations/backups', 'POST', { operationId });
      operationId = '';
      message.value = '备份已加入队列';
    } else if (kind === 'acknowledge') {
      await send(`/admin/operations/alerts/${id}/acknowledge`, 'POST');
    } else {
      await send(`/admin/operations/backups/${id}/${kind}`, 'POST');
      message.value =
        kind === 'reconcile' ? '已安排核对异地结果' : '已安排重试';
    }
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
</script>
<template>
  <div class="operations-panel">
    <ErrorMessage :error="error" />
    <p v-if="message" role="status">{{ message }}</p>
    <div class="operations-actions">
      <button :disabled="busy" @click="act('backup')">立即备份</button
      ><button :disabled="busy" @click="load">刷新状态</button>
    </div>
    <template v-if="state">
      <section v-if="mode === 'all'" aria-labelledby="operations-alerts">
        <h2 id="operations-alerts">需要处理</h2>
        <p
          v-if="!state.alerts.some((a) => a.state !== 'resolved')"
          class="muted"
        >
          当前没有待处理提醒。
        </p>
        <ul class="alerts">
          <li
            v-for="item in state.alerts.filter((a) => a.state !== 'resolved')"
            :key="item.id"
          >
            <div>
              <strong>{{ item.title }}</strong>
              <p>{{ item.message }}</p>
              <a
                v-if="item.actionPath.startsWith('#')"
                :href="item.actionPath"
                >{{ item.actionLabel }}</a
              >
              <RouterLink v-else :to="item.actionPath">{{
                item.actionLabel
              }}</RouterLink>
              <small
                >{{ dateText(item.lastSeenAt) }} ·
                {{ item.state === 'acknowledged' ? '已确认' : '待处理' }}</small
              >
            </div>
            <button
              v-if="item.state === 'open'"
              :disabled="busy"
              @click="act('acknowledge', item.id)"
            >
              确认提醒
            </button>
          </li>
        </ul>
        <p v-if="state.disk" class="muted">
          磁盘可用 {{ sizeText(state.disk.availableBytes) }} /
          {{ sizeText(state.disk.totalBytes) }} ·
          {{ dateText(state.disk.measuredAt) }}
        </p>
      </section>
      <section aria-labelledby="backup-settings">
        <h2 id="backup-settings">备份计划</h2>
        <form @submit.prevent="act('save')">
          <label class="check"
            ><input
              v-model="state.settings.enabled"
              type="checkbox"
              :disabled="busy"
            />自动备份</label
          >
          <div class="settings-fields">
            <label
              >间隔（小时）<input
                v-model.number="state.settings.intervalHours"
                type="number"
                min="1"
                max="168"
                required
                :disabled="busy" /></label
            ><label
              >本地保留份数<input
                v-model.number="state.settings.retainCount"
                type="number"
                min="1"
                max="90"
                required
                :disabled="busy"
            /></label>
          </div>
          <label class="check"
            ><input
              v-model="state.settings.remoteEnabled"
              type="checkbox"
              :disabled="
                busy ||
                (!state.remoteConfigured && !state.settings.remoteEnabled)
              "
            />另存到私有异地存储</label
          >
          <p v-if="!state.remoteConfigured" class="muted">
            {{ state.remoteError }}
          </p>
          <p v-else class="muted">
            异地保存成功后才算完成；本地保留策略不清理异地副本。
          </p>
          <details v-if="mode === 'all'">
            <summary>磁盘提醒阈值</summary>
            <div class="settings-fields">
              <label
                >最低可用字节数<input
                  v-model.number="state.settings.diskMinimumBytes"
                  type="number"
                  min="0"
                  max="1125899906842624"
                  required /></label
              ><label
                >最低可用比例（%）<input
                  v-model.number="state.settings.diskMinimumPercent"
                  type="number"
                  min="1"
                  max="50"
                  required
              /></label>
            </div>
          </details>
          <button type="submit" :disabled="busy">保存计划</button>
          <p class="muted">
            {{
              state.nextBackupAt
                ? `下次备份：${dateText(state.nextBackupAt)}`
                : '自动备份未启用'
            }}
          </p>
        </form>
      </section>
      <section aria-labelledby="backup-history">
        <h2 id="backup-history">备份记录</h2>
        <p v-if="!state.backups.length" class="muted">
          还没有备份，点击“立即备份”保存当前内容。
        </p>
        <div v-else class="table-scroll">
          <table>
            <thead>
              <tr>
                <th>开始时间</th>
                <th>状态</th>
                <th>保存位置</th>
                <th>大小</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in state.backups" :key="item.id">
                <td>
                  {{ dateText(item.createdAt)
                  }}<small>{{
                    item.trigger === 'manual' ? '手动备份' : '计划备份'
                  }}</small>
                </td>
                <td>
                  {{ labels[item.state] }}
                  <p v-if="item.error" class="backup-error">{{ item.error }}</p>
                </td>
                <td>
                  {{ item.localAvailable ? '本地' : '本地未保留'
                  }}<small v-if="item.remoteRequired">{{
                    item.remoteVerified ? '异地已保存' : '异地待确认'
                  }}</small>
                </td>
                <td>{{ item.size === null ? '—' : sizeText(item.size) }}</td>
                <td>
                  <div class="row-actions">
                    <a
                      v-if="item.localAvailable"
                      class="button"
                      :href="`/api/admin/backups/${item.backupId}`"
                      :download="`${item.backupId}.tar.gz`"
                    >
                      下载</a
                    ><button
                      v-if="item.state === 'failed' && item.attempts < 3"
                      :disabled="busy"
                      @click="act('retry', item.id)"
                    >
                      重试</button
                    ><button
                      v-if="item.state === 'unknown'"
                      :disabled="busy"
                      @click="act('reconcile', item.id)"
                    >
                      核对结果
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
      <details
        v-if="
          mode === 'all' && state.alerts.some((a) => a.state === 'resolved')
        "
      >
        <summary>已恢复的提醒</summary>
        <ul>
          <li
            v-for="item in state.alerts.filter((a) => a.state === 'resolved')"
            :key="item.id"
          >
            {{ item.title }} · {{ dateText(item.resolvedAt) }}
          </li>
        </ul>
      </details>
    </template>
  </div>
</template>
<style scoped>
.operations-panel section {
  margin-top: 1.6rem;
  border-top: 1px solid var(--line, #d8ded9);
  padding-top: 1rem;
}
.operations-panel h2 {
  font-size: 1.1rem;
  margin: 0 0 1rem;
}
.operations-actions,
.row-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 0.6rem;
}
.operations-panel button,
.operations-panel input[type='number'] {
  min-height: 44px;
}
.settings-fields {
  display: flex;
  flex-wrap: wrap;
  gap: 1rem;
  margin: 1rem 0;
}
.settings-fields label {
  display: grid;
  gap: 0.4rem;
  max-width: 100%;
}
.check {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  min-height: 44px;
}
.operations-panel form > button {
  margin-top: 1rem;
}
.alerts {
  list-style: none;
  padding: 0;
}
.alerts li {
  display: flex;
  justify-content: space-between;
  gap: 1rem;
  padding: 0.8rem 0;
  border-bottom: 1px solid var(--line, #d8ded9);
}
.alerts p {
  margin: 0.35rem 0;
}
.alerts button {
  align-self: start;
}
.muted,
small {
  color: var(--muted, #59665c);
}
small {
  display: block;
  margin-top: 0.3rem;
}
.table-scroll {
  overflow: auto;
}
table {
  width: 100%;
  border-collapse: collapse;
  min-width: 640px;
}
th,
td {
  text-align: left;
  padding: 0.85rem 0.65rem;
  border-bottom: 1px solid var(--line, #d8ded9);
  vertical-align: top;
}
.backup-error {
  max-width: 24rem;
  font-size: 0.875rem;
  color: var(--danger, #a13228);
}
summary {
  cursor: pointer;
  min-height: 44px;
  padding: 0.7rem 0;
}
@media (max-width: 600px) {
  .settings-fields {
    display: grid;
  }
  .alerts li {
    flex-direction: column;
  }
}
</style>

<script setup lang="ts">
import { ref, onMounted } from 'vue';
import { api, send, dateText } from '../api';
import ErrorMessage from './ErrorMessage.vue';
import type { ModerationSettings } from '../../../../packages/contracts/src/index';
const config = ref<ModerationSettings | null>(null),
  terms = ref(''),
  emails = ref(''),
  configured = ref(false),
  jobs = ref<
    {
      replyId: string;
      state: string;
      createdAt: string;
      error: string | null;
    }[]
  >([]),
  error = ref<unknown>(null),
  busy = ref(false),
  message = ref('');
const labels: Record<string, string> = {
  queued: '等待发送',
  sending: '正在发送',
  sent: '已发送',
  failed: '未发送',
  unknown: '结果待核对',
  cancelled: '已取消',
};
async function load() {
  try {
    const data = await api<{
      settings: ModerationSettings;
      mailConfigured: boolean;
      notifications: typeof jobs.value;
    }>('/admin/moderation');
    config.value = data.settings;
    configured.value = data.mailConfigured;
    jobs.value = data.notifications;
    terms.value = data.settings.blockedTerms.join('\n');
    emails.value = data.settings.blockedEmails.join('\n');
  } catch (e) {
    error.value = e;
  }
}
async function save() {
  busy.value = true;
  error.value = null;
  try {
    await send('/admin/moderation', 'PUT', {
      ...config.value,
      blockedTerms: terms.value
        .split('\n')
        .map((t) => t.trim())
        .filter(Boolean),
      blockedEmails: emails.value
        .split('\n')
        .map((t) => t.trim())
        .filter(Boolean),
    });
    message.value = '留言设置已保存';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function update(id: string, retry: boolean) {
  busy.value = true;
  try {
    await send(
      `/admin/moderation/notifications/${id}${retry ? '/retry' : ''}`,
      retry ? 'POST' : 'DELETE',
    );
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
onMounted(load);
</script>
<template>
  <details class="settings-section">
    <summary>反垃圾与回复通知</summary>
    <ErrorMessage :error="error" />
    <p v-if="message" role="status">{{ message }}</p>
    <form v-if="config" @submit.prevent="save">
      <fieldset :disabled="busy">
        <label class="checkbox-label"
          ><input
            type="checkbox"
            v-model="config.enabled"
          />筛选疑似垃圾留言</label
        >
        <div class="form-grid">
          <label
            >屏蔽词<textarea v-model="terms" rows="4" /><small
              >每行一个，命中时移入已隐藏，可在审核中恢复。</small
            ></label
          ><label
            >屏蔽邮箱<textarea v-model="emails" rows="4" /><small
              >每行一个完整邮箱。</small
            ></label
          ><label
            >单条留言最多链接数<input
              type="number"
              min="0"
              max="50"
              v-model.number="config.maxLinks" /></label
          ><label
            >重复留言检查时间（秒）<input
              type="number"
              min="0"
              max="86400"
              v-model.number="config.duplicateWindowSeconds"
          /></label>
        </div>
        <label class="checkbox-label"
          ><input
            type="checkbox"
            v-model="config.replyNotifications"
          />向选择接收通知的读者发送博主回复</label
        >
        <p v-if="!configured" class="muted">
          邮件服务尚未配置。请在服务器配置 SMTP 后启用发送。
        </p>
        <button>保存留言设置</button>
      </fieldset>
    </form>
    <details v-if="jobs.length">
      <summary>通知记录</summary>
      <button @click="load" :disabled="busy">刷新</button>
      <ul>
        <li v-for="job in jobs" :key="job.replyId">
          <span
            >{{ dateText(job.createdAt) }} ·
            {{ labels[job.state] || job.state }}</span
          >
          <p v-if="job.error">{{ job.error }}</p>
          <button
            v-if="job.state === 'failed'"
            @click="update(job.replyId, true)"
            :disabled="busy"
          >
            重试发送</button
          ><button
            v-if="['failed', 'unknown', 'queued'].includes(job.state)"
            @click="update(job.replyId, false)"
            :disabled="busy"
          >
            取消通知
          </button>
        </li>
      </ul>
    </details>
  </details>
</template>
<style scoped>
fieldset {
  border: 0;
  padding: 0;
  display: grid;
  gap: 16px;
}
fieldset > button {
  justify-self: start;
}
ul {
  list-style: none;
  padding: 0;
}
li {
  border-bottom: 1px solid var(--border, #ddd);
  padding: 12px 0;
}
</style>

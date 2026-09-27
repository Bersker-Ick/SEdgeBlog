<script setup lang="ts">
import { confirmAction } from '../confirmation';
import { ref, computed, onMounted, watch } from 'vue';
import type { PublicComment, AdminContent } from '@sedge/contracts';
import { api, send, dateText } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import ModerationSettingsPanel from '../components/ModerationSettings.vue';
interface AdminComment extends PublicComment {
  email: string;
  moderationReason?: string;
  status: 'pending' | 'approved' | 'hidden';
}
const comments = ref<AdminComment[]>([]),
  contents = ref<AdminContent[]>([]),
  filter = ref('pending'),
  error = ref<unknown>(null),
  busy = ref(false),
  loading = ref(false),
  replyTo = ref<string | null>(null),
  reply = ref(''),
  message = ref(''),
  cursor = ref<string | null>(null),
  hasMore = ref(false);
const replyOperations = new Map<
  string,
  { body: string; operationId: string }
>();
const titles = computed(
  () => new Map(contents.value.map((c) => [c.id, c.content.title])),
);
const pageSize = 50;
let loadId = 0;
// 审核积压按游标分页读取：一次只取一页，失效游标不会被当成回到第一页。
async function load(reset = true) {
  const version = ++loadId;
  if (reset) {
    cursor.value = null;
    hasMore.value = false;
  }
  loading.value = true;
  error.value = null;
  try {
    const params = new URLSearchParams({
      status: filter.value,
      limit: String(pageSize),
    });
    if (cursor.value) params.set('cursor', cursor.value);
    const page = await api<{
      items: AdminComment[];
      nextCursor: string | null;
      hasMore: boolean;
    }>(`/admin/comments?${params}`);
    if (version !== loadId) return;
    comments.value = reset ? page.items : [...comments.value, ...page.items];
    cursor.value = page.nextCursor;
    hasMore.value = page.hasMore;
  } catch (e) {
    error.value = e;
  } finally {
    loading.value = false;
  }
}
async function moderate(comment: AdminComment, status: AdminComment['status']) {
  if (
    status === 'hidden' &&
    comment.status === 'approved' &&
    !(await confirmAction('隐藏这条公开留言？系统会更新公开页面中的留言快照。'))
  )
    return;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    await send(`/admin/comments/${comment.id}`, 'PATCH', { status });
    await load();
    message.value = status === 'approved' ? '留言已通过审核。' : '留言已隐藏。';
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function submitReply(comment: AdminComment) {
  if (!reply.value.trim()) return;
  busy.value = true;
  error.value = null;
  try {
    let operation = replyOperations.get(comment.id);
    if (!operation || operation.body !== reply.value) {
      operation = { body: reply.value, operationId: crypto.randomUUID() };
      replyOperations.set(comment.id, operation);
    }
    await send(`/admin/comments/${comment.id}/reply`, 'POST', operation);
    replyOperations.delete(comment.id);
    reply.value = '';
    replyTo.value = null;
    message.value = '回复已保存。';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
watch(filter, () => load());
onMounted(async () => {
  await load();
  try {
    contents.value = await api('/admin/contents');
  } catch (e) {
    error.value = e;
  }
});
</script>
<template>
  <header class="page-header">
    <h1>留言审核</h1>
    <button @click="load()" :disabled="loading">刷新</button>
  </header>
  <ModerationSettingsPanel />
  <div class="tabs" aria-label="审核状态">
    <button
      v-for="item in [
        { value: 'pending', label: '待审核' },
        { value: 'approved', label: '已公开' },
        { value: 'hidden', label: '已隐藏' },
      ]"
      :key="item.value"
      :aria-pressed="filter === item.value"
      @click="filter = item.value"
    >
      {{ item.label }}
    </button>
  </div>
  <ErrorMessage :error="error" />
  <p v-if="message" class="notice" role="status">{{ message }}</p>
  <p v-if="loading" class="empty" role="status">正在读取留言…</p>
  <div v-else-if="!comments.length" class="empty">
    <h2>{{ filter === 'pending' ? '没有待审核的留言' : '这里还没有留言' }}</h2>
    <p v-if="filter === 'pending'">新留言会出现在这里。</p>
  </div>
  <ol v-else class="comment-list">
    <li v-for="comment in comments" :key="comment.id">
      <div class="comment-meta">
        <strong
          >{{ comment.name
          }}<span v-if="comment.isAdmin" class="muted"> · 站长</span></strong
        ><time>{{ dateText(comment.createdAt) }}</time>
      </div>
      <p class="comment-subject">
        {{ titles.get(comment.subjectId) || '对应内容'
        }}<span v-if="comment.parentId"> · 回复留言</span>
      </p>
      <p v-if="comment.moderationReason" class="muted">筛选原因：{{comment.moderationReason}}</p>
      <p class="comment-body">{{ comment.body }}</p>
      <details class="comment-contact">
        <summary>联系信息</summary>
        <p>邮箱：{{ comment.email || '—' }}</p>
        <p v-if="comment.website">
          网站：<a
            :href="comment.website"
            target="_blank"
            rel="noopener noreferrer"
            >{{ comment.website }}</a
          >
        </p>
      </details>
      <div class="actions">
        <button
          v-if="comment.status !== 'approved'"
          @click="moderate(comment, 'approved')"
          :disabled="busy"
        >
          通过审核</button
        ><button
          v-if="comment.status !== 'hidden'"
          @click="moderate(comment, 'hidden')"
          :disabled="busy"
        >
          隐藏</button
        ><button
          v-if="comment.status === 'approved'"
          @click="
            replyTo = replyTo === comment.id ? null : comment.id;
            reply = '';
          "
          :disabled="busy"
        >
          回复
        </button>
      </div>
      <form
        v-if="replyTo === comment.id"
        class="reply-form"
        @submit.prevent="submitReply(comment)"
      >
        <label
          >回复 {{ comment.name
          }}<textarea
            v-model="reply"
            required
            maxlength="5000"
            rows="4"
          /></label
        ><button class="primary" :disabled="busy || !reply.trim()">
          {{ busy ? '正在保存…' : '保存回复' }}
        </button>
      </form>
    </li>
  </ol>
  <p v-if="hasMore" class="toolbar">
    <button :disabled="loading || busy" @click="load(false)">
      {{ loading ? '正在读取…' : '加载更多留言' }}
    </button>
    <span class="muted">已加载 {{ comments.length }} 条，还有更多待处理。</span>
  </p>
</template>

<script setup lang="ts">
import { ref, onMounted, computed } from 'vue';
import { api, send, session, dateText, ApiFailure } from '../api';
import { bindPublicationQueue } from '../publication-bindings';
import ErrorMessage from '../components/ErrorMessage.vue';
import { publicationPermissions } from '../publication-permissions';

import Preview from '../components/Preview.vue';
import type { ContentInput } from '@sedge/contracts';
const permissions = computed(() => publicationPermissions(session.value?.role));

type Review = {
  id: string;
  contentId: string;
  revision: number;
  title: string;
  state: string;
  submittedBy: string;
  reviewedBy: string | null;
  reviewedAt: string | null;
  decisionNote: string;
  version: number;
  createdAt: string;
  content?: ContentInput;
  comments?: { id: string; actorId: string; body: string; createdAt: string }[];
};
const items = ref<Review[]>([]),
  selected = ref<Review | null>(null),
  error = ref<unknown>(null),
  busy = ref(false),
  publications = bindPublicationQueue({
    storage: localStorage,
    send,
    api,
    session,
    ApiFailure,
    newOperationId: () => crypto.randomUUID(),
  }),
  note = ref(''),
  comment = ref(''),
  filter = ref('submitted'),
  message = ref('');
const labels: Record<string, string> = {
  submitted: '待审核',
  approved: '已通过',
  changes_requested: '待修改',
  cancelled: '已撤销',
  superseded: '已重新投稿',
};
const filtered = computed(() =>
  items.value.filter((x) => !filter.value || x.state === filter.value),
);
const mayReview = computed(
  () =>
    permissions.value.review &&
    selected.value?.submittedBy !== session.value?.accountId,
);
async function load() {
  try {
    items.value = await api('/admin/reviews');
  } catch (e) {
    error.value = e;
  }
}
async function open(id: string) {
  error.value = null;
  try {
    selected.value = await api(`/admin/reviews/${id}`);
    note.value = '';
    comment.value = '';
  } catch (e) {
    error.value = e;
  }
}
async function act(action: string) {
  if (!selected.value || busy.value) return;
  if (
    action === 'publish' &&
    (!permissions.value.publish || selected.value.state !== 'approved')
  )
    return;
  if (
    ['approved', 'changes_requested'].includes(action) &&
    (!mayReview.value || selected.value.state !== 'submitted')
  )
    return;
  if (
    action === 'cancel' &&
    !(
      permissions.value.review ||
      selected.value.submittedBy === session.value?.accountId
    )
  )
    return;
  const item = selected.value;
  busy.value = true;
  error.value = null;
  message.value = '';
  try {
    if (action === 'publish')
      await publications.queue(
        { selections: [{ id: item.contentId, revision: item.revision }] },
        `review:${item.id}`,
      );
    else
      await send(
        `/admin/reviews/${item.id}/${action === 'comment' ? 'comments' : action === 'cancel' ? 'cancel' : 'decision'}`,
        'POST',
        {
          operationId: crypto.randomUUID(),
          baseVersion: item.version,
          ...(action === 'comment'
            ? { body: comment.value }
            : action === 'cancel'
              ? {}
              : { decision: action, note: note.value }),
        },
      );
    message.value =
      action === 'publish' ? '已加入发布队列。' : '投稿记录已更新。';
    await load();
    await open(item.id);
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
onMounted(load);
</script>
<template>
  <header class="page-header">
    <h1>投稿审核</h1>
    <button :disabled="busy" @click="load">刷新</button>
  </header>
  <ErrorMessage :error="error" />
  <button v-if="error && selected" :disabled="busy" @click="open(selected.id)">
    重新读取这份投稿
  </button>
  <p v-if="message" role="status">
    {{ message }}
    <RouterLink v-if="message.includes('发布队列')" to="/releases"
      >查看发布进度</RouterLink
    >
  </p>
  <div class="review-workspace">
    <section aria-label="投稿列表">
      <label
        >状态<select v-model="filter">
          <option value="submitted">待审核</option>
          <option value="changes_requested">待修改</option>
          <option value="approved">已通过</option>
          <option value="">全部记录</option>
        </select></label
      >
      <p v-if="!filtered.length" class="empty-state">
        暂无{{
          filter ? labels[filter] : ''
        }}投稿。保存稿件后可在编辑页提交审核。
      </p>
      <ul class="review-list">
        <li v-for="item in filtered" :key="item.id">
          <button
            :aria-current="selected?.id === item.id ? 'true' : undefined"
            :disabled="busy"
            @click="open(item.id)"
          >
            <strong>{{ item.title }}</strong
            ><span
              >{{ labels[item.state] }} · {{ dateText(item.createdAt) }}</span
            >
          </button>
        </li>
      </ul>
    </section>
    <section v-if="selected" class="review-detail" aria-label="稿件详情">
      <h2>{{ selected.title }}</h2>
      <p class="muted">
        {{ labels[selected.state] }} · 提交于 {{ dateText(selected.createdAt) }}
      </p>
      <RouterLink
        :to="`/${selected.content?.kind === 'page' ? 'pages' : selected.content?.kind === 'link' ? 'links' : selected.content?.kind === 'moment' ? 'moments' : selected.content?.kind === 'album' ? 'albums' : 'posts'}/${selected.contentId}`"
        >打开当前稿件</RouterLink
      >
      <p v-if="selected.decisionNote">审核意见：{{ selected.decisionNote }}</p>
      <Preview
        v-if="selected.content"
        :format="selected.content.format"
        :body="selected.content.body"
      />
      <form
        v-if="selected.state === 'submitted' && mayReview"
        @submit.prevent="act('approved')"
      >
        <label
          >审核意见<textarea v-model="note" rows="3" maxlength="5000" />
        </label>
        <div class="actions">
          <button class="primary" :disabled="busy">通过审核</button
          ><button
            type="button"
            :disabled="busy || !note.trim()"
            @click="act('changes_requested')"
          >
            退回修改
          </button>
        </div>
      </form>
      <div class="actions">
        <button
          v-if="selected.state === 'approved' && permissions.publish"
          :disabled="busy"
          class="primary"
          @click="act('publish')"
        >
          发布此稿件</button
        ><button
          v-if="
            ['submitted', 'approved'].includes(selected.state) &&
            (mayReview || selected.submittedBy === session?.accountId)
          "
          :disabled="busy"
          @click="act('cancel')"
        >
          撤销投稿
        </button>
      </div>
      <h3>讨论记录</h3>
      <p v-if="!selected.comments?.length" class="muted">暂无讨论。</p>
      <ol class="discussion">
        <li v-for="entry in selected.comments" :key="entry.id">
          <time>{{ dateText(entry.createdAt) }}</time>
          <p>{{ entry.body }}</p>
        </li>
      </ol>
      <form @submit.prevent="act('comment')">
        <label
          >补充说明<textarea
            v-model="comment"
            rows="3"
            required
            maxlength="5000"
          /></label
        ><button :disabled="busy || !comment.trim()">发送到投稿记录</button>
      </form>
    </section>
    <p v-else class="empty-state">选择一份稿件，查看提交时的内容和审核记录。</p>
  </div>
</template>
<style scoped>
.review-workspace {
  display: grid;
  grid-template-columns: minmax(230px, 30%) minmax(0, 1fr);
  gap: 28px;
}
.review-list {
  list-style: none;
  padding: 0;
}
.review-list li {
  border-bottom: 1px solid var(--border);
}
.review-list button {
  display: grid;
  gap: 8px;
  width: 100%;
  text-align: left;
  border: 0;
  padding: 18px 8px;
}
.review-list button[aria-current] {
  background: var(--surface-soft);
}
.review-list span,
time {
  font-size: 0.85rem;
  color: var(--muted);
}
.review-detail {
  min-width: 0;
}
.review-detail form {
  display: grid;
  gap: 12px;
  margin-block: 20px;
}
.discussion {
  padding-left: 22px;
}
.discussion p {
  white-space: pre-wrap;
}
.actions {
  display: flex;
  gap: 10px;
  flex-wrap: wrap;
  margin-block: 16px;
}
@media (max-width: 760px) {
  .review-workspace {
    grid-template-columns: 1fr;
  }
}
</style>

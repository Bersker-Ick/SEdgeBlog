<script setup lang="ts">
import { ref, onMounted, computed } from 'vue';
import type { ContentInput } from '../../../../packages/contracts/src/index';
import {
  WritingTemplateInputSchema,
  WritingTemplateCreateSchema,
  type WritingTemplate,
  type WritingTemplateInput,
} from '../../../../packages/contracts/src/editor';
import { api, send, session, ApiFailure } from '../api';
import { confirmAction } from '../confirmation';
import ErrorMessage from './ErrorMessage.vue';
import Preview from './Preview.vue';
const props = defineProps<{ content: ContentInput; allowApply: boolean }>();
const emit = defineEmits<{ apply: [template: WritingTemplate]; close: [] }>();
const items = ref<WritingTemplate[]>([]),
  selected = ref<WritingTemplate | null>(null),
  editing = ref<WritingTemplateInput | null>(null),
  editingId = ref<string | null>(null),
  editingRevision = ref(0),
  error = ref<unknown>(null),
  busy = ref(false),
  notice = ref('');
const pendingCreate = ref<
  (WritingTemplateInput & { operationId: string }) | null
>(null);
const currentAccount = () =>
  session.value?.accountId || session.value?.username || '';
const pendingKey = (owner: string) => `sedge-template-create:${owner}`;
const available = computed(() =>
  items.value.filter((item) => item.kind === props.content.kind),
);
function setList(field: 'tags' | 'categories', event: Event) {
  if (!editing.value) return;
  editing.value.defaultMetadata[field] = (
    event.target as HTMLInputElement
  ).value
    .split(/[,，]/)
    .map((value) => value.trim())
    .filter(Boolean);
}
function metadata() {
  const {
    title,
    excerpt,
    tags,
    categories,
    cover,
    commentEnabled,
    license,
    features,
  } = props.content;
  return {
    title,
    excerpt,
    tags: [...tags],
    categories: [...categories],
    cover,
    commentEnabled,
    license,
    ...(features ? { features: JSON.parse(JSON.stringify(features)) } : {}),
  };
}
async function load() {
  busy.value = true;
  try {
    items.value = await api('/admin/writing/templates');
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function fromDraft() {
  if (pendingCreate.value) return;
  editing.value = {
    name: props.content.title ? `${props.content.title}模板` : '新模板',
    description: '',
    kind: props.content.kind,
    format: props.content.format,
    body: props.content.body,
    defaultMetadata: metadata(),
    shared: false,
  };
  editingId.value = null;
  editingRevision.value = 0;
  selected.value = null;
}
function edit(template: WritingTemplate) {
  if (pendingCreate.value) return;
  editing.value = JSON.parse(
    JSON.stringify({
      name: template.name,
      description: template.description,
      kind: template.kind,
      format: template.format,
      body: template.body,
      defaultMetadata: template.defaultMetadata,
      shared: template.shared,
    }),
  );
  editingId.value = template.id;
  editingRevision.value = template.revision;
}
async function save() {
  if (!editing.value) return;
  busy.value = true;
  error.value = null;
  const owner = currentAccount();
  try {
    const input = WritingTemplateInputSchema.parse(editing.value);
    if (!editingId.value && !pendingCreate.value) {
      const request = { ...input, operationId: crypto.randomUUID() };
      localStorage.setItem(pendingKey(owner), JSON.stringify(request));
      pendingCreate.value = request;
    }
    const saved = editingId.value
      ? await send<WritingTemplate>(
          `/admin/writing/templates/${editingId.value}`,
          'PATCH',
          { ...input, baseRevision: editingRevision.value },
        )
      : await send<WritingTemplate>(
          '/admin/writing/templates',
          'POST',
          pendingCreate.value,
        );
    if (owner !== currentAccount()) return;
    if (pendingCreate.value) {
      localStorage.removeItem(pendingKey(owner));
      pendingCreate.value = null;
    }
    selected.value = saved;
    editing.value = null;
    notice.value = '模板已保存';
    await load();
  } catch (e) {
    error.value = e;
    if (
      e instanceof ApiFailure &&
      e.status >= 400 &&
      e.status < 500 &&
      e.code !== 'TEMPLATE_OPERATION_CONFLICT'
    ) {
      localStorage.removeItem(pendingKey(owner));
      pendingCreate.value = null;
    }
  } finally {
    busy.value = false;
  }
}
async function remove(template: WritingTemplate) {
  if (
    !(await confirmAction(
      `删除模板“${template.name}”？已用它创建的内容不会改变。`,
    ))
  )
    return;
  busy.value = true;
  error.value = null;
  try {
    await send(`/admin/writing/templates/${template.id}`, 'DELETE', {
      baseRevision: template.revision,
    });
    if (selected.value?.id === template.id) selected.value = null;
    notice.value = '模板已删除';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
onMounted(() => {
  try {
    const stored = localStorage.getItem(pendingKey(currentAccount()));
    if (stored) {
      const parsed = WritingTemplateCreateSchema.parse(JSON.parse(stored));
      if (parsed.operationId) {
        pendingCreate.value = { ...parsed, operationId: parsed.operationId };
        const { operationId, ...input } = parsed;
        editing.value = WritingTemplateInputSchema.parse(input);
        notice.value = '上次模板保存结果待核对，可使用原记录继续保存';
      }
    }
  } catch {
    error.value = new Error('模板恢复记录无法读取，请先刷新列表核对');
  }
  void load();
});
</script>
<template>
  <section class="template-picker" aria-label="写作模板">
    <div class="template-heading">
      <h2>写作模板</h2>
      <div class="actions">
        <button
          type="button"
          :disabled="busy || !!pendingCreate"
          @click="fromDraft"
        >
          将当前草稿存为模板</button
        ><button type="button" :disabled="busy" @click="load">刷新列表</button
        ><button type="button" @click="emit('close')">收起模板</button>
      </div>
    </div>
    <ErrorMessage :error="error" />
    <p v-if="notice" role="status">{{ notice }}</p>
    <p v-if="busy" role="status">正在读取模板…</p>
    <div v-if="editing" class="template-edit">
      <label
        >模板名称<input
          :disabled="busy || !!pendingCreate"
          v-model="editing.name"
          maxlength="120"
          required /></label
      ><label
        >用途说明<input
          :disabled="busy || !!pendingCreate"
          v-model="editing.description"
          maxlength="600" /></label
      ><label v-if="session?.role !== 'author'" class="checkbox-label"
        ><input
          :disabled="busy || !!pendingCreate"
          v-model="editing.shared"
          type="checkbox"
        />供其他写作者使用</label
      ><label
        >模板正文<textarea
          :disabled="busy || !!pendingCreate"
          v-model="editing.body"
          rows="12"
          maxlength="2000000"
        />
      </label>
      <details>
        <summary>新内容的默认信息</summary>
        <fieldset :disabled="busy || !!pendingCreate" class="template-defaults">
          <label
            >标题<input v-model="editing.defaultMetadata.title" maxlength="240"
          /></label>
          <label
            >摘要<textarea
              v-model="editing.defaultMetadata.excerpt"
              rows="3"
              maxlength="1000"
            />
          </label>
          <label
            >标签<input
              :value="editing.defaultMetadata.tags?.join('，')"
              @change="setList('tags', $event)"
              placeholder="多个标签用逗号分隔"
          /></label>
          <label
            >分类<input
              :value="editing.defaultMetadata.categories?.join('，')"
              @change="setList('categories', $event)"
              placeholder="多个分类用逗号分隔"
          /></label>
          <label
            >封面地址<input v-model="editing.defaultMetadata.cover" type="url"
          /></label>
          <label
            >内容许可<input
              v-model="editing.defaultMetadata.license"
              maxlength="200"
          /></label>
          <label class="checkbox-label"
            ><input
              v-model="editing.defaultMetadata.commentEnabled"
              type="checkbox"
            />开放评论</label
          >
        </fieldset>
      </details>
      <div class="actions">
        <button
          type="button"
          :disabled="busy || !editing.name.trim()"
          @click="save"
        >
          {{ pendingCreate ? '核对并保存模板' : '保存模板' }}</button
        ><button
          type="button"
          :disabled="busy || !!pendingCreate"
          @click="editing = null"
        >
          取消编辑
        </button>
      </div>
    </div>
    <template v-else
      ><ul class="template-list">
        <li v-for="item in available" :key="item.id">
          <button
            type="button"
            :aria-pressed="selected?.id === item.id"
            @click="selected = item"
          >
            <strong>{{ item.name }}</strong
            ><span>{{ item.description }}</span></button
          ><small>{{
            item.builtin ? '内置' : item.shared ? '共享' : '个人'
          }}</small>
          <div v-if="item.editable" class="actions">
            <button type="button" :disabled="busy" @click="edit(item)">
              编辑</button
            ><button type="button" :disabled="busy" @click="remove(item)">
              删除
            </button>
          </div>
        </li>
      </ul>
      <p v-if="!busy && !available.length" class="empty">
        还没有适合此类内容的模板，可将当前草稿保存为模板。
      </p>
      <section v-if="selected" class="template-preview">
        <div class="template-heading">
          <h3>{{ selected.name }}</h3>
          <button
            v-if="allowApply"
            type="button"
            :disabled="busy"
            @click="emit('apply', selected)"
          >
            用此模板写作
          </button>
        </div>
        <Preview
          :body="selected.body"
          :format="selected.format"
          :title="selected.defaultMetadata.title || selected.name"
        />
        <details>
          <summary>默认信息与原文</summary>
          <p v-if="selected.defaultMetadata.tags?.length">
            标签：{{ selected.defaultMetadata.tags.join('、') }}
          </p>
          <p v-if="selected.defaultMetadata.categories?.length">
            分类：{{ selected.defaultMetadata.categories.join('、') }}
          </p>
          <pre>{{ selected.body }}</pre>
        </details>
      </section></template
    >
  </section>
</template>
<style scoped>
.template-picker {
  border-block: 1px solid var(--line, #dce2dc);
  padding: 1rem 0;
  margin: 0.75rem 0;
}
.template-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.75rem;
  flex-wrap: wrap;
}
.template-heading h2 {
  font-size: 1.1rem;
  margin: 0.4rem 0;
}
.template-heading h3 {
  font-size: 1rem;
}
.template-list {
  list-style: none;
  margin: 0.7rem 0;
  padding: 0;
}
.template-list li {
  display: flex;
  align-items: center;
  gap: 0.8rem;
  border-top: 1px solid var(--line, #dce2dc);
  padding: 0.65rem 0;
}
.template-list li > button {
  flex: 1;
  text-align: left;
  display: grid;
  gap: 0.3rem;
  border: 0;
  background: transparent;
  min-width: 0;
}
.template-list li > button[aria-pressed='true'] {
  background: var(--accent-soft, #e9f0e8);
}
.template-list span {
  color: var(--muted, #59675d);
  font-size: 0.88rem;
}
.template-edit {
  display: grid;
  gap: 0.7rem;
}
.template-edit label {
  display: grid;
  gap: 0.3rem;
}
.template-edit .checkbox-label {
  display: flex;
  gap: 0.4rem;
}
.template-edit textarea {
  font-family: ui-monospace, SFMono-Regular, monospace;
}
.template-preview pre {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: 0.85rem;
}
.template-preview :deep(.preview-panel) {
  max-height: 360px;
  overflow: auto;
}
.template-preview {
  margin-top: 1rem;
}
@media (max-width: 600px) {
  .template-list li {
    flex-wrap: wrap;
  }
  .template-list li > button {
    min-width: 75%;
  }
}
</style>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import {
  contentChoices as items,
  contentChoicesError as error,
  contentChoicesLoading as loading,
  loadContentChoices,
} from '../content-choices';
import ErrorMessage from './ErrorMessage.vue';
const props = defineProps<{
  modelValue: string;
  disabled?: boolean;
  id?: string;
  invalid?: boolean;
  describedBy?: string;
}>();
const emit = defineEmits<{ 'update:modelValue': [value: string] }>();
const query = ref('');
const filtered = computed(() =>
  items.value.filter(
    (x) =>
      !x.withdrawn &&
      (!query.value ||
        `${x.content.title} ${x.content.path}`
          .toLowerCase()
          .includes(query.value.toLowerCase())),
  ),
);
const selected = computed(() =>
  items.value.find((x) => x.id === props.modelValue),
);
const load = () => loadContentChoices(true);
onMounted(() => loadContentChoices());
</script>
<template>
  <div class="content-picker">
    <input
      v-model="query"
      type="search"
      placeholder="搜索标题或路径"
      aria-label="搜索可选内容"
      :disabled="disabled"
    />
    <select
      :id="id"
      :aria-invalid="invalid"
      :aria-describedby="describedBy"
      :value="modelValue"
      :disabled="disabled || loading"
      @change="
        emit('update:modelValue', ($event.target as HTMLSelectElement).value)
      "
    >
      <option value="">{{ loading ? '正在读取内容…' : '不选择内容' }}</option>
      <option
        v-if="modelValue && !filtered.some((x) => x.id === modelValue)"
        :value="modelValue"
      >
        {{ selected?.content.title || '原选内容已不可用，请重新选择' }}
      </option>
      <option v-for="item in filtered" :key="item.id" :value="item.id">
        {{ item.content.title
        }}{{ item.publishedRevision === null ? '（草稿）' : '' }}
      </option>
    </select>
    <small v-if="selected?.publishedRevision === null"
      >所选内容仍是草稿，先发布该内容，公开网站才能显示。</small
    >
    <ErrorMessage :error="error" /><button
      v-if="error"
      type="button"
      @click="load"
    >
      重新读取内容
    </button>
  </div>
</template>

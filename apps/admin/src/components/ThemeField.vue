<script setup lang="ts">
import { computed, ref } from 'vue';
import type {
  ThemeSetting,
  ThemeOption,
  ThemeOptions,
} from '../../../../packages/contracts/src/themes';
import { themeDefault, themeFieldVisible } from '../theme-form';
import MediaPicker, { type MediaItem } from './MediaPicker.vue';
import ContentPicker from './ContentPicker.vue';
const props = defineProps<{
  field: ThemeSetting;
  modelValue: ThemeOption;
  path: string;
  disabled?: boolean;
  errors?: Record<string, string>;
}>();
const emit = defineEmits<{ 'update:modelValue': [value: ThemeOption] }>();
const media = ref(false);
const id = computed(() => `theme-field-${props.path.replace(/\./g, '-')}`);
const object = computed(() =>
  props.modelValue &&
  typeof props.modelValue === 'object' &&
  !Array.isArray(props.modelValue)
    ? props.modelValue
    : {},
);
const children = computed(() =>
  Object.entries(props.field.properties || {}).filter(([, field]) =>
    themeFieldVisible(field, object.value),
  ),
);
const list = computed(() =>
  Array.isArray(props.modelValue) ? props.modelValue : [],
);
function update(value: ThemeOption) {
  if (!props.disabled) emit('update:modelValue', value);
}
function child(name: string, value: ThemeOption) {
  update({ ...object.value, [name]: value });
}
function item(index: number, value: ThemeOption) {
  const next = [...list.value];
  next[index] = value;
  update(next);
}
function move(index: number, offset: number) {
  const next = [...list.value],
    target = index + offset;
  if (target < 0 || target >= next.length) return;
  [next[index], next[target]] = [next[target]!, next[index]!];
  update(next);
}
function remove(index: number) {
  update(list.value.filter((_, i) => i !== index));
}
function pick(item: MediaItem) {
  update(item.url);
  media.value = false;
}
function label(value: ThemeOption) {
  return typeof value === 'boolean' ? (value ? '开启' : '关闭') : String(value);
}
function title(value: ThemeOption, index: number) {
  if (value && typeof value === 'object' && !Array.isArray(value))
    return String(
      value.title || value.label || value.name || `第 ${index + 1} 项`,
    );
  return `第 ${index + 1} 项`;
}
</script>
<template>
  <div
    :class="[
      'theme-field',
      {
        'full-width':
          ['object', 'array'].includes(field.type) ||
          ['media', 'textarea'].includes(field['x-ui'] || ''),
      },
    ]"
  >
    <fieldset
      v-if="field.type === 'object'"
      :disabled="disabled"
      class="nested-fields"
    >
      <legend>{{ field.title }}</legend>
      <div class="form-grid">
        <ThemeField
          v-for="[name, nested] in children"
          :key="name"
          :field="nested"
          :model-value="object[name] ?? themeDefault(nested)"
          :path="`${path}.${name}`"
          :errors="errors"
          :disabled="disabled"
          @update:model-value="child(name, $event)"
        />
      </div>
    </fieldset>
    <fieldset
      v-else-if="field.type === 'array' && field.items"
      :disabled="disabled"
      class="nested-fields"
    >
      <legend>{{ field.title }}</legend>
      <p v-if="!list.length" class="muted">暂无项目，可添加后调整顺序。</p>
      <div v-for="(entry, index) in list" :key="index" class="ordered-item">
        <div class="ordered-heading">
          <strong>{{ title(entry, index) }}</strong>
          <div class="actions">
            <button
              type="button"
              :disabled="disabled || index === 0"
              :aria-label="`上移第 ${index + 1} 项`"
              @click="move(index, -1)"
            >
              上移</button
            ><button
              type="button"
              :disabled="disabled || index === list.length - 1"
              :aria-label="`下移第 ${index + 1} 项`"
              @click="move(index, 1)"
            >
              下移</button
            ><button
              type="button"
              :disabled="disabled || list.length <= (field.minItems || 0)"
              @click="remove(index)"
            >
              移除
            </button>
          </div>
        </div>
        <ThemeField
          :field="field.items"
          :model-value="entry"
          :path="`${path}.${index}`"
          :errors="errors"
          :disabled="disabled"
          @update:model-value="item(index, $event)"
        />
      </div>
      <button
        type="button"
        :disabled="disabled || list.length >= (field.maxItems ?? 100)"
        @click="update([...list, themeDefault(field.items!)])"
      >
        添加{{ field.items.title || '项目' }}
      </button>
    </fieldset>
    <label
      v-else-if="field.type === 'boolean' && !field.enum"
      class="checkbox-label"
      :for="id"
      ><input
        :id="id"
        type="checkbox"
        :checked="modelValue === true"
        :disabled="disabled"
        @change="update(($event.target as HTMLInputElement).checked)"
      />{{ field.title }}</label
    >
    <template v-else>
      <label :for="id">{{ field.title }}</label>
      <select
        v-if="field.enum"
        :id="id"
        :value="field.enum.indexOf(modelValue)"
        :disabled="disabled"
        @change="
          update(
            field.enum![Number(($event.target as HTMLSelectElement).value)]!,
          )
        "
      >
        <option
          v-for="(entry, index) in field.enum"
          :key="index"
          :value="index"
        >
          {{ field['x-enumLabels']?.[index] ?? label(entry) }}
        </option>
      </select>
      <ContentPicker
        v-else-if="field['x-ui'] === 'content'"
        :id="id"
        :model-value="String(modelValue)"
        :disabled="disabled"
        @update:model-value="update"
      />
      <textarea
        v-else-if="field['x-ui'] === 'textarea'"
        :id="id"
        :value="String(modelValue)"
        :disabled="disabled"
        :maxlength="field.maxLength ?? 2000"
        rows="4"
        @input="update(($event.target as HTMLTextAreaElement).value)"
      />
      <template v-else>
        <input
          v-if="field['x-ui'] === 'color'"
          type="color"
          :value="
            /^#[\da-f]{6}$/i.test(String(modelValue)) ? modelValue : '#000000'
          "
          :aria-label="`选择${field.title}`"
          :disabled="disabled"
          @input="update(($event.target as HTMLInputElement).value)"
        />
        <input
          v-if="field['x-ui'] === 'range'"
          type="range"
          :value="modelValue"
          :min="field.minimum"
          :max="field.maximum"
          step="any"
          :disabled="disabled"
          :aria-label="`调整${field.title}`"
          @input="update(Number(($event.target as HTMLInputElement).value))"
        />
        <input
          :id="id"
          :type="field.type === 'number' ? 'number' : 'text'"
          :value="modelValue"
          :min="field.minimum"
          :max="field.maximum"
          :maxlength="field.maxLength ?? 2000"
          :disabled="disabled"
          :aria-invalid="!!errors?.[path]"
          :aria-describedby="errors?.[path] ? `${id}-error` : undefined"
          step="any"
          @input="
            update(
              field.type === 'number' &&
                ($event.target as HTMLInputElement).value !== ''
                ? Number(($event.target as HTMLInputElement).value)
                : ($event.target as HTMLInputElement).value,
            )
          "
        />
        <button
          v-if="field['x-ui'] === 'media'"
          type="button"
          :disabled="disabled"
          @click="media = !media"
        >
          {{ media ? '收起图片' : '从媒体选择' }}
        </button>
      </template>
    </template>
    <small v-if="field.description">{{ field.description }}</small>
    <p v-if="errors?.[path]" :id="`${id}-error`" class="field-error">
      {{ errors[path] }}
    </p>
    <MediaPicker v-if="media" selectable @select="pick" />
  </div>
</template>

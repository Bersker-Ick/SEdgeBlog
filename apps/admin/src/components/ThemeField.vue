<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, ref } from 'vue';
import type {
  ThemeSetting,
  ThemeOption,
  ThemeOptions,
} from '../../../../packages/contracts/src/themes';
import {
  themeDefault,
  themeFieldVisible,
  themeFieldId,
  themePathContains,
} from '../theme-form';
import MediaPicker, { type MediaItem } from './MediaPicker.vue';
import ContentPicker from './ContentPicker.vue';
import type { AssetItem } from '../../../../packages/contracts/src/assets';
const AssetLibrary = defineAsyncComponent(() => import('./AssetLibrary.vue'));
const props = defineProps<{
  field: ThemeSetting;
  modelValue: ThemeOption;
  path: string;
  disabled?: boolean;
  errors?: Record<string, string>;
  revealedPath?: string;
}>();
const emit = defineEmits<{ 'update:modelValue': [value: ThemeOption] }>();
const picker = ref<'images' | 'assets' | null>(null);
const pickerDialog = ref<HTMLDialogElement>();
let pickerTrigger: HTMLElement | null = null;
const id = computed(() => themeFieldId(props.path));
const describedBy = computed(
  () =>
    [
      props.field.description ? `${id.value}-description` : '',
      props.errors?.[props.path] ? `${id.value}-error` : '',
    ]
      .filter(Boolean)
      .join(' ') || undefined,
);
const object = computed(() =>
  props.modelValue &&
  typeof props.modelValue === 'object' &&
  !Array.isArray(props.modelValue)
    ? props.modelValue
    : {},
);
const children = computed(() =>
  Object.entries(props.field.properties || {}).filter(
    ([name, field]) =>
      themeFieldVisible(field, object.value) ||
      themePathContains(`${props.path}.${name}`, props.revealedPath || ''),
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
function pick(item: MediaItem | AssetItem) {
  if (!item.url || props.disabled) return;
  update(item.url);
  closePicker();
}
async function openPicker(kind: 'images' | 'assets', event: MouseEvent) {
  if (props.disabled) return;
  pickerTrigger = event.currentTarget as HTMLElement;
  picker.value = kind;
  await nextTick();
  pickerDialog.value?.showModal();
}
function closePicker() {
  pickerDialog.value?.close();
  picker.value = null;
  pickerTrigger?.focus();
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
    :data-theme-path="path"
    tabindex="-1"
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
      :id="id"
      :aria-describedby="describedBy"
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
          :revealed-path="revealedPath"
          @update:model-value="child(name, $event)"
        />
      </div>
    </fieldset>
    <fieldset
      v-else-if="field.type === 'array' && field.items"
      :id="id"
      :aria-describedby="describedBy"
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
          :revealed-path="revealedPath"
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
        :aria-invalid="!!errors?.[path]"
        :aria-describedby="describedBy"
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
        :aria-invalid="!!errors?.[path]"
        :aria-describedby="describedBy"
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
        :invalid="!!errors?.[path]"
        :described-by="describedBy"
        @update:model-value="update"
      />
      <textarea
        v-else-if="field['x-ui'] === 'textarea'"
        :id="id"
        :value="String(modelValue)"
        :disabled="disabled"
        :aria-invalid="!!errors?.[path]"
        :aria-describedby="describedBy"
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
          :aria-describedby="describedBy"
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
          @click="openPicker('assets', $event)"
        >
          从素材库选择
        </button>
        <button
          v-if="field['x-ui'] === 'media'"
          type="button"
          :disabled="disabled"
          @click="openPicker('images', $event)"
        >
          从旧版图片库选择
        </button>
      </template>
    </template>
    <small v-if="field.description" :id="`${id}-description`">{{
      field.description
    }}</small>
    <p v-if="errors?.[path]" :id="`${id}-error`" class="field-error">
      {{ errors[path] }}
    </p>
    <Teleport to="body">
      <dialog
        v-if="picker"
        ref="pickerDialog"
        class="theme-asset-dialog"
        :aria-labelledby="`${id}-picker-title`"
        @close="closePicker"
        @cancel.prevent="closePicker"
      >
        <div class="theme-picker-heading">
          <h2 :id="`${id}-picker-title`">选择{{ field.title }}</h2>
          <button type="button" @click="closePicker">关闭</button>
        </div>
        <AssetLibrary
          v-if="picker === 'assets'"
          selectable
          :kinds="['image', 'audio', 'video']"
          @select="pick"
        />
        <MediaPicker v-else selectable @select="pick" />
      </dialog>
    </Teleport>
  </div>
</template>
<style scoped>
.theme-asset-dialog {
  width: min(1100px, calc(100vw - 32px));
  max-height: calc(100dvh - 32px);
  overflow: auto;
  border: 1px solid var(--line);
  border-radius: 12px;
  padding: 24px;
  color: var(--ink);
  background: var(--surface);
}
.theme-asset-dialog::backdrop {
  background: rgb(0 0 0 / 45%);
}
.theme-picker-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 20px;
  margin-bottom: 20px;
}
.theme-picker-heading h2 {
  margin: 0;
  font-size: 20px;
}
@media (max-width: 640px) {
  .theme-asset-dialog {
    padding: 16px;
  }
}
</style>

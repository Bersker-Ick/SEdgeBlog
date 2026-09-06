<script setup lang="ts">
import { computed, ref } from 'vue';
import type {
  ThemeOptions,
  ThemeOption,
  ThemeSettingsSchema,
  ThemeSetting,
} from '../../../../packages/contracts/src/themes';
import MediaPicker, { type MediaItem } from './MediaPicker.vue';
const props = defineProps<{
  schema: ThemeSettingsSchema;
  modelValue: ThemeOptions;
  disabled?: boolean;
  errors?: Record<string, string>;
}>();
const emit = defineEmits<{ 'update:modelValue': [value: ThemeOptions] }>();
const mediaField = ref<string | null>(null);
const groups = computed(() => {
  const result = new Map<string, { name: string; field: ThemeSetting }[]>();
  for (const [name, field] of Object.entries(props.schema.properties)) {
    const title = field['x-group'] || '外观配置';
    if (!result.has(title)) result.set(title, []);
    result.get(title)!.push({ name, field });
  }
  return [...result].map(([title, fields]) => ({ title, fields }));
});
function value(name: string, field: ThemeSetting) {
  return props.modelValue[name] ?? field.default;
}
function update(name: string, next: ThemeOption) {
  if (!props.disabled)
    emit('update:modelValue', { ...props.modelValue, [name]: next });
}
function input(name: string, field: ThemeSetting, event: Event) {
  const element = event.target as HTMLInputElement;
  update(
    name,
    field.type === 'number' && element.value !== ''
      ? Number(element.value)
      : element.value,
  );
}
function pick(item: MediaItem) {
  if (mediaField.value) update(mediaField.value, item.url);
  mediaField.value = null;
}
function optionLabel(option: ThemeOption) {
  return typeof option === 'boolean'
    ? option
      ? '开启'
      : '关闭'
    : String(option);
}
function fieldId(name: string) {
  return `theme-field-${name}`;
}
</script>
<template>
  <section v-for="group in groups" :key="group.title" class="theme-field-group">
    <h3>{{ group.title }}</h3>
    <div class="form-grid">
      <div
        v-for="{ name, field } in group.fields"
        :key="name"
        :class="['theme-field', { 'full-width': field['x-ui'] === 'media' }]"
      >
        <label
          v-if="field.type === 'boolean' && !field.enum"
          class="checkbox-label"
          :for="fieldId(name)"
        >
          <input
            :id="fieldId(name)"
            type="checkbox"
            :checked="value(name, field) === true"
            :disabled="disabled"
            :aria-describedby="
              field.description ? `${fieldId(name)}-help` : undefined
            "
            @change="update(name, ($event.target as HTMLInputElement).checked)"
          />
          {{ field.title }}
        </label>
        <template v-else>
          <label :for="fieldId(name)">{{ field.title }}</label>
          <select
            v-if="field.enum"
            :id="fieldId(name)"
            :value="field.enum.indexOf(value(name, field))"
            :disabled="disabled"
            :aria-invalid="!!errors?.[name]"
            :aria-describedby="
              errors?.[name]
                ? `${fieldId(name)}-error`
                : field.description
                  ? `${fieldId(name)}-help`
                  : undefined
            "
            @change="
              update(
                name,
                field.enum[Number(($event.target as HTMLSelectElement).value)]!,
              )
            "
          >
            <option
              v-for="(option, index) in field.enum"
              :key="index"
              :value="index"
            >
              {{ optionLabel(option) }}
            </option>
          </select>
          <div v-else-if="field['x-ui'] === 'color'" class="color-control">
            <input
              type="color"
              :value="
                /^#[\da-f]{6}$/i.test(String(value(name, field)))
                  ? String(value(name, field))
                  : '#000000'
              "
              :aria-label="`选择${field.title}`"
              :disabled="disabled"
              @input="input(name, field, $event)"
            />
            <input
              :id="fieldId(name)"
              :value="value(name, field)"
              :disabled="disabled"
              :maxlength="field.maxLength"
              :aria-invalid="!!errors?.[name]"
              :aria-describedby="
                errors?.[name] ? `${fieldId(name)}-error` : undefined
              "
              @input="input(name, field, $event)"
            />
          </div>
          <div v-else-if="field.type === 'number'" class="theme-number-control">
            <input
              v-if="
                field['x-ui'] === 'range' &&
                field.minimum !== undefined &&
                field.maximum !== undefined
              "
              type="range"
              :value="value(name, field)"
              :min="field.minimum"
              :max="field.maximum"
              step="any"
              :disabled="disabled"
              :aria-label="`调整${field.title}`"
              @input="input(name, field, $event)"
            />
            <input
              :id="fieldId(name)"
              type="number"
              :value="value(name, field)"
              :min="field.minimum"
              :max="field.maximum"
              step="any"
              :disabled="disabled"
              :aria-invalid="!!errors?.[name]"
              :aria-describedby="
                errors?.[name] ? `${fieldId(name)}-error` : undefined
              "
              @input="input(name, field, $event)"
            />
          </div>
          <div
            v-else-if="field['x-ui'] === 'media'"
            class="theme-media-control"
          >
            <input
              :id="fieldId(name)"
              type="text"
              inputmode="url"
              :value="value(name, field)"
              placeholder="/images/cover.webp 或 https://…"
              :maxlength="field.maxLength"
              :disabled="disabled"
              :aria-invalid="!!errors?.[name]"
              :aria-describedby="
                errors?.[name] ? `${fieldId(name)}-error` : undefined
              "
              @input="input(name, field, $event)"
            />
            <button
              type="button"
              :disabled="disabled"
              @click="mediaField = mediaField === name ? null : name"
            >
              {{ mediaField === name ? '收起图片' : '从媒体选择' }}
            </button>
          </div>
          <input
            v-else
            :id="fieldId(name)"
            :value="value(name, field)"
            :minlength="field.minLength"
            :maxlength="field.maxLength"
            :disabled="disabled"
            :aria-invalid="!!errors?.[name]"
            :aria-describedby="
              errors?.[name]
                ? `${fieldId(name)}-error`
                : field.description
                  ? `${fieldId(name)}-help`
                  : undefined
            "
            @input="input(name, field, $event)"
          />
        </template>
        <small v-if="field.description" :id="`${fieldId(name)}-help`">{{
          field.description
        }}</small>
        <p
          v-if="errors?.[name]"
          :id="`${fieldId(name)}-error`"
          class="field-error"
        >
          {{ errors[name] }}
        </p>
        <MediaPicker v-if="mediaField === name" selectable @select="pick" />
      </div>
    </div>
  </section>
  <p v-if="!groups.length" class="muted">
    此主题使用固定外观，可直接预览网站。
  </p>
</template>

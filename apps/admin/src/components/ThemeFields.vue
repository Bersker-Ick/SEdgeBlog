<script setup lang="ts">
import { computed } from 'vue';
import type {
  ThemeOptions,
  ThemeOption,
  ThemeSettingsSchema,
  ThemeSetting,
} from '../../../../packages/contracts/src/themes';
import {
  themeDefault,
  themeFieldVisible,
  hiddenThemeErrors,
} from '../theme-form';
import ThemeField from './ThemeField.vue';
const props = defineProps<{
  schema: ThemeSettingsSchema;
  modelValue: ThemeOptions;
  disabled?: boolean;
  errors?: Record<string, string>;
}>();
const emit = defineEmits<{ 'update:modelValue': [value: ThemeOptions] }>();
const hiddenErrors = computed(() =>
  hiddenThemeErrors(props.schema, props.modelValue, props.errors || {}),
);
const groups = computed(() => {
  const result = new Map<string, { name: string; field: ThemeSetting }[]>();
  for (const [name, field] of Object.entries(props.schema.properties)) {
    if (!themeFieldVisible(field, props.modelValue)) continue;
    const title = field['x-group'] || '外观配置';
    if (!result.has(title)) result.set(title, []);
    result.get(title)!.push({ name, field });
  }
  return [...result].map(([title, fields]) => ({ title, fields }));
});
function update(name: string, value: ThemeOption) {
  if (!props.disabled)
    emit('update:modelValue', { ...props.modelValue, [name]: value });
}
</script>
<template>
  <div v-if="hiddenErrors.length" class="notice">
    <p>隐藏的配置仍有未完成输入，请先开启对应选项后修正：</p>
    <ul>
      <li v-for="item in hiddenErrors" :key="item.path">
        {{ item.label }}：{{ item.message }}
      </li>
    </ul>
  </div>
  <section v-for="group in groups" :key="group.title" class="theme-field-group">
    <h3>{{ group.title }}</h3>
    <div class="form-grid">
      <ThemeField
        v-for="{ name, field } in group.fields"
        :key="name"
        :field="field"
        :path="name"
        :model-value="modelValue[name] ?? themeDefault(field)"
        :disabled="disabled"
        :errors="errors"
        @update:model-value="update(name, $event)"
      />
    </div>
  </section>
  <p v-if="errors?._form" class="field-error">{{ errors._form }}</p>
  <p v-if="!groups.length" class="muted">此主题当前没有需要填写的外观配置。</p>
</template>

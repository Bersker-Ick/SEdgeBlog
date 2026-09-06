<script setup lang="ts">
import { computed, nextTick, ref, useId } from 'vue';
import type {
  ThemeOptions,
  ThemeOption,
  ThemeSettingsSchema,
  ThemeSetting,
} from '../../../../packages/contracts/src/themes';
import {
  themeDefault,
  themeFieldVisible,
  themeFieldMatches,
  themeConfigurationLabel,
  themeFieldId,
  themePathContains,
} from '../theme-form';
import ThemeField from './ThemeField.vue';
const props = defineProps<{
  schema: ThemeSettingsSchema;
  modelValue: ThemeOptions;
  disabled?: boolean;
  errors?: Record<string, string>;
}>();
const emit = defineEmits<{ 'update:modelValue': [value: ThemeOptions] }>();
const id = useId();
const query = ref(''),
  activeGroup = ref(''),
  revealedPath = ref('');
const root = ref<HTMLElement>(),
  summary = ref<HTMLElement>();
const errorItems = computed(() =>
  Object.entries(props.errors || {})
    .filter(([path]) => path !== '_form')
    .map(([path, message]) => ({
      path,
      message,
      label: themeConfigurationLabel(props.schema, path),
    })),
);
const groups = computed(() => {
  const result = new Map<
    string,
    { name: string; field: ThemeSetting; matches: boolean }[]
  >();
  for (const [name, field] of Object.entries(props.schema.properties)) {
    if (
      !themeFieldVisible(field, props.modelValue) &&
      !themePathContains(name, revealedPath.value)
    )
      continue;
    const title = field['x-group'] || '外观配置';
    if (!result.has(title)) result.set(title, []);
    result.get(title)!.push({
      name,
      field,
      matches: themeFieldMatches(name, field, query.value),
    });
  }
  return [...result].map(([title, fields], index) => ({
    title,
    fields,
    id: `${id}-group-${index}`,
    count: fields.filter((field) => field.matches).length,
  }));
});
const matchCount = computed(() =>
  groups.value
    .filter((group) => !activeGroup.value || group.title === activeGroup.value)
    .reduce((count, group) => count + group.count, 0),
);
function update(name: string, value: ThemeOption) {
  if (!props.disabled)
    emit('update:modelValue', { ...props.modelValue, [name]: value });
}
function resetFilters() {
  query.value = '';
  activeGroup.value = '';
}
async function locate(path: string) {
  resetFilters();
  revealedPath.value = path;
  await nextTick();
  const container = [
    ...(root.value?.querySelectorAll<HTMLElement>('[data-theme-path]') || []),
  ].find((element) => element.dataset.themePath === path);
  const controls = [
    ...(container?.querySelectorAll<
      | HTMLInputElement
      | HTMLSelectElement
      | HTMLTextAreaElement
      | HTMLButtonElement
    >('input, select, textarea, button') || []),
  ].filter((element) => !element.disabled);
  const control =
    controls.find((element) => element.id === themeFieldId(path)) ||
    controls[0];
  container?.scrollIntoView({ block: 'center', behavior: 'auto' });
  (control || container)?.focus({ preventScroll: true });
}
function focusErrors() {
  summary.value?.focus();
}
defineExpose({ focusErrors });
</script>
<template>
  <div ref="root" class="theme-fields">
    <div
      v-if="errorItems.length || errors?._form"
      ref="summary"
      class="notice theme-error-summary"
      tabindex="-1"
      role="alert"
      :aria-labelledby="`${id}-errors`"
    >
      <p :id="`${id}-errors`"><strong>请检查以下配置</strong></p>
      <ul v-if="errorItems.length">
        <li v-for="item in errorItems" :key="item.path">
          <a
            :href="`#${themeFieldId(item.path)}`"
            @click.prevent="locate(item.path)"
            >{{ item.label }}：{{ item.message }}</a
          >
        </li>
      </ul>
      <p v-if="errors?._form" class="field-error">{{ errors._form }}</p>
    </div>
    <div v-if="groups.length" class="theme-config-find">
      <label :for="`${id}-search`">查找配置</label>
      <div class="theme-config-search">
        <input
          :id="`${id}-search`"
          v-model="query"
          type="search"
          placeholder="搜索横幅、目录、背景…"
          @input="activeGroup = ''"
          @keydown.enter.prevent
        />
        <button v-if="query || activeGroup" type="button" @click="resetFilters">
          显示全部
        </button>
      </div>
      <nav
        v-if="groups.length > 1"
        class="theme-config-nav"
        aria-label="外观配置分组"
      >
        <button
          type="button"
          :aria-pressed="!activeGroup"
          @click="activeGroup = ''"
        >
          全部配置
        </button>
        <button
          v-for="group in groups"
          :key="group.title"
          type="button"
          :aria-pressed="activeGroup === group.title"
          :disabled="!group.count"
          @click="activeGroup = group.title"
        >
          {{ group.title }}
        </button>
      </nav>
      <p v-if="query" class="muted" role="status">
        找到 {{ matchCount }} 项配置
      </p>
    </div>
    <section
      v-for="group in groups"
      v-show="group.count && (!activeGroup || activeGroup === group.title)"
      :key="group.title"
      class="theme-field-group"
      :aria-labelledby="group.id"
    >
      <h3 :id="group.id">{{ group.title }}</h3>
      <div class="form-grid">
        <ThemeField
          v-for="{ name, field, matches } in group.fields"
          v-show="matches"
          :key="name"
          :field="field"
          :path="name"
          :model-value="modelValue[name] ?? themeDefault(field)"
          :disabled="disabled"
          :errors="errors"
          :revealed-path="revealedPath"
          @update:model-value="update(name, $event)"
        />
      </div>
    </section>
    <p v-if="groups.length && !matchCount" class="muted">
      没有找到相关配置，试试其他关键词。
    </p>
    <p v-if="!groups.length" class="muted">
      此主题当前没有需要填写的外观配置。
    </p>
  </div>
</template>
<style scoped>
.theme-config-find {
  margin: 12px 0 28px;
}
.theme-config-find > label {
  font-weight: 600;
}
.theme-config-search {
  display: flex;
  gap: 10px;
  margin-top: 8px;
}
.theme-config-search input {
  flex: 1;
  width: 100%;
  min-width: 0;
}
.theme-config-search button {
  flex-shrink: 0;
}
.theme-config-nav {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 16px;
  padding-bottom: 16px;
  border-bottom: 1px solid var(--line);
}
.theme-config-nav button {
  padding: 8px 12px;
  min-height: 44px;
  background: transparent;
  border-color: transparent;
}
.theme-config-nav button[aria-pressed='true'] {
  background: var(--soft);
  color: var(--accent);
  border-color: var(--accent);
}
.theme-field-group {
  margin-block: 24px 32px;
}
.theme-field-group h3 {
  margin: 0 0 18px;
}
.theme-error-summary {
  margin-bottom: 20px;
}
.theme-error-summary li + li {
  margin-top: 8px;
}
.theme-error-summary a {
  color: var(--danger);
}
@media (max-width: 640px) {
  .theme-config-search {
    flex-wrap: wrap;
  }
  .theme-config-search input {
    flex-basis: 100%;
  }
}
</style>

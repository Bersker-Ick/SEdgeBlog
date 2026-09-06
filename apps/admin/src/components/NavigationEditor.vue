<script setup lang="ts">
import type { NavigationItem } from '../../../../packages/contracts/src/extensions';
const items = defineModel<NavigationItem[]>({ required: true });
const props = withDefaults(
  defineProps<{ depth?: number; disabled?: boolean }>(),
  { depth: 1 },
);
function move(index: number, offset: number) {
  const target = index + offset;
  if (target < 0 || target >= items.value.length) return;
  const next = [...items.value];
  [next[index], next[target]] = [next[target]!, next[index]!];
  items.value = next;
}
</script>
<template>
  <div class="navigation-tree">
    <div v-for="(item, index) in items" :key="index" class="ordered-item">
      <div class="form-grid">
        <label
          >名称<input
            v-model="item.label"
            required
            maxlength="30"
            :disabled="disabled" /></label
        ><label
          >地址<input
            v-model="item.href"
            required
            placeholder="/archives 或 https://"
            :disabled="disabled" /></label
        ><label
          >图标名称<input
            v-model="item.icon"
            maxlength="60"
            placeholder="可留空"
            :disabled="disabled" /></label
        ><label class="checkbox-label"
          ><input
            v-model="item.newTab"
            type="checkbox"
            :disabled="disabled"
          />在新标签页打开</label
        >
      </div>
      <div class="actions">
        <button
          type="button"
          :disabled="disabled || index === 0"
          :aria-label="`上移 ${item.label || '导航'}`"
          @click="move(index, -1)"
        >
          上移</button
        ><button
          type="button"
          :disabled="disabled || index === items.length - 1"
          :aria-label="`下移 ${item.label || '导航'}`"
          @click="move(index, 1)"
        >
          下移</button
        ><button
          v-if="depth < 3 && !item.children?.length"
          type="button"
          :disabled="disabled"
          @click="item.children = [{ label: '', href: '/' }]"
        >
          添加子菜单</button
        ><button
          type="button"
          :disabled="disabled"
          @click="items.splice(index, 1)"
        >
          移除{{ item.children?.length ? '及子菜单' : '' }}
        </button>
      </div>
      <NavigationEditor
        v-if="item.children?.length"
        v-model="item.children"
        :depth="depth + 1"
        :disabled="disabled"
      />
    </div>
    <button
      type="button"
      :disabled="disabled || items.length >= (depth === 1 ? 30 : 20)"
      @click="items.push({ label: '', href: '/' })"
    >
      {{ depth === 1 ? '添加导航' : '添加同级子菜单' }}
    </button>
  </div>
</template>

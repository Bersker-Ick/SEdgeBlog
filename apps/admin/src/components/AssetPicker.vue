<script setup lang="ts">
import type { AssetItem, AssetKind } from '@sedge/contracts';
import AssetLibrary from './AssetLibrary.vue';
defineProps<{ kinds?: AssetKind[] }>();
const emit = defineEmits<{ select: [asset: AssetItem] }>();
</script>
<template>
  <AssetLibrary selectable :kinds="kinds" @select="emit('select', $event)" />
</template>

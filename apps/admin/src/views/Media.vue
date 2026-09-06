<script setup lang="ts">
import { ref } from 'vue';
import MediaPicker from '../components/MediaPicker.vue';
import AssetLibrary from '../components/AssetLibrary.vue';
const batch = ref(false);
</script>
<template>
  <header class="page-header">
    <h1>媒体</h1>
    <button @click="batch = !batch">
      {{ batch ? '返回素材库' : '批量管理图片' }}
    </button>
  </header>
  <MediaPicker v-if="batch" /><AssetLibrary v-else />
</template>

<script setup lang="ts">
import { ref, computed } from 'vue';
import { useRoute } from 'vue-router';
import MediaPicker from '../components/MediaPicker.vue';
import AssetLibrary from '../components/AssetLibrary.vue';
const batch = ref(false),
  route = useRoute();
const versionId = computed(() =>
  typeof route.query.versionId === 'string' ? route.query.versionId : undefined,
);
</script>
<template>
  <header class="page-header">
    <h1>媒体</h1>
    <button @click="batch = !batch">
      {{ batch ? '返回素材库' : '批量管理图片' }}
    </button>
  </header>
  <p v-if="route.query.fromRelease" class="notice">
    转存完成后，请在文章中换用新版本并重新发布，旧发布包的容量不会随之改变。<RouterLink
      to="/releases"
      >返回发布记录</RouterLink
    >
  </p>
  <MediaPicker v-if="batch" /><AssetLibrary
    v-else
    :initial-version-id="versionId"
  />
</template>

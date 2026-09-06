<script setup lang="ts">
import { useRoute } from 'vue-router';
const route = useRoute();
import { ApiFailure, errorText } from '../api';
defineProps<{ error: unknown }>();
</script>
<template>
  <div v-if="error" class="notice error" role="alert">
    <p>{{ errorText(error) }}</p>
    <RouterLink
      v-if="error instanceof ApiFailure && error.code === 'STEP_UP_REQUIRED'"
      :to="{ path: '/security', query: { returnTo: route.fullPath } }"
      >验证身份后继续</RouterLink
    >
    <details v-if="error instanceof ApiFailure">
      <summary>技术详情</summary>
      <code>{{ error.code }}</code>
      <pre v-if="error.details">{{
        JSON.stringify(error.details, null, 2)
      }}</pre>
    </details>
  </div>
</template>

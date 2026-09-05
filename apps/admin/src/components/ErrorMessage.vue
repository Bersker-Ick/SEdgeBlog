<script setup lang="ts">
import { ApiFailure, errorText } from '../api';
defineProps<{ error: unknown }>();
</script>
<template>
  <div v-if="error" class="notice error" role="alert">
    <p>{{ errorText(error) }}</p>
    <details v-if="error instanceof ApiFailure">
      <summary>技术详情</summary>
      <code>{{ error.code }}</code>
      <pre v-if="error.details">{{
        JSON.stringify(error.details, null, 2)
      }}</pre>
    </details>
  </div>
</template>

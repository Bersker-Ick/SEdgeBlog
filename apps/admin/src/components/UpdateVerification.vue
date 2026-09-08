<script setup lang="ts">
import { ref } from 'vue';
import { startAuthentication } from '@simplewebauthn/browser';
import { send } from '../api';
import ErrorMessage from './ErrorMessage.vue';
const emit = defineEmits<{ verified: [] }>();
const password = ref(''),
  code = ref(''),
  busy = ref(false),
  error = ref<unknown>(null);
async function verify(passkey = false) {
  busy.value = true;
  error.value = null;
  try {
    if (passkey) {
      const result = await send<{
        challengeId: string;
        options: Parameters<typeof startAuthentication>[0]['optionsJSON'];
      }>('/admin/security/step-up', 'POST', { method: 'passkey-options' });
      const response = await startAuthentication({
        optionsJSON: result.options,
      });
      await send('/admin/security/step-up', 'POST', {
        method: 'passkey',
        challengeId: result.challengeId,
        response,
      });
    } else
      await send('/admin/security/step-up', 'POST', {
        password: password.value,
        code: code.value,
      });
    emit('verified');
  } catch (e) {
    error.value = e;
  } finally {
    password.value = '';
    code.value = '';
    busy.value = false;
  }
}
</script>
<template>
  <form class="settings-section" @submit.prevent="verify()">
    <h3>验证身份</h3>
    <ErrorMessage :error="error" />
    <fieldset :disabled="busy">
      <label
        >密码<input
          v-model="password"
          type="password"
          autocomplete="current-password"
      /></label>
      <label
        >动态验证码<input
          v-model="code"
          inputmode="numeric"
          autocomplete="one-time-code"
      /></label>
      <div class="actions">
        <button type="submit">验证</button
        ><button type="button" @click="verify(true)">使用通行密钥</button>
      </div>
    </fieldset>
  </form>
</template>

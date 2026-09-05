<script setup lang="ts">
import { ref, watch, nextTick } from 'vue';
import { confirmation, answerConfirmation } from '../confirmation';
const dialog = ref<HTMLDialogElement>(),
  cancel = ref<HTMLButtonElement>();
let previous: HTMLElement | null = null;
watch(confirmation, async (value) => {
  if (value) {
    if (!dialog.value?.open)
      previous = document.activeElement as HTMLElement | null;
    await nextTick();
    if (confirmation.value !== value) return;
    if (!dialog.value?.open) dialog.value?.showModal();
    cancel.value?.focus();
  } else {
    dialog.value?.close();
    previous?.focus();
  }
});
</script>
<template>
  <dialog
    ref="dialog"
    class="confirm-dialog"
    aria-labelledby="confirmation-title"
    aria-describedby="confirmation-message"
    @cancel.prevent="answerConfirmation(false)"
  >
    <h2 id="confirmation-title">确认操作</h2>
    <p id="confirmation-message">{{ confirmation?.message }}</p>
    <div class="actions">
      <button ref="cancel" @click="answerConfirmation(false)">取消</button
      ><button class="primary" @click="answerConfirmation(true)">确定</button>
    </div>
  </dialog>
</template>

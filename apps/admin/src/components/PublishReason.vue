<script setup lang="ts">
defineProps<{ modelValue: string; disabled?: boolean; required?: boolean }>();
const emit = defineEmits<{ 'update:modelValue': [value: string] }>();
</script>
<template>
  <details class="publish-reason" :open="required || !!modelValue">
    <summary>跳过审核的发布原因</summary>
    <label>
      所选修订尚未通过审核时，填写本次发布的原因
      <textarea
        :value="modelValue"
        :disabled="disabled"
        :required="required"
        rows="2"
        maxlength="2000"
        @input="
          emit(
            'update:modelValue',
            ($event.target as HTMLTextAreaElement).value,
          )
        "
      />
    </label>
  </details>
</template>
<style scoped>
.publish-reason {
  margin-block: 12px;
}
.publish-reason label {
  display: grid;
  gap: 8px;
  margin-top: 10px;
}
</style>

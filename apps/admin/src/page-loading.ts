import { ref } from 'vue';

export const pageLoadFailed = ref(false);

export function reportPageLoadFailure() {
  pageLoadFailed.value = true;
}

export function clearPageLoadFailure() {
  pageLoadFailed.value = false;
}

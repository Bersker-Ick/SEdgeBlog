import { ref, watch } from 'vue';
import { api, session } from './api';
import type { AdminContent } from '../../../packages/contracts/src/index';
export const contentChoices = ref<AdminContent[]>([]),
  contentChoicesError = ref<unknown>(null),
  contentChoicesLoading = ref(false);
let pending: Promise<void> | null = null,
  generation = 0,
  loaded = false;
watch(session, () => {
  generation++;
  loaded = false;
  pending = null;
  contentChoices.value = [];
  contentChoicesError.value = null;
  contentChoicesLoading.value = false;
});
export async function loadContentChoices(refresh = false): Promise<void> {
  if (pending) return pending;
  if (loaded && !refresh) return;
  const request = ++generation;
  contentChoicesLoading.value = true;
  contentChoicesError.value = null;
  pending = (async () => {
    try {
      const items = await api<AdminContent[]>('/admin/contents');
      if (request === generation) {
        contentChoices.value = items;
        loaded = true;
      }
    } catch (e) {
      if (request === generation) contentChoicesError.value = e;
    } finally {
      if (request === generation) {
        contentChoicesLoading.value = false;
        pending = null;
      }
    }
  })();
  return pending;
}

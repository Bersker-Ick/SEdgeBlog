import { createApp } from 'vue';
import { createRouter, createWebHistory } from 'vue-router';
import App from './App.vue';
import { routes } from './routes';
import { reportPageLoadFailure, clearPageLoadFailure } from './page-loading';
import './style.css';
const router = createRouter({
  history: createWebHistory('/admin/'),
  routes,
  scrollBehavior: () => ({ top: 0 }),
});
// A previously opened tab can still refer to chunks from the previous release.
// Leave its current page intact and let the user save before reloading.
router.onError(reportPageLoadFailure);
router.afterEach((_to, _from, failure) => {
  if (!failure) clearPageLoadFailure();
});
window.addEventListener('vite:preloadError', reportPageLoadFailure);
createApp(App).use(router).mount('#app');

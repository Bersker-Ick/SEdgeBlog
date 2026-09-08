import { createApp } from 'vue';
import { createRouter, createWebHistory } from 'vue-router';
import App from './App.vue';
import { reportPageLoadFailure, clearPageLoadFailure } from './page-loading';
const ContentList = () => import('./views/ContentList.vue');
const Editor = () => import('./views/Editor.vue');
const Comments = () => import('./views/Comments.vue');
const Media = () => import('./views/Media.vue');
const Settings = () => import('./views/Settings.vue');
const Themes = () => import('./views/Themes.vue');
const Releases = () => import('./views/Releases.vue');
const Backups = () => import('./views/Backups.vue');
const Feeds = () => import('./views/Feeds.vue');
const Plugins = () => import('./views/Plugins.vue');
import './style.css';
const router = createRouter({
  history: createWebHistory('/admin/'),
  routes: [
    { path: '/', redirect: '/posts' },
    { path: '/posts', component: ContentList, props: { kind: 'post' } },
    { path: '/pages', component: ContentList, props: { kind: 'page' } },
    { path: '/posts/new', component: Editor, props: { kind: 'post' } },
    { path: '/pages/new', component: Editor, props: { kind: 'page' } },
    {
      path: '/posts/:id',
      component: Editor,
      props: (route) => ({ kind: 'post', id: route.params.id }),
    },
    {
      path: '/pages/:id',
      component: Editor,
      props: (route) => ({ kind: 'page', id: route.params.id }),
    },
    ...(['link', 'moment', 'album'] as const).flatMap((kind) => {
      const section = { link: 'links', moment: 'moments', album: 'albums' }[
        kind
      ];
      return [
        { path: `/${section}`, component: ContentList, props: { kind } },
        { path: `/${section}/new`, component: Editor, props: { kind } },
        {
          path: `/${section}/:id`,
          component: Editor,
          props: (route: { params: Record<string, unknown> }) => ({
            kind,
            id: route.params.id,
          }),
        },
      ];
    }),
    { path: '/feeds', component: Feeds },
    { path: '/plugins', component: Plugins },
    { path: '/comments', component: Comments },
    { path: '/media', component: Media },
    { path: '/settings', component: Settings },
    { path: '/storage', component: () => import('./views/Storage.vue') },
    { path: '/themes', component: Themes },
    { path: '/releases', component: Releases },
    { path: '/backups', component: Backups },
    { path: '/updates', component: () => import('./views/Updates.vue') },
    { path: '/updates/sources', component: () => import('./views/UpdateSources.vue') },
    { path: '/operations', component: () => import('./views/Operations.vue') },
    { path: '/ai', component: () => import('./views/AgentAccess.vue') },
    { path: '/security', component: () => import('./views/Security.vue') },
    { path: '/reviews', component: () => import('./views/Reviews.vue') },
    { path: '/analytics', component: () => import('./views/Analytics.vue') },
    { path: '/accounts', component: () => import('./views/Accounts.vue') },
    { path: '/:pathMatch(.*)*', redirect: '/posts' },
  ],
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

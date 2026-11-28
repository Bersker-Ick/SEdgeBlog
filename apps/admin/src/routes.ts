import type { RouteRecordRaw } from 'vue-router';
const ContentList = () => import('./views/ContentList.vue');
const Editor = () => import('./views/Editor.vue');
const Comments = () => import('./views/Comments.vue');
const Media = () => import('./views/Media.vue');
const Settings = () => import('./views/Settings.vue');
const SearchPush = () => import('./views/SearchPush.vue');
const Themes = () => import('./views/Themes.vue');
const Releases = () => import('./views/Releases.vue');
const Backups = () => import('./views/Backups.vue');
const Feeds = () => import('./views/Feeds.vue');
const Plugins = () => import('./views/Plugins.vue');
// Kept apart from the bootstrap so the table itself can be exercised in tests.
// An unknown path answers with its own page inside the signed-in shell: the login
// form is rendered by App.vue before any route, so this neither hides a stale
// bookmark behind a silent redirect nor reveals the workbench structure.
export const routes: RouteRecordRaw[] = [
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
    const section = { link: 'links', moment: 'moments', album: 'albums' }[kind];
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
  { path: '/settings/search-push', component: SearchPush },
  { path: '/storage', component: () => import('./views/Storage.vue') },
  { path: '/themes', component: Themes },
  { path: '/releases', component: Releases },
  { path: '/builder', component: () => import('./views/Builder.vue') },
  { path: '/backups', component: Backups },
  { path: '/updates', component: () => import('./views/Updates.vue') },
  {
    path: '/updates/sources',
    component: () => import('./views/UpdateSources.vue'),
  },
  { path: '/operations', component: () => import('./views/Operations.vue') },
  { path: '/ai', component: () => import('./views/AgentAccess.vue') },
  { path: '/security', component: () => import('./views/Security.vue') },
  { path: '/reviews', component: () => import('./views/Reviews.vue') },
  { path: '/analytics', component: () => import('./views/Analytics.vue') },
  { path: '/accounts', component: () => import('./views/Accounts.vue') },
  { path: '/:pathMatch(.*)*', component: () => import('./views/NotFound.vue') },
];

import { readFileSync } from 'node:fs';
import {
  SiteSettingsSchema,
  ThemeSnapshotSchema,
  ContentInputSchema,
  PathSchema,
  normalizePath,
  taxonomyPath,
  validatePublicPaths,
  type ContentBundle,
  type PublicContent,
} from '../../../../packages/contracts/src/index.ts';

export { normalizePath, taxonomyPath };
export function readBundle(): ContentBundle {
  const path = process.env.SEDGE_BUNDLE_PATH;
  if (!path)
    return {
      schemaVersion: 1,
      releaseId: 'unpublished',
      generation: 0,
      generatedAt: new Date(0).toISOString(),
      settings: SiteSettingsSchema.parse({ apiUrl: '' }),
      contents: [],
      redirects: [],
    };
  const raw = JSON.parse(readFileSync(path, 'utf8')) as ContentBundle;
  if (
    (raw.schemaVersion !== 1 && raw.schemaVersion !== 2) ||
    !Array.isArray(raw.contents) ||
    !Array.isArray(raw.redirects)
  )
    throw new Error('无效的公开内容包');
  if (raw.schemaVersion === 2) ThemeSnapshotSchema.parse(raw.theme);
  const settings = SiteSettingsSchema.parse(raw.settings);
  const seen = new Set<string>();
  const contents = raw.contents.map((content) => {
    const input = ContentInputSchema.parse(content);
    const path = normalizePath(input.path);
    if (seen.has(path)) throw new Error(`公开路径重复：${path}`);
    seen.add(path);
    if (
      !content.id ||
      !input.publishedAt ||
      !content.snapshot ||
      !Array.isArray(content.snapshot.comments)
    )
      throw new Error(`公开内容缺少发布元数据：${path}`);
    return { ...content, ...input, path } as PublicContent;
  });
  raw.redirects.forEach((r) => {
    PathSchema.parse(r.from);
    PathSchema.parse(r.to);
  });
  validatePublicPaths(contents, raw.redirects, settings.pageSize);
  return { ...raw, settings, contents };
}
export const bundle = readBundle();
export const posts = bundle.contents
  .filter((c) => c.kind === 'post')
  .sort((a, b) => Date.parse(b.publishedAt) - Date.parse(a.publishedAt));
export const displayDate = (date: string) =>
  new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: 'long',
    day: 'numeric',
    timeZone: 'Asia/Shanghai',
  }).format(new Date(date));
// A tag is one route segment even when its display name contains /, %, spaces or emoji.

export const tags = [...new Set(posts.flatMap((c) => c.tags))].sort((a, b) =>
  a.localeCompare(b, 'zh-CN'),
);
export const categories = [...new Set(posts.flatMap((c) => c.categories))].sort(
  (a, b) => a.localeCompare(b, 'zh-CN'),
);
export type Route = {
  path: string;
  type:
    | 'home'
    | 'archives'
    | 'tags'
    | 'categories'
    | 'listing'
    | 'content'
    | 'guestbook'
    | 'search'
    | 'redirect';
  title: string;
  contents?: PublicContent[];
  content?: PublicContent;
  page?: number;
  pages?: number;
  canonical?: string;
};
export function getRoutes(): Route[] {
  const routes: Route[] = [];
  const seen = new Set<string>();
  const add = (route: Route) => {
    const key = decodeURIComponent(normalizePath(route.path));
    if (seen.has(key)) throw new Error(`内容与站点路由冲突：${route.path}`);
    seen.add(key);
    routes.push(route);
  };
  const pages = Math.max(1, Math.ceil(posts.length / bundle.settings.pageSize));
  for (let page = 1; page <= pages; page++) {
    const path = page === 1 ? '/' : `/page/${page}`;
    add({
      path,
      type: 'home',
      title: page === 1 ? '文章' : `文章 · 第 ${page} 页`,
      page,
      pages,
      contents: posts.slice(
        (page - 1) * bundle.settings.pageSize,
        page * bundle.settings.pageSize,
      ),
    });
    if (page > 1)
      add({
        path: `/index/page/${page}`,
        type: 'redirect',
        title: `文章 · 第 ${page} 页`,
        canonical: path,
      });
  }
  add({ path: '/archives', type: 'archives', title: '归档', contents: posts });
  add({ path: '/tags', type: 'tags', title: '标签' });
  add({ path: '/categories', type: 'categories', title: '分类' });
  add({ path: '/search', type: 'search', title: '搜索' });
  for (const tag of tags)
    add({
      path: taxonomyPath('tags', tag),
      type: 'listing',
      title: `标签：${tag}`,
      contents: posts.filter((c) => c.tags.includes(tag)),
    });
  for (const category of categories)
    add({
      path: taxonomyPath('categories', category),
      type: 'listing',
      title: category,
      contents: posts.filter((c) => c.categories.includes(category)),
    });
  for (const content of bundle.contents)
    add({ path: content.path, type: 'content', title: content.title, content });
  if (!seen.has('/ly')) add({ path: '/ly', type: 'guestbook', title: '留言' });
  for (const redirect of bundle.redirects) {
    const from = normalizePath(redirect.from),
      to = normalizePath(redirect.to);
    if (from === to || !seen.has(decodeURIComponent(to)))
      throw new Error(`无效的重定向：${from}`);
    add({ path: from, type: 'redirect', title: '页面已迁移', canonical: to });
  }
  return routes;
}
export const xml = (value: string) =>
  value.replace(
    /[<>&"']/g,
    (c) =>
      ({
        '<': '&lt;',
        '>': '&gt;',
        '&': '&amp;',
        '"': '&quot;',
        "'": '&apos;',
      })[c]!,
  );

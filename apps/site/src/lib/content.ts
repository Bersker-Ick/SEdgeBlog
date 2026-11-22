import { readFileSync } from 'node:fs';
import {
  SiteSettingsSchema,
  PublishedExtensionsSchema,
  ThemeSnapshotSchema,
  ContentInputSchema,
  PathSchema,
  type ThemePageModel,
  normalizePath,
  taxonomyPath,
  validatePublicPaths,
  legacyHomeRedirects,
  collectionDefinitions,
  categoryEntries,
  type ContentBundle,
  type PublicComment,
  type PublicContent,
} from '../../../../packages/contracts/src/index.ts';

export { normalizePath, taxonomyPath };
const publicCommentFields = [
  'id',
  'subjectId',
  'parentId',
  'name',
  'website',
  'body',
  'createdAt',
  'isAdmin',
  // Reserved for third-party sign-in. Empty today; forwarded so a future core
  // that populates them does not get silently stripped at build time.
  'provider',
  'subject',
] as const;
// The snapshot is produced by the core and already contains approved comments
// only. The static build does not take that on trust: a comment carrying a
// moderation status other than "approved" is dropped, and only the public fields
// survive, so an address or a moderation state can never reach a page, a feed,
// a sitemap or the search index.
export function publicComments(
  comments: Record<string, unknown>[],
): PublicComment[] {
  return comments
    .filter(
      (comment) =>
        !comment.status ||
        comment.status === 'approved' ||
        comment.status === undefined,
    )
    .map((comment) => {
      const projected: Record<string, unknown> = {};
      for (const field of publicCommentFields)
        if (comment[field] !== undefined) projected[field] = comment[field];
      return projected as unknown as PublicComment;
    });
}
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
  if (raw.extensions)
    raw.extensions = PublishedExtensionsSchema.parse(raw.extensions);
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
    return {
      ...content,
      ...input,
      path,
      snapshot: {
        ...content.snapshot,
        comments: publicComments(
          content.snapshot.comments as unknown as Record<string, unknown>[],
        ),
      },
    } as PublicContent;
  });
  raw.redirects.forEach((r) => {
    PathSchema.parse(r.from);
    PathSchema.parse(r.to);
  });
  validatePublicPaths(
    contents,
    raw.redirects,
    settings.pageSize,
    raw.extensions,
    settings.enhancements,
    settings.categoryDefinitions,
  );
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
export const categoryData = categoryEntries(
  bundle.contents,
  bundle.settings.categoryDefinitions,
);
export const categories = categoryData.map((c) => c.name);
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
    | 'redirect'
    | 'safe-link';
  title: string;
  contents?: PublicContent[];
  content?: PublicContent;
  collection?: ThemePageModel['collection'];
  paginationBase?: string;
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
  const homePosts = [...posts].sort(
    (a, b) => Number(!!b.features?.pinned) - Number(!!a.features?.pinned),
  );
  const pages = Math.max(1, Math.ceil(posts.length / bundle.settings.pageSize));
  for (let page = 1; page <= pages; page++) {
    const path = page === 1 ? '/' : `/page/${page}`;
    add({
      path,
      type: 'home',
      title: page === 1 ? '文章' : `文章 · 第 ${page} 页`,
      page,
      pages,
      contents: homePosts.slice(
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
  for (const redirect of legacyHomeRedirects(bundle.contents, bundle.redirects))
    add({
      path: redirect.from,
      type: 'redirect',
      title: '文章',
      canonical: redirect.to,
    });
  add({ path: '/archives', type: 'archives', title: '归档', contents: posts });
  add({ path: '/tags', type: 'tags', title: '标签' });
  add({ path: '/categories', type: 'categories', title: '分类' });
  add({ path: '/search', type: 'search', title: '搜索' });
  if (bundle.settings.enhancements?.safeLinks)
    add({ path: '/out', type: 'safe-link', title: '即将离开本站' });
  for (const tag of tags)
    add({
      path: taxonomyPath('tags', tag),
      type: 'listing',
      title: `标签：${tag}`,
      contents: posts.filter((c) => c.tags.includes(tag)),
    });
  for (const category of categoryData)
    add({
      path: category.href,
      type: 'listing',
      title: category.name,
      contents: posts.filter((c) => category.contentPaths.includes(c.path)),
    });
  const containers = new Set<string>();
  for (const definition of collectionDefinitions(
    bundle.contents,
    bundle.extensions,
    bundle.settings.pageSize,
  )) {
    const container = bundle.contents.find(
      (c) => c.path === definition.containerPath,
    );
    if (container) containers.add(container.id);
    const items = bundle.contents
      .filter((c) => c.kind === definition.contentKind)
      .sort((a, b) => Date.parse(b.publishedAt) - Date.parse(a.publishedAt));
    const count =
      definition.kind === 'feeds'
        ? (bundle.extensions?.feeds.length ?? 0)
        : items.length;
    const pages = Math.max(1, Math.ceil(count / definition.pageSize));
    for (let page = 1; page <= pages; page++)
      add({
        path: page === 1 ? definition.path : `${definition.path}/page/${page}`,
        type: 'listing',
        title: definition.title,
        collection: definition.kind,
        content: container,
        paginationBase: definition.path,
        page,
        pages,
        contents: items.slice(
          (page - 1) * definition.pageSize,
          page * definition.pageSize,
        ),
      });
  }
  for (const content of bundle.contents) {
    if (containers.has(content.id)) continue;
    add({ path: content.path, type: 'content', title: content.title, content });
  }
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

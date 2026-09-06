import {
  bundle,
  posts,
  tags,
  categories,
  categoryData,
  taxonomyPath,
  type Route,
} from './content';
import { renderContent } from '../../../../packages/render/src/index';
import { relatedPosts } from './related-posts';
import { excerptFromText } from './excerpt';
import type { ThemePageModel } from '../../../../packages/contracts/src/index';

// Cache short summaries only; do not retain the rendered HTML for the whole site.
const summaries = new Map<string, Promise<string>>();
async function withExcerpt(content: ThemePageModel['items'][number]) {
  if (content.excerpt || content.kind !== 'post') return content;
  let summary = summaries.get(content.id);
  if (!summary) {
    summary = renderContent(content.format, content.body, {
      mediaManifest: bundle.mediaManifest,
      siteUrl: bundle.settings.siteUrl,
    }).then((rendered) => excerptFromText(rendered.text, content.title));
    summaries.set(content.id, summary);
  }
  return { ...content, excerpt: await summary };
}

export async function pageModel(route?: Route): Promise<ThemePageModel> {
  let content = route?.content;
  const rendered = content
    ? await renderContent(content.format, content.body, {
        mediaManifest: bundle.mediaManifest,
        siteUrl: bundle.settings.siteUrl,
      })
    : null;
  if (content && rendered && !content.excerpt && content.kind === 'post') {
    const excerpt = excerptFromText(rendered.text, content.title);
    summaries.set(content.id, Promise.resolve(excerpt));
    content = { ...content, excerpt };
  }
  const theme = bundle.schemaVersion === 2 ? bundle.theme : null;
  const preview = bundle.preview === true;
  const path = route?.path ?? '/404';
  const kind: ThemePageModel['kind'] = !route
    ? 'notFound'
    : route.type === 'safe-link'
      ? 'page'
      : route.type === 'content'
        ? content?.path === '/ly' || content?.features?.template === 'guestbook'
          ? 'guestbook'
          : content?.kind === 'post'
            ? 'article'
            : 'page'
        : route.type === 'archives'
          ? 'archive'
          : route.type === 'tags' || route.type === 'categories'
            ? 'taxonomy'
            : route.type === 'redirect'
              ? 'notFound'
              : route.type;
  const current = route?.page ?? 1,
    total = route?.pages ?? 1;
  const index =
    content?.kind === 'post' ? posts.findIndex((p) => p.id === content.id) : -1;
  const neighbor = (i: number) =>
    i >= 0 && posts[i] ? { title: posts[i].title, href: posts[i].path } : null;
  const base = route?.paginationBase ?? '';
  const size = route?.collection
    ? (bundle.extensions?.collections?.[route.collection]?.pageSize ??
      bundle.settings.pageSize)
    : bundle.settings.pageSize;
  const pagePath = (n: number) => (n === 1 ? base || '/' : `${base}/page/${n}`);
  const stableRank = (id: string) =>
    Array.from(`${bundle.releaseId}:${id}`).reduce(
      (h, c) => (Math.imul(h, 31) + c.charCodeAt(0)) >>> 0,
      0,
    );
  const optionStrings = new Set<string>();
  const visitOptions = (value: unknown) => {
    if (typeof value === 'string') optionStrings.add(value);
    else if (Array.isArray(value)) value.forEach(visitOptions);
    else if (value && typeof value === 'object')
      Object.values(value).forEach(visitOptions);
  };
  visitOptions(theme?.options);
  const contentReferences = bundle.contents
    .filter((c) => optionStrings.has(c.id))
    .slice(0, 100);
  const aggregates = {
    recentPosts: posts.slice(0, 5),
    randomPosts: [...posts]
      .sort((a, b) => stableRank(a.id) - stableRank(b.id))
      .slice(0, 5),
    popularPosts: [...posts]
      .filter((post) => post.snapshot.views > 0 || post.snapshot.likes > 0)
      .sort(
        (a, b) =>
          b.snapshot.views - a.snapshot.views ||
          b.snapshot.likes - a.snapshot.likes,
      )
      .slice(0, 5),
    recentComments: bundle.contents
      .flatMap((c) =>
        c.snapshot.comments.map((comment) => ({
          ...comment,
          href: `${c.path}#comments-${c.id}`,
          title: c.title,
        })),
      )
      .sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt))
      .slice(0, 5),
    stats: {
      posts: posts.length,
      comments: bundle.contents.reduce(
        (n, c) => n + c.snapshot.comments.length,
        0,
      ),
      views: bundle.contents.reduce((n, c) => n + c.snapshot.views, 0),
      likes: bundle.contents.reduce((n, c) => n + c.snapshot.likes, 0),
    },
    categories: categoryData.map(({ contentPaths, ...category }) => category),
  };
  return {
    kind,
    collection: route?.collection,
    extensions: bundle.extensions
      ? {
          ...bundle.extensions,
          feeds:
            route?.collection === 'feeds'
              ? bundle.extensions.feeds.slice(
                  (current - 1) * size,
                  current * size,
                )
              : bundle.extensions.feeds,
        }
      : undefined,
    aggregates,
    contentReferences,
    relatedPosts: relatedPosts(content, posts),
    translations: content?.features?.translationKey
      ? bundle.contents
          .filter(
            (c) =>
              c.id !== content.id &&
              c.features?.translationKey === content.features?.translationKey,
          )
          .map((c) => ({
            locale: c.features?.locale || bundle.settings.locale || 'zh-CN',
            title: c.title,
            href: c.path,
          }))
      : [],
    site: bundle.settings,
    mediaManifest: bundle.mediaManifest,
    title: route?.title ?? '页面未找到',
    path,
    canonical: new URL(route?.canonical ?? path, bundle.settings.siteUrl).href,
    theme,
    options: theme?.options ?? {},
    assetBase: `/_themes/${theme?.packageDigest ?? 'builtin-paper'}/`,
    preview,
    items: await Promise.all((route?.contents ?? []).map(withExcerpt)),
    tags: tags.map((name) => ({ name, href: taxonomyPath('tags', name) })),
    categories: categories.map((name) => ({
      name,
      href: taxonomyPath('categories', name),
    })),
    ...(route?.type === 'tags' || route?.type === 'categories'
      ? { taxonomy: route.type }
      : {}),
    pagination: {
      current,
      total,
      previous: current > 1 ? pagePath(current - 1) : null,
      next: current < total ? pagePath(current + 1) : null,
    },
    content,
    bodyHtml: rendered?.html ?? '',
    toc: rendered?.toc ?? [],
    readingMinutes: Math.max(1, Math.ceil((rendered?.text.length ?? 0) / 450)),
    interactions: content
      ? { content, apiUrl: bundle.settings.apiUrl, readOnly: preview }
      : undefined,
    previous: index >= 0 ? neighbor(index + 1) : null,
    next: index >= 0 ? neighbor(index - 1) : null,
  };
}

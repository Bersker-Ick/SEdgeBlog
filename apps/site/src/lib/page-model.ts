import {
  bundle,
  posts,
  tags,
  categories,
  taxonomyPath,
  type Route,
} from './content';
import { renderContent } from '../../../../packages/render/src/index';
import type { ThemePageModel } from '../../../../packages/contracts/src/index';

export async function pageModel(route?: Route): Promise<ThemePageModel> {
  const content = route?.content;
  const rendered = content
    ? await renderContent(content.format, content.body)
    : null;
  const theme = bundle.schemaVersion === 2 ? bundle.theme : null;
  const preview = bundle.preview === true;
  const path = route?.path ?? '/404';
  const kind: ThemePageModel['kind'] = !route
    ? 'notFound'
    : route.type === 'content'
      ? content?.path === '/ly'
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
  return {
    kind,
    site: bundle.settings,
    title: route?.title ?? '页面未找到',
    path,
    canonical: new URL(route?.canonical ?? path, bundle.settings.siteUrl).href,
    theme,
    options: theme?.options ?? {},
    assetBase: `/_themes/${theme?.packageDigest ?? 'builtin-paper'}/`,
    preview,
    items: route?.contents ?? [],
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
      previous:
        current > 1 ? (current === 2 ? '/' : `/page/${current - 1}`) : null,
      next: current < total ? `/page/${current + 1}` : null,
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

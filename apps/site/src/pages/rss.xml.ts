import { bundle, posts, xml } from '../lib/content';
export function GET() {
  const settings = bundle.settings;
  const entries = posts
    .slice(0, 50)
    .map(
      (p) =>
        `<item><title>${xml(p.title)}</title><link>${xml(new URL(p.path, settings.siteUrl).href)}</link><guid isPermaLink="true">${xml(new URL(p.path, settings.siteUrl).href)}</guid><pubDate>${new Date(p.publishedAt).toUTCString()}</pubDate><description>${xml(p.excerpt)}</description>${p.categories.map((c) => `<category>${xml(c)}</category>`).join('')}</item>`,
    )
    .join('');
  return new Response(
    `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>${xml(settings.title)}</title><link>${xml(settings.siteUrl)}</link><description>${xml(settings.description)}</description><language>${xml(settings.locale || 'zh-CN')}</language>${entries}</channel></rss>`,
    { headers: { 'Content-Type': 'application/rss+xml; charset=utf-8' } },
  );
}

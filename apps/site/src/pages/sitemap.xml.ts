import { bundle, getRoutes, xml } from '../lib/content';
export function GET() {
  return new Response(
    `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">${getRoutes()
      .filter(
        (r) =>
          r.type !== 'redirect' &&
          r.type !== 'search' &&
          r.type !== 'safe-link' &&
          !r.content?.features?.seo?.noindex,
      )
      .map(
        (r) =>
          `<url><loc>${xml(new URL(r.path, bundle.settings.siteUrl).href)}</loc>${r.content ? `<lastmod>${xml(r.content.updatedAt)}</lastmod>` : ''}</url>`,
      )
      .join('')}</urlset>`,
    { headers: { 'Content-Type': 'application/xml; charset=utf-8' } },
  );
}

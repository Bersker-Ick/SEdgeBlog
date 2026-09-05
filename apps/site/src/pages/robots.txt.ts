import { bundle } from '../lib/content';
export function GET() {
  return new Response(
    `User-agent: *\nAllow: /\nDisallow: /search\nSitemap: ${new URL('/sitemap.xml', bundle.settings.siteUrl).href}\n`,
    { headers: { 'Content-Type': 'text/plain; charset=utf-8' } },
  );
}

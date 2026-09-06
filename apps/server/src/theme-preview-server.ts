import { Hono } from 'hono';
import { getCookie, setCookie } from 'hono/cookie';
import { serve } from '@hono/node-server';
import { realpath, stat } from 'node:fs/promises';
import { createReadStream } from 'node:fs';
import { Readable } from 'node:stream';
import { resolve, sep, extname } from 'node:path';
import type { Db } from './db.ts';
import { AppError } from './errors.ts';
import {
  authenticatedPreview,
  exchangePreviewTicket,
} from './theme-previews.ts';
import { previewOrigin } from './themes.ts';

const types: Record<string, string> = {
  '.html': 'text/html; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.json': 'application/json',
  '.wasm': 'application/wasm',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.webp': 'image/webp',
  '.gif': 'image/gif',
  '.avif': 'image/avif',
  '.pdf': 'application/pdf',
  '.mp3': 'audio/mpeg',
  '.m4a': 'audio/mp4',
  '.ogg': 'audio/ogg',
  '.oga': 'audio/ogg',
  '.opus': 'audio/ogg',
  '.wav': 'audio/wav',
  '.mp4': 'video/mp4',
  '.webm': 'video/webm',
  '.ico': 'image/x-icon',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.ttf': 'font/ttf',
  '.xml': 'application/xml; charset=utf-8',
  '.txt': 'text/plain; charset=utf-8',
};
export function createThemePreviewApp(db: Db) {
  const app = new Hono();
  // The reverse proxy terminates production TLS and preserves Host; never trust a caller-provided forwarded origin.
  const requestOrigin = (value: string) => {
    const request = new URL(value),
      configured = previewOrigin();
    if (configured) request.protocol = new URL(configured).protocol;
    return request.origin;
  };
  app.use('*', async (c, next) => {
    c.header('Cache-Control', 'no-store, private');
    c.header('Referrer-Policy', 'no-referrer');
    c.header('X-Content-Type-Options', 'nosniff');
    c.header('X-Robots-Tag', 'noindex, nofollow, noarchive');
    c.header('X-Frame-Options', 'DENY');
    c.header(
      'Content-Security-Policy',
      `default-src 'self'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' https: data:; font-src 'self' data:; media-src 'self' https:; connect-src 'self'; form-action 'none'; frame-src 'none'; frame-ancestors 'none'; object-src 'none'; base-uri 'self'; worker-src ${requestOrigin(c.req.url)}/pagefind/pagefind-worker.js; sandbox allow-scripts allow-same-origin allow-forms`,
    );
    if (!['GET', 'HEAD'].includes(c.req.method))
      return c.text('预览仅供阅读。', 405);
    // Pagefind may use its dedicated worker, but a service worker must never
    // retain control of private preview URLs after expiry or withdrawal.
    if (
      c.req.header('Service-Worker') ||
      c.req.header('Sec-Fetch-Dest') === 'serviceworker'
    )
      return c.text('预览不支持离线缓存。', 403);
    await next();
  });
  app.onError((error, c) =>
    c.text(
      error instanceof AppError
        ? error.message
        : '预览暂不可用，请从工作台重新打开。',
      error instanceof AppError ? (error.status as 400) : 503,
    ),
  );
  app.get('/__preview/enter', (c) => {
    const origin = requestOrigin(c.req.url);
    const ticket = c.req.query('ticket') || '';
    if (!/^[A-Za-z0-9_-]{40,100}$/.test(ticket))
      return c.text('请从工作台打开预览。', 401);
    const access = exchangePreviewTicket(db, ticket, origin);
    const secure = origin.startsWith('https:');
    setCookie(
      c,
      secure ? '__Host-sedge_preview' : 'sedge_preview',
      access.token,
      {
        httpOnly: true,
        secure,
        sameSite: 'Lax',
        path: '/',
        expires: new Date(access.expiresAt),
      },
    );
    return c.redirect('/', 303);
  });
  app.get('*', async (c) => {
    const origin = requestOrigin(c.req.url);
    const preview = authenticatedPreview(
      db,
      getCookie(
        c,
        origin.startsWith('https:') ? '__Host-sedge_preview' : 'sedge_preview',
      ),
      origin,
    );
    if (!preview) return c.text('预览会话已结束，请从工作台重新打开。', 401);
    let requested: string;
    try {
      requested = decodeURIComponent(new URL(c.req.url).pathname);
    } catch {
      return c.text('页面地址无效。', 400);
    }
    if (
      requested.includes('\\') ||
      requested.includes('\0') ||
      requested.split('/').some((p) => p === '..' || p === '.') ||
      /^\/(api|admin|__preview)(\/|$)/.test(requested)
    )
      return c.text('页面不存在。', 404);
    const root = await realpath(preview.directory);
    const relative = requested.replace(/^\/+/, '');
    const candidate = resolve(root, relative);
    const inside = (path: string) =>
      path === root || path.startsWith(root + sep);
    if (!inside(candidate)) return c.text('页面不存在。', 404);
    let file = candidate,
      code: 200 | 404 = 200;
    try {
      if ((await stat(file)).isDirectory()) file = resolve(file, 'index.html');
      file = await realpath(file);
    } catch {
      file = resolve(root, '404.html');
      code = 404;
      try {
        file = await realpath(file);
      } catch {
        return c.text('页面不存在。', 404);
      }
    }
    if (!inside(file) || !(await stat(file)).isFile())
      return c.text('页面不存在。', 404);
    c.header(
      'Content-Type',
      types[extname(file).toLowerCase()] || 'application/octet-stream',
    );
    const info = await stat(file);
    c.header('Accept-Ranges', 'bytes');
    if (extname(file).toLowerCase() === '.pdf') {
      c.header('Content-Disposition', 'attachment; filename="document.pdf"');
      c.header('Content-Security-Policy', "default-src 'none'; sandbox");
    }
    let start = 0,
      end = info.size - 1;
    const range = c.req.header('Range');
    if (range && code === 200) {
      const match = /^bytes=(\d*)-(\d*)$/.exec(range);
      if (match && (match[1] || match[2])) {
        start = match[1]
          ? Number(match[1])
          : Math.max(0, info.size - Number(match[2]));
        end =
          match[1] && match[2]
            ? Math.min(Number(match[2]), info.size - 1)
            : info.size - 1;
      } else start = -1;
      if (
        !Number.isSafeInteger(start) ||
        !Number.isSafeInteger(end) ||
        start < 0 ||
        start >= info.size ||
        end < start
      ) {
        c.header('Content-Range', `bytes */${info.size}`);
        return c.body(null, 416);
      }
      c.header('Content-Range', `bytes ${start}-${end}/${info.size}`);
    }
    const status = range && code === 200 ? 206 : code;
    c.header('Content-Length', String(Math.max(0, end - start + 1)));
    if (c.req.method === 'HEAD' || info.size === 0) return c.body(null, status);
    const stream = createReadStream(file, { start, end });
    return c.body(Readable.toWeb(stream) as ReadableStream, status);
  });
  return app;
}
export function startThemePreviewServer(db: Db) {
  const origin = previewOrigin();
  if (!origin) return null;
  const configured = new URL(origin),
    port = Number(
      process.env.SEDGE_PREVIEW_PORT ||
        configured.port ||
        (configured.protocol === 'https:' ? 443 : 80),
    );
  return serve({
    fetch: createThemePreviewApp(db).fetch,
    hostname: process.env.SEDGE_PREVIEW_HOST || '127.0.0.1',
    port,
  });
}

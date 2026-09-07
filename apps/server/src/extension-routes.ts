import { SummaryInputSchema } from '@sedge/contracts';
import { requestActor } from './authorization.ts';
import type { Hono } from 'hono';
import { z } from 'zod';
import { type Db } from './db.ts';
import { hash, rateLimit } from './auth.ts';
import { listPlugins, updatePlugin } from './extensions.ts';
import { listFeeds, saveFeed, deleteFeed } from './extension-feeds.ts';
import {
  listExtensionJobs,
  extensionJobDetail,
  retryExtensionJob,
  queueFeedRefresh,
  queueSummary,
  subscribe,
  consumeSubscriptionToken,
  listSubscribers,
} from './extension-jobs.ts';

export function registerExtensionRoutes(
  app: Hono<any>,
  db: Db,
  ip: (c: any) => string,
) {
  app.get('/api/admin/plugins', (c) => c.json({ data: listPlugins(db) }));
  app.put('/api/admin/plugins/:id', async (c) =>
    c.json({ data: updatePlugin(db, c.req.param('id'), await c.req.json()) }),
  );
  app.get('/api/admin/feeds', (c) => c.json({ data: listFeeds(db) }));
  app.post('/api/admin/feeds', async (c) =>
    c.json({ data: saveFeed(db, await c.req.json()) }, 201),
  );
  app.put('/api/admin/feeds/:id', async (c) =>
    c.json({ data: saveFeed(db, await c.req.json(), c.req.param('id')) }),
  );
  app.delete('/api/admin/feeds/:id', (c) => {
    deleteFeed(db, c.req.param('id'));
    return c.json({ data: { ok: true } });
  });
  app.post('/api/admin/feeds/:id/refresh', (c) =>
    c.json(
      {
        data: queueFeedRefresh(
          db,
          c.req.param('id'),
          requestActor(db, c.get('session')),
        ),
      },
      202,
    ),
  );
  app.get('/api/admin/extension-jobs', (c) =>
    c.json({ data: listExtensionJobs(db) }),
  );
  app.get('/api/admin/extension-jobs/:id', (c) =>
    c.json({ data: extensionJobDetail(db, c.req.param('id')) }),
  );
  app.post('/api/admin/extension-jobs/:id/retry', (c) =>
    c.json(
      {
        data: retryExtensionJob(
          db,
          c.req.param('id'),
          requestActor(db, c.get('session')),
        ),
      },
      202,
    ),
  );
  app.post('/api/admin/contents/:id/summarize', async (c) => {
    const input = SummaryInputSchema.parse(await c.req.json());
    return c.json(
      {
        data: queueSummary(
          db,
          c.req.param('id'),
          input.revision,
          requestActor(db, c.get('session')),
        ),
      },
      202,
    );
  });
  app.get('/api/admin/subscribers', (c) =>
    c.json({ data: listSubscribers(db) }),
  );
  app.post('/api/public/subscriptions', async (c) => {
    rateLimit(db, 'subscribe-ip:' + hash(ip(c)), 20, 3600);
    const input = await c.req.json();
    if (typeof input.email === 'string')
      rateLimit(
        db,
        'subscribe-email:' + hash(input.email.trim().toLowerCase()),
        5,
        86400,
      );
    return c.json({ data: subscribe(db, input) }, 202);
  });
  for (const purpose of ['confirm', 'unsubscribe'] as const) {
    app.get('/api/public/subscriptions/' + purpose, (c) => {
      const token = z
        .string()
        .regex(/^[A-Za-z0-9_-]{43}$/)
        .parse(c.req.query('token'));
      const label = purpose === 'confirm' ? '确认订阅' : '确认退订';
      c.header(
        'Content-Security-Policy',
        "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
      );
      c.header('Referrer-Policy', 'no-referrer');
      return c.html(
        `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>${label}</title><body style="font:18px system-ui;max-width:36rem;margin:4rem auto;padding:1rem"><h1>${label}</h1><form method="post"><input type="hidden" name="token" value="${token}"><button type="submit">${label}</button></form></body></html>`,
      );
    });
    app.post('/api/public/subscriptions/' + purpose, async (c) => {
      rateLimit(db, 'subscription-token:' + hash(ip(c)), 60, 3600);
      const json = c.req.header('content-type')?.includes('application/json');
      const input = json ? await c.req.json() : await c.req.parseBody();
      const token = z
        .string()
        .regex(/^[A-Za-z0-9_-]{43}$/)
        .parse(input.token);
      const data = consumeSubscriptionToken(db, token, purpose);
      if (json) return c.json({ data });
      c.header('Referrer-Policy', 'no-referrer');
      return c.html(
        `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>订阅设置</title><body><p>${data.message}</p></body></html>`,
      );
    });
  }
}

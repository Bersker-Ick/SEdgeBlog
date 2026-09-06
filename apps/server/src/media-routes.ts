import type { Hono } from 'hono';
import { z } from 'zod';
import type { Db } from './db.ts';
import { fail } from './errors.ts';
import {
  queryMedia,
  mediaGroups,
  uploadMedia,
  mediaUploadReceipt,
  updateMedia,
  batchMedia,
  mediaReferences,
} from './media.ts';
export function registerMediaRoutes(app: Hono<any>, db: Db) {
  app.get('/api/admin/media', (c) => {
    const items = [];
    let page = 1;
    while (true) {
      const result = queryMedia(db, { page, pageSize: 100 });
      items.push(...result.items);
      if (page >= result.totalPages) break;
      page++;
    }
    return c.json({ data: items });
  });
  app.post('/api/admin/media', async (c) => {
    const form = await c.req.formData(),
      file = form.get('file');
    if (!(file instanceof File)) fail(400, 'INVALID_FILE', '请选择图片');
    const operationId = form.get('operationId');
    return c.json(
      {
        data: await uploadMedia(
          db,
          file,
          {
            ...(operationId ? { operationId: String(operationId) } : {}),
            alt: String(form.get('alt') || ''),
            group: String(form.get('group') || ''),
          },
          undefined,
          c.get('session').accountId || c.get('session').username,
        ),
      },
      201,
    );
  });
  app.get('/api/admin/media/query', (c) =>
    c.json({ data: queryMedia(db, c.req.query()) }),
  );
  app.get('/api/admin/media/groups', (c) => c.json({ data: mediaGroups(db) }));
  app.get('/api/admin/media/uploads/:id', (c) =>
    c.json({
      data: mediaUploadReceipt(
        db,
        z.string().uuid().parse(c.req.param('id')),
        c.get('session').accountId || c.get('session').username,
      ),
    }),
  );
  app.post('/api/admin/media/batch', async (c) =>
    c.json({ data: batchMedia(db, await c.req.json()) }),
  );
  app.get('/api/admin/media/:id/references', (c) =>
    c.json({
      data: mediaReferences(db, z.string().uuid().parse(c.req.param('id'))),
    }),
  );
  app.patch('/api/admin/media/:id', async (c) =>
    c.json({
      data: updateMedia(
        db,
        z.string().uuid().parse(c.req.param('id')),
        await c.req.json(),
      ),
    }),
  );
}

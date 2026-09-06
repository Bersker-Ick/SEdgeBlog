import type { Hono } from 'hono';
import { z } from 'zod';
import type { Db } from './db.ts';
import { saveWriting, batchWriting, writingReceipt } from './writing.ts';
export function registerWritingRoutes(app: Hono<any>, db: Db) {
  app.post('/api/admin/writing/save', async (c) =>
    c.json({
      data: saveWriting(db, c.get('session').username, await c.req.json()),
    }),
  );
  app.get('/api/admin/writing/operations/:id', (c) =>
    c.json({
      data: writingReceipt(
        db,
        c.get('session').username,
        z.string().uuid().parse(c.req.param('id')),
      ),
    }),
  );
  app.post('/api/admin/writing/batch', async (c) =>
    c.json({
      data: batchWriting(db, c.get('session').username, await c.req.json()),
    }),
  );
}

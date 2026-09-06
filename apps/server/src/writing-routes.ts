import { deploymentTargets } from './config.ts';
import { requestActor } from './authorization.ts';
import { listPlugins } from './extensions.ts';
import { settings } from './content.ts';
import type { Hono } from 'hono';
import { z } from 'zod';
import type { Db } from './db.ts';
import { saveWriting, batchWriting, writingReceipt } from './writing.ts';
export function registerWritingRoutes(app: Hono<any>, db: Db) {
  app.get('/api/admin/writing/plugins', (c) =>
    c.json({
      data: listPlugins(db).map((p) => ({
        id: p.id,
        enabled: p.enabled,
        configured: p.configured,
      })),
    }),
  );
  app.get('/api/admin/writing/settings', (c) => {
    const value = settings(db);
    return c.json({
      data: {
        availableTargets: deploymentTargets(),
        authors: value.authors,
        categoryDefinitions: value.categoryDefinitions,
      },
    });
  });
  app.post('/api/admin/writing/save',async c=>{const body=await c.req.json();const actor=requestActor(db,c.get('session'));return c.json({data:saveWriting(db,actor.username,body)});});
  app.get('/api/admin/writing/operations/:id', (c) =>
    c.json({
      data: writingReceipt(
        db,
        c.get('session').username,
        z.string().uuid().parse(c.req.param('id')),
      ),
    }),
  );
  app.post('/api/admin/writing/batch',async c=>{const body=await c.req.json();const actor=requestActor(db,c.get('session'));return c.json({data:batchWriting(db,actor.username,body)});});
}

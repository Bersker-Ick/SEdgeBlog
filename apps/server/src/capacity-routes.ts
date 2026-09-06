import type { Hono } from 'hono';
import type { Db } from './db.ts';
import { requestActor } from './authorization.ts';
import { readTargets } from './worker.ts';
import {
  initReleaseCapacity,
  releaseCapacityPage,
  acknowledgeReleaseCapacity,
} from './release-capacity.ts';
export function registerCapacityRoutes(app: Hono<any>, db: Db) {
  initReleaseCapacity(db);
  app.get('/api/admin/releases/:id/capacity', (c) =>
    c.json({
      data: releaseCapacityPage(
        db,
        c.req.param('id'),
        requestActor(db, c.get('session')),
      ),
    }),
  );
  app.post('/api/admin/releases/:id/capacity/acknowledge', async (c) => {
    const actor = requestActor(db, c.get('session')),
      input = await c.req.json();
    return c.json({
      data: await acknowledgeReleaseCapacity(
        db,
        actor,
        c.req.param('id'),
        input,
        await readTargets(),
      ),
    });
  });
}

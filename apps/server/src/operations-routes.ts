import { requestActor } from './authorization.ts';
import type { Hono } from 'hono';
import { z } from 'zod';
import type { Db } from './db.ts';
import {
  operationsState,
  updateOperations,
  enqueueBackup,
  retryBackup,
  acknowledgeAlert,
  schedules,
  schedulePublish,
  cancelSchedule,
  reschedulePublish,
} from './operations.ts';
export function registerOperationsRoutes(app: Hono<any>, db: Db) {
  app.get('/api/admin/operations', (c) =>
    c.json({ data: operationsState(db) }),
  );
  app.put('/api/admin/operations', async (c) =>
    c.json({ data: updateOperations(db, await c.req.json()) }),
  );
  app.post('/api/admin/operations/backups', async (c) => {
    const body = z
      .object({ operationId: z.uuid() })
      .strict()
      .parse(await c.req.json());
    return c.json(
      {
        data: enqueueBackup(
          db,
          requestActor(db, c.get('session')),
          body.operationId,
        ),
      },
      201,
    );
  });
  app.post('/api/admin/operations/backups/:id/retry', (c) =>
    c.json({
      data: retryBackup(
        db,
        z.uuid().parse(c.req.param('id')),
        false,
        requestActor(db, c.get('session')),
      ),
    }),
  );
  app.post('/api/admin/operations/backups/:id/reconcile', (c) =>
    c.json({
      data: retryBackup(
        db,
        z.uuid().parse(c.req.param('id')),
        true,
        requestActor(db, c.get('session')),
      ),
    }),
  );
  app.post('/api/admin/operations/alerts/:id/acknowledge', (c) =>
    c.json({ data: acknowledgeAlert(db, z.uuid().parse(c.req.param('id'))) }),
  );
  app.get('/api/admin/publish-schedules', (c) =>
    c.json({
      data: schedules(
        db,
        c.req.query('contentId')
          ? z.uuid().parse(c.req.query('contentId'))
          : undefined,
      ),
    }),
  );
  app.post('/api/admin/publish-schedules', async (c) =>
    c.json(
      {
        data: schedulePublish(
          db,
          c.get('session').username,
          await c.req.json(),
        ),
      },
      201,
    ),
  );
  app.delete('/api/admin/publish-schedules/:id', async (c) => {
    const body = z
      .object({ baseRevision: z.number().int().positive() })
      .strict()
      .parse(await c.req.json());
    return c.json({
      data: cancelSchedule(
        db,
        z.uuid().parse(c.req.param('id')),
        body.baseRevision,
      ),
    });
  });
  app.post('/api/admin/publish-schedules/:id/reschedule', async (c) =>
    c.json({
      data: reschedulePublish(
        db,
        c.get('session').username,
        z.uuid().parse(c.req.param('id')),
        await c.req.json(),
      ),
    }),
  );
}

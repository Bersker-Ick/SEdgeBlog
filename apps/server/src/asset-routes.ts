import type { Hono } from 'hono';
import { z } from 'zod';
import { createReadStream } from 'node:fs';
import { Readable } from 'node:stream';
import type { Db } from './db.ts';
import { requestActor } from './authorization.ts';
import {
  listAssets,
  getAsset,
  createAssetUpload,
  receiveAssetPart,
  assetUploadReceipt,
  completeAssetUpload,
  cancelAssetUpload,
  createAssetVersion,
  getAssetJob,
  retryAssetJob,
  patchAsset,
  shareAsset,
  transferAssetVersion,
  assetSourceDownload,
} from './assets.ts';
export function registerAssetRoutes(app: Hono<any>, db: Db) {
  const actor = (c: any) => requestActor(db, c.get('session')),
    id = (c: any) => z.uuid().parse(c.req.param('id'));
  app.get('/api/admin/assets', async (c) =>
    c.json({ data: await listAssets(db, actor(c), c.req.query()) }),
  );
  app.post('/api/admin/assets/uploads', async (c) => {
    const who = actor(c),
      input = await c.req.json();
    return c.json({ data: await createAssetUpload(db, who, input) }, 201);
  });
  app.put('/api/admin/assets/uploads/:id/parts/:part', async (c) =>
    c.json({
      data: await receiveAssetPart(
        db,
        actor(c),
        id(c),
        z.coerce.number().int().min(0).parse(c.req.param('part')),
        c.req.header('x-part-sha256') || '',
        c.req.raw.body,
      ),
    }),
  );
  app.get('/api/admin/assets/uploads/:id', (c) =>
    c.json({ data: assetUploadReceipt(db, actor(c), id(c)) }),
  );
  app.post('/api/admin/assets/uploads/:id/complete', async (c) =>
    c.json({ data: await completeAssetUpload(db, actor(c), id(c)) }),
  );
  app.delete('/api/admin/assets/uploads/:id', (c) =>
    c.json({ data: cancelAssetUpload(db, actor(c), id(c)) }),
  );
  app.get('/api/admin/assets/jobs/:id', (c) =>
    c.json({ data: getAssetJob(db, actor(c), id(c)) }),
  );
  app.post('/api/admin/assets/jobs/:id/retry', (c) =>
    c.json({ data: retryAssetJob(db, actor(c), id(c)) }),
  );
  app.post('/api/admin/assets/jobs/:id/reconcile', (c) =>
    c.json({ data: retryAssetJob(db, actor(c), id(c), true) }),
  );
  app.get('/api/admin/assets/:id', (c) =>
    c.json({ data: getAsset(db, actor(c), id(c)) }),
  );
  app.patch('/api/admin/assets/:id', async (c) => {
    const who = actor(c),
      input = await c.req.json();
    return c.json({ data: patchAsset(db, who, id(c), input) });
  });
  app.patch('/api/admin/assets/:id/share', async (c) => {
    const who = actor(c),
      input = await c.req.json();
    return c.json({ data: shareAsset(db, who, id(c), input) });
  });
  app.post('/api/admin/assets/:id/versions', async (c) => {
    const who = actor(c),
      input = await c.req.json();
    return c.json({ data: createAssetVersion(db, who, id(c), input) }, 201);
  });
  app.post('/api/admin/assets/:id/versions/:versionId/transfer', async (c) => {
    const who = actor(c),
      input = await c.req.json();
    return c.json(
      {
        data: transferAssetVersion(
          db,
          who,
          id(c),
          z.uuid().parse(c.req.param('versionId')),
          input,
        ),
      },
      201,
    );
  });
  app.get('/api/admin/assets/:id/source', async (c) => {
    const file = await assetSourceDownload(db, actor(c), id(c));
    c.header('Content-Type', 'application/octet-stream');
    c.header(
      'Content-Disposition',
      `attachment; filename*=UTF-8''${encodeURIComponent(file.name)}`,
    );
    c.header('X-Content-Type-Options', 'nosniff');
    c.header('Content-Length', String(file.size));
    return c.body(
      Readable.toWeb(createReadStream(file.path)) as ReadableStream,
    );
  });
}

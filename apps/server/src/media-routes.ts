import type { Hono } from 'hono';
import { z } from 'zod';
import type { Db } from './db.ts';
import { fail } from './errors.ts';
import { requestActor, authorize, ownMedia } from './authorization.ts';
import {
  queryMedia,
  mediaGroups,
  uploadMedia,
  mediaUploadReceipt,
  updateMedia,
  batchMedia,
  mediaReferences,
} from './media.ts';
import { uploadAssetImage, imageAssetUploadReceipt } from './assets.ts';
export function registerMediaRoutes(app: Hono<any>, db: Db) {
  const actor = (c: any) => requestActor(db, c.get('session'));
  app.get('/api/admin/media', (c) => {
    const who = actor(c),
      query = c.req.query();
    // Transitional shape: callers that pass no paging keep receiving the full
    // array they always received, while an explicit page/pageSize gets a real
    // page so a large library is never assembled in memory.
    if (query.page === undefined && query.pageSize === undefined) {
      const items = [];
      let page = 1;
      while (true) {
        const result = queryMedia(db, { page, pageSize: 100 }, who);
        items.push(...result.items);
        if (page >= result.totalPages) break;
        page++;
      }
      return c.json({ data: items });
    }
    const result = queryMedia(db, query, who);
    return c.json({ data: result });
  });
  app.post('/api/admin/media', async (c) => {
    const who = actor(c);
    authorize(db, who, 'media.write');
    const form = await c.req.formData(),
      file = form.get('file');
    if (!(file instanceof File)) fail(400, 'INVALID_FILE', '请选择图片');
    const operationId = form.get('operationId')
        ? z.uuid().parse(form.get('operationId'))
        : undefined,
      input = {
        operationId,
        storagePolicyId: form.get('storagePolicyId')
          ? z.string().min(1).max(100).parse(form.get('storagePolicyId'))
          : undefined,
        alt: String(form.get('alt') || ''),
        group: String(form.get('group') || ''),
      };
    authorize(db, who, 'media.write');
    // Only historical upload receipts use the original byte-preserving replay path.
    const legacy =
      operationId &&
      (db
        .prepare(
          'SELECT account_id FROM media_upload_operations WHERE operation_id=?',
        )
        .get(operationId) as any);
    if (legacy) {
      if (legacy.account_id !== who.accountId)
        fail(404, 'UPLOAD_NOT_FOUND', '上传记录不存在');
      const media = await uploadMedia(
        db,
        file,
        input,
        undefined,
        who.accountId,
      );
      authorize(db, who, 'media.write');
      ownMedia(db, media.id, who);
      return c.json({ data: media }, 201);
    }
    return c.json({ data: await uploadAssetImage(db, who, file, input) }, 201);
  });
  app.get('/api/admin/media/query', (c) =>
    c.json({ data: queryMedia(db, c.req.query(), actor(c)) }),
  );
  app.get('/api/admin/media/groups', (c) =>
    c.json({ data: mediaGroups(db, actor(c)) }),
  );
  app.get('/api/admin/media/uploads/:id', (c) => {
    const who = actor(c),
      id = z.uuid().parse(c.req.param('id'));
    if (db.prepare('SELECT id FROM asset_uploads WHERE id=?').get(id))
      return c.json({ data: imageAssetUploadReceipt(db, who, id) });
    const result = mediaUploadReceipt(db, id, who.accountId);
    if (result.media)
      authorize(db, who, 'media.read', { mediaId: result.media.id });
    return c.json({ data: result });
  });
  app.post('/api/admin/media/batch', async (c) => {
    const who = actor(c),
      input = await c.req.json();
    return c.json({ data: batchMedia(db, input, who) });
  });
  app.get('/api/admin/media/:id/references', (c) =>
    c.json({
      data: mediaReferences(db, z.uuid().parse(c.req.param('id')), actor(c)),
    }),
  );
  app.patch('/api/admin/media/:id', async (c) => {
    const who = actor(c),
      input = await c.req.json();
    return c.json({
      data: updateMedia(db, z.uuid().parse(c.req.param('id')), input, who),
    });
  });
}

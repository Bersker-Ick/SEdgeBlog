import type { Hono } from 'hono';
import { getCookie } from 'hono/cookie';
import { Readable } from 'node:stream';
import { createReadStream } from 'node:fs';
import { join, sep } from 'node:path';
import { realpathSync } from 'node:fs';
import type { Db } from './db.ts';
import { getSession } from './auth.ts';
import { requestActor } from './authorization.ts';
import {
  authorizeAsset,
  assertAssetScanAccepted,
  assetRoot,
  digestAssetFile,
} from './assets.ts';
import { isBundledMediaUrl } from '@sedge/contracts';
import { fail } from './errors.ts';
export function registerLocalMediaRoutes(app: Hono<any>, db: Db) {
  app.on(['GET', 'HEAD'], '/_media/*', async (c) => {
    const session = getSession(db, getCookie(c, 'sedge_session'));
    if (!session) fail(401, 'AUTH_REQUIRED', '请先登录');
    const actor = requestActor(db, session),
      url = c.req.path;
    if (!isBundledMediaUrl(url)) fail(404, 'LOCAL_MEDIA_MISSING', '素材不存在');
    const file = db
      .prepare(
        "SELECT f.*,v.source_id FROM asset_files f JOIN asset_versions v ON v.id=f.version_id WHERE f.url=? AND f.remote_verified=1 AND v.state='ready'",
      )
      .get(url) as any;
    if (!file) fail(404, 'LOCAL_MEDIA_MISSING', '素材不存在');
    authorizeAsset(db, actor, file.source_id);
    assertAssetScanAccepted(db, file.source_id);
    if (!/^versions\/[a-f0-9-]{36}\/[\w.-]+$/.test(file.path))
      fail(409, 'LOCAL_MEDIA_INVALID', '素材路径无效');
    const root = assetRoot(db),
      path = join(root, file.path);
    if (!realpathSync(path).startsWith(realpathSync(root) + sep))
      fail(409, 'LOCAL_MEDIA_INVALID', '素材路径无效');
    const actual = await digestAssetFile(path);
    requestActor(db, session);
    authorizeAsset(db, actor, file.source_id);
    assertAssetScanAccepted(db, file.source_id);
    if (actual.size !== file.size || actual.sha256 !== file.sha256)
      fail(409, 'LOCAL_MEDIA_INVALID', '素材文件已改变，请从备份恢复');
    c.header('Cache-Control', 'private, no-store');
    c.header('X-Content-Type-Options', 'nosniff');
    c.header('Cross-Origin-Resource-Policy', 'same-origin');
    c.header('Content-Type', file.mime);
    c.header('Accept-Ranges', 'bytes');
    if (file.mime === 'application/pdf') {
      c.header('Content-Disposition', 'attachment; filename="document.pdf"');
      c.header('Content-Security-Policy', "sandbox; default-src 'none'");
    }
    let start = 0,
      end = file.size - 1,
      status: 200 | 206 = 200;
    const range = c.req.header('range');
    if (range) {
      const m = /^bytes=(\d*)-(\d*)$/.exec(range);
      if (!m || (!m[1] && !m[2])) {
        c.header('Content-Range', `bytes */${file.size}`);
        return c.body(null, 416);
      }
      if (m[1]) {
        start = Number(m[1]);
        end = m[2] ? Math.min(Number(m[2]), end) : end;
      } else start = Math.max(0, file.size - Number(m[2]));
      if (
        !Number.isSafeInteger(start) ||
        !Number.isSafeInteger(end) ||
        start > end ||
        start >= file.size
      ) {
        c.header('Content-Range', `bytes */${file.size}`);
        return c.body(null, 416);
      }
      status = 206;
      c.header('Content-Range', `bytes ${start}-${end}/${file.size}`);
    }
    c.header('Content-Length', String(end - start + 1));
    if (c.req.method === 'HEAD') return c.body(null, status);
    return c.body(
      Readable.toWeb(createReadStream(path, { start, end })) as ReadableStream,
      status,
    );
  });
}

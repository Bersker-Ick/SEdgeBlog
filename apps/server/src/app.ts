import { CommentModerationInputSchema } from '@sedge/contracts';
import {
  PublicationSelectionInputSchema as SelectionSchema,
  PublicationReasonInputSchema,
  PublicationOperationInputSchema,
} from '@sedge/contracts';
import { registerCapacityRoutes } from './capacity-routes.ts';
import { registerLocalMediaRoutes } from './local-media-routes.ts';
import { registerStorageRoutes } from './storage-routes.ts';
import { registerAssetRoutes } from './asset-routes.ts';
import { assetMediaManifest } from './assets.ts';
import { registerTemplateRoutes } from './templates.ts';
import { registerAnalyticsRoutes } from './analytics.ts';
import { registerSecurityRoutes } from './security-routes.ts';
import { isStepUpRoute, requireStepUp } from './security.ts';
import type { Session } from './auth.ts';
import {
  resolveActor,
  requestActor,
  authorizeRoute,
  authorize,
  can,
  ownContent,
} from './authorization.ts';
import {
  queueAuthorizedRelease,
  queueAuthorizedPublication,
  publicationOperation,
  createPublicationGrant,
  registerReviewRoutes,
} from './reviews.ts';
import { Hono } from 'hono';
import { registerAccountRoutes } from './accounts.ts';
import { registerModerationRoutes } from './moderation.ts';
import { registerWritingRoutes } from './writing-routes.ts';
import { cors } from 'hono/cors';
import { bodyLimit } from 'hono/body-limit';
import { getCookie, setCookie, deleteCookie } from 'hono/cookie';
import { serveStatic } from '@hono/node-server/serve-static';
import { readFile, stat } from 'node:fs/promises';
import { createReadStream } from 'node:fs';
import { Readable } from 'node:stream';
import { resolve } from 'node:path';
import { z, ZodError } from 'zod';
import { ContentInputSchema, SiteSettingsSchema, PreviewInputSchema } from '@sedge/contracts';
import { type Db, now, uid, audit } from './db.ts';
import { AppError, fail } from './errors.ts';
import {
  hash,
  verifyPassword,
  newSession,
  getSession,
  rateLimit,
  newVisitor,
  getActor,
} from './auth.ts';
import {
  getContent,
  saveContent,
  settings,
  rowOf,
  revisionOf,
  queueRelease,
  rollback,
  withdrawContent,
  publicSubject,
  snapshot,
} from './content.ts';
import { addComment, like, moderate, replyToComment } from './interactions.ts';
import { registerMediaRoutes } from './media-routes.ts';
import { registerOperationsRoutes } from './operations-routes.ts';
import { createFullBackup } from './archive.ts';
import { createBackup, exportData } from './backup.ts';
import { deploymentTargets } from './config.ts';
import { registerThemeRoutes } from './theme-routes.ts';
import { isThemePreviewOrigin } from './themes.ts';
import { registerExtensionRoutes } from './extension-routes.ts';
import { ensureExtensions } from './extensions.ts';
import { ThemeError } from '@sedge/theme-tools';
const cookieName = 'sedge_session';

export function createApp(db: Db) {
  ensureExtensions(db);
  const app = new Hono<any>();
  const ip = (c: any) =>
    process.env.TRUST_PROXY === '1'
      ? String(c.req.header('x-forwarded-for') || 'unknown')
          .split(',')[0]
          .trim()
      : 'direct';
  const origins = () =>
    new Set(
      [
        ...(
          process.env.ALLOWED_ORIGINS ||
          'http://localhost:5173,http://localhost:3000,http://localhost:4321,http://127.0.0.1:5173,http://127.0.0.1:3000,http://127.0.0.1:4321'
        ).split(','),
        new URL(settings(db).siteUrl).origin,
      ].filter((origin) => !!origin && origin !== 'null'),
    );
  app.use('/api/*', async (c, next) => {
    c.header('Cache-Control', 'no-store');
    c.header('X-Content-Type-Options', 'nosniff');
    await next();
  });
  app.use(
    '/api/*',
    cors({
      origin: (o) => (origins().has(o) ? o : undefined),
      credentials: true,
      allowHeaders: [
        'Content-Type',
        'X-CSRF-Token',
        'X-Visitor-Token',
        'X-Part-SHA256',
      ],
      allowMethods: ['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS'],
      maxAge: 600,
    }),
  );
  app.use(
    '/api/analytics/events',
    bodyLimit({
      maxSize: 8192,
      onError: (c) =>
        c.json({ error: { code: 'TOO_LARGE', message: '采集批次过大' } }, 413),
    }),
  );
  app.use(
    '/api/auth/*',
    bodyLimit({
      maxSize: 65536,
      onError: (c) =>
        c.json(
          { error: { code: 'TOO_LARGE', message: '验证请求过大，请重新开始' } },
          413,
        ),
    }),
  );
  app.use(
    '/api/admin/security/*',
    bodyLimit({
      maxSize: 65536,
      onError: (c) =>
        c.json(
          { error: { code: 'TOO_LARGE', message: '验证请求过大，请重新开始' } },
          413,
        ),
    }),
  );
  // Specific small-body limits must precede the upload-size buffer: chunked
  // requests are consumed by each bodyLimit middleware before routing.
  app.use(
    '/api/*',
    bodyLimit({
      maxSize: 16 * 1024 * 1024,
      onError: (c) =>
        c.json({ error: { code: 'TOO_LARGE', message: '请求内容过大' } }, 413),
    }),
  );
  app.use('/api/*', async (c, next) => {
    if (c.req.method !== 'GET' && c.req.method !== 'OPTIONS') {
      const origin = c.req.header('origin');
      if (
        origin &&
        (isThemePreviewOrigin(origin) ||
          (!origins().has(origin) &&
            !(
              c.req.path.startsWith('/api/public/subscriptions/') &&
              origin === new URL(c.req.url).origin
            )))
      )
        fail(403, 'ORIGIN_DENIED', '当前来源不允许此操作');
    }
    await next();
  });
  app.onError((err, c) => {
    if (err instanceof ThemeError)
      return c.json({ error: { code: err.code, message: err.message } }, 400);
    if (err instanceof AppError)
      return c.json(
        {
          error: {
            code: err.code,
            message: err.message,
            ...(err.details ? { details: err.details } : {}),
          },
        },
        err.status as any,
      );
    if (err instanceof ZodError)
      return c.json(
        {
          error: {
            code: 'VALIDATION',
            message: '请检查输入内容',
            details: err.issues.map((i) => ({
              path: i.path,
              message: i.message,
            })),
          },
        },
        400,
      );
    if (err instanceof SyntaxError)
      return c.json(
        { error: { code: 'INVALID_JSON', message: '请求格式无效' } },
        400,
      );
    // No SQL, SDK responses, tokens or private body reach logs or clients.
    console.error(
      JSON.stringify({
        event: 'request_error',
        path: c.req.path,
        kind: err.name,
      }),
    );
    return c.json(
      { error: { code: 'INTERNAL', message: '操作未完成，请稍后重试' } },
      500,
    );
  });
  app.get('/health', (c) => c.json({ status: 'ok' }));
  app.post('/api/auth/logout', (c) => {
    const token = getCookie(c, cookieName);
    const session = getSession(db, token);
    if (!session || c.req.header('x-csrf-token') !== session.csrfToken)
      fail(403, 'CSRF', '会话已过期，请重新登录');
    db.prepare('DELETE FROM sessions WHERE token_hash=?').run(hash(token!));
    deleteCookie(c, cookieName, { path: '/' });
    return c.json({ data: { ok: true } });
  });
  app.use('/api/admin/*', async (c, next) => {
    const session = getSession(db, getCookie(c, cookieName));
    if (!session) fail(401, 'AUTH_REQUIRED', '请先登录');
    if (
      !['GET', 'HEAD', 'OPTIONS'].includes(c.req.method) &&
      c.req.header('x-csrf-token') !== session.csrfToken
    )
      fail(403, 'CSRF', '会话校验失败，请重新登录');
    const actor = resolveActor(db, session.username);
    authorizeRoute(db, actor, c.req.method, c.req.path);
    if (isStepUpRoute(c.req.method, c.req.path))
      requireStepUp(db, session);
    c.set('session', session);
    // Re-check after asynchronous body consumption, before a route can mutate data.
    for (const method of [
      'json',
      'formData',
      'parseBody',
      'text',
      'arrayBuffer',
    ] as const) {
      const original = c.req[method].bind(c.req);
      (c.req as any)[method] = async (...args: any[]) => {
        const result = await (original as any)(...args);
        requestActor(db, session);
        return result;
      };
    }
    if (
      c.req.path === '/api/admin/export' ||
      /^\/api\/admin\/backups\/[^/]+$/.test(c.req.path) ||
      (!['GET', 'HEAD'].includes(c.req.method) &&
        /^\/api\/admin\/(backups|operations)(?:\/|$)/.test(c.req.path))
    )
      requireStepUp(db, session);
    await next();
  });
  app.get('/api/admin/session', (c) => {
    const s = c.get('session') as any;
    return c.json({
      data: {
        username: s.username,
        csrfToken: s.csrfToken,
        accountId: s.accountId,
        role: resolveActor(db, s.username).role,
      },
    });
  });
  registerSecurityRoutes(app, db);
  registerReviewRoutes(app, db);
  registerTemplateRoutes(app, db);
  registerAnalyticsRoutes(app, db, ip);
  registerThemeRoutes(app, db);
  registerAccountRoutes(app, db);
  registerModerationRoutes(app, db);
  registerWritingRoutes(app, db);
  registerMediaRoutes(app, db);
  registerAssetRoutes(app, db);
  registerLocalMediaRoutes(app, db);
  registerStorageRoutes(app, db);
  registerCapacityRoutes(app, db);
  registerOperationsRoutes(app, db);
  registerExtensionRoutes(app, db, ip);
  app.get('/api/admin/contents', (c) =>
    c.json({
      data: (
        db
          .prepare('SELECT id FROM contents ORDER BY updated_at DESC')
          .all() as { id: string }[]
      )
        .filter((r) =>
          can(db, requestActor(db, c.get('session')), 'content.read', {
            contentId: r.id,
          }),
        )
        .map((r) => getContent(db, r.id))
        .filter(
          (content) =>
            !c.req.query('kind') ||
            content.content.kind === c.req.query('kind'),
        ),
    }),
  );
  app.get('/api/admin/contents/:id', (c) =>
    c.json({ data: getContent(db, c.req.param('id')) }),
  );
  app.post('/api/admin/contents', async (c) => {
    const input = await c.req.json(),
      actor = requestActor(db, c.get('session'));
    return c.json(
      {
        data: db.transaction(() => {
          authorize(db, actor, 'content.write');
          const saved = saveContent(db, input);
          ownContent(db, saved.id, actor);
          return saved;
        })(),
      },
      201,
    );
  });
  app.put('/api/admin/contents/:id', async (c) => {
    const input = await c.req.json(),
      actor = requestActor(db, c.get('session')),
      id = c.req.param('id');
    return c.json({
      data: db.transaction(() => {
        authorize(db, actor, 'content.write', { contentId: id });
        const saved = saveContent(db, input, id);
        ownContent(db, id, actor);
        return saved;
      })(),
    });
  });
  app.get('/api/admin/contents/:id/revisions', (c) => {
    rowOf(db, c.req.param('id'));
    return c.json({
      data: (
        db
          .prepare(
            'SELECT revision,value,created_at FROM revisions WHERE content_id=? ORDER BY revision DESC',
          )
          .all(c.req.param('id')) as {
          revision: number;
          value: string;
          created_at: string;
        }[]
      ).map((r) => ({
        revision: r.revision,
        createdAt: r.created_at,
        content: JSON.parse(r.value),
      })),
    });
  });
  const previewMedia = (c: any) => {
    const actor = authorize(db, requestActor(db, c.get('session')), 'media.read');
    const mediaManifest = assetMediaManifest(db);
    if (!['owner', 'admin'].includes(actor.role)) {
      const allowed = new Set((db.prepare('SELECT id FROM asset_sources WHERE account_id=? OR shared=1').all(actor.accountId) as {id:string}[]).map(row => row.id));
      mediaManifest.images = mediaManifest.images.filter(item => allowed.has(item.sourceId));
      mediaManifest.attachments = mediaManifest.attachments.filter(item => allowed.has(item.sourceId));
    }
    return mediaManifest;
  };
  app.get('/api/admin/preview-context', c => c.json({data: {siteUrl: settings(db).siteUrl, mediaManifest: previewMedia(c)}}));
  app.post('/api/admin/preview', async (c) => {
    const input = PreviewInputSchema.parse(await c.req.json());
    const { renderContent } = await import('@sedge/render');
    const siteUrl = settings(db).siteUrl;
    return c.json({
      data: {
        ...(await renderContent(input.format, input.body, {
          mediaManifest: previewMedia(c),
          siteUrl,
        })),
        siteUrl,
      },
    });
  });
  app.get('/api/admin/settings', (c) => c.json({ data: settings(db) }));
  app.put('/api/admin/settings', async (c) => {
    const value = SiteSettingsSchema.parse(await c.req.json());
    db.prepare('UPDATE settings SET value=? WHERE id=1').run(
      JSON.stringify(value),
    );
    audit(db, 'settings.save');
    return c.json({ data: value });
  });
  const targets = (requested?: string[]) => {
    const configured = deploymentTargets();
    if (requested?.some((t) => !configured.includes(t)))
      fail(400, 'TARGET_UNKNOWN', '发布目标未配置');
    return requested || configured;
  };
  const releasePageLimit = (raw?: string) => {
    if (raw === undefined || raw === '') return 25;
    const value = Number(raw);
    if (!Number.isInteger(value) || value < 1) fail(400, 'PAGE_INVALID', '分页大小无效');
    return Math.min(value, 100);
  };
  const releasePageCursor = (raw?: string) => {
    if (raw === undefined || raw === '') return 0;
    const value = Number(raw);
    if (!Number.isInteger(value) || value < 0) fail(400, 'PAGE_INVALID', '分页位置无效');
    return value;
  };
  app.post('/api/admin/publish', async (c) => {
    const input = SelectionSchema.parse(await c.req.json());
    return c.json(
      {
        data: queueAuthorizedPublication(
          db,
          requestActor(db, c.get('session')),
          input.operationId,
          input.selections,
          targets(input.targets),
          input.reason,
        ),
      },
      202,
    );
  });
  app.get('/api/admin/publish-operations/:id', (c) => {
    const parsed = PublicationOperationInputSchema.parse({
      operationId: c.req.param('id'),
    });
    return c.json({
      data: publicationOperation(
        db,
        requestActor(db, c.get('session')),
        parsed.operationId,
      ),
    });
  });
  app.post('/api/admin/contents/:id/withdraw', (c) => {
    const a = requestActor(db, c.get('session')),
      configured = targets();
    return c.json(
      {
        data: db.transaction(() => {
          authorize(db, a, 'content.override');
          const result = withdrawContent(db, c.req.param('id'), configured);
          const bundle = JSON.parse(
            (
              db
                .prepare('SELECT bundle FROM releases WHERE id=?')
                .get(result.releaseId) as any
            ).bundle,
          );
          const grant = createPublicationGrant(
            db,
            a,
            bundle.contents.map((x: any) => ({
              id: x.id,
              revision: x.revision,
            })),
            configured,
          );
          db.prepare('INSERT INTO release_review_links VALUES(?,?)').run(
            result.releaseId,
            grant,
          );
          return result;
        })(),
      },
      202,
    );
  });
  app.get('/api/admin/releases', (c) => {
    const limit = releasePageLimit(c.req.query('limit'));
    const before = releasePageCursor(c.req.query('before'));
    const attention = c.req.query('attention') === '1';
    const rows = (
      db
        .prepare(
          `SELECT r.id id,r.generation generation,r.created_at created_at,r.state state,r.error error,r.revoked revoked,s.theme theme
FROM releases r LEFT JOIN release_summaries s ON s.release_id=r.id
WHERE r.generation < ?${attention ? ` AND (r.state IN ('queued','building','failed') OR r.revoked=1
  OR EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state IN ('unknown','blocked','failed'))
  OR EXISTS(SELECT 1 FROM cleanup_jobs cl WHERE cl.release_id=r.id AND cl.state<>'deleted'))` : ''}
ORDER BY r.generation DESC LIMIT ?`,
        )
        .all(before, limit + 1) as any[]
    ).slice(0, limit);
    const ids = rows.map((row) => row.id);
    const marks = ids.map(() => '?').join(',');
    const grouped = (sql: string) => {
      const map = new Map<string, any[]>();
      for (const row of ids.length
        ? (db.prepare(sql).all(...ids) as any[])
        : [])
        map.set(row.release_id, [...(map.get(row.release_id) ?? []), row]);
      return map;
    };
    const deployments = grouped(
      `SELECT id,release_id,target,state,url,error FROM deployments WHERE release_id IN (${marks}) ORDER BY release_id,target`,
    );
    const cleanup = grouped(
      `SELECT id,release_id,target,state,error FROM cleanup_jobs WHERE release_id IN (${marks}) ORDER BY release_id,target`,
    );
    return c.json({
      data: {
        items: rows.map((row) => ({
          id: row.id,
          generation: row.generation,
          createdAt: row.created_at,
          state: row.state,
          error: row.error,
          revoked: !!row.revoked,
          theme: row.theme ? JSON.parse(row.theme) : null,
          deployments: deployments.get(row.id) ?? [],
          cleanup: cleanup.get(row.id) ?? [],
        })),
        nextCursor:
          rows.length === limit
            ? rows[rows.length - 1].generation
            : null,
        hasMore: rows.length === limit,
      },
    });
  });
  app.get('/api/admin/releases/:id', (c) => {
    authorize(db, requestActor(db, c.get('session')), 'content.publish');
    const row = db
      .prepare(
        `SELECT r.id id,r.generation generation,r.created_at created_at,r.state state,r.error error,r.revoked revoked,s.theme theme
FROM releases r LEFT JOIN release_summaries s ON s.release_id=r.id WHERE r.id=?`,
      )
      .get(c.req.param('id')) as any;
    if (!row) fail(404, 'NOT_FOUND', '发布记录不存在');
    return c.json({
      data: {
        id: row.id,
        generation: row.generation,
        createdAt: row.created_at,
        state: row.state,
        error: row.error,
        revoked: !!row.revoked,
        theme: row.theme ? JSON.parse(row.theme) : null,
        deployments: db
          .prepare(
            'SELECT id,target,state,url,error FROM deployments WHERE release_id=? ORDER BY target',
          )
          .all(row.id),
        cleanup: db
          .prepare(
            'SELECT id,target,state,error FROM cleanup_jobs WHERE release_id=? ORDER BY target',
          )
          .all(row.id),
      },
    });
  });
  app.post('/api/admin/releases/:id/rollback', async (c) => {
    const input = PublicationReasonInputSchema
        .parse(c.req.raw.body ? await c.req.json() : {}),
      a = requestActor(db, c.get('session')),
      configured = targets();
    return c.json(
      {
        data: db.transaction(() => {
          authorize(db, a, 'content.override');
          const r = db
            .prepare('SELECT bundle FROM releases WHERE id=?')
            .get(c.req.param('id')) as any;
          if (!r) fail(404, 'NOT_FOUND', '发布记录不存在');
          const selections = JSON.parse(r.bundle).contents.map((x: any) => ({
            id: x.id,
            revision: x.revision,
          }));
          const grant = createPublicationGrant(
            db,
            a,
            selections,
            configured,
            input.reason,
          );
          const result = rollback(db, c.req.param('id'), configured);
          db.prepare('INSERT INTO release_review_links VALUES(?,?)').run(
            result.releaseId,
            grant,
          );
          return result;
        })(),
      },
      202,
    );
  });
  app.post('/api/admin/releases/:id/retry', async (c) => {
    const input = PublicationReasonInputSchema
      .parse(c.req.raw.body ? await c.req.json() : {});
    const actor = requestActor(db, c.get('session'));
    const id = c.req.param('id');
    db.transaction(() => {
      const row = db
        .prepare('SELECT state,revoked,artifact_dir FROM releases WHERE id=?')
        .get(id) as
        | { state: string; revoked: number; artifact_dir: string | null }
        | undefined;
      if (!row) fail(404, 'NOT_FOUND', '发布不存在');
      if (row.revoked) fail(409, 'REVOKED_RELEASE', '此发布包含已撤回内容');
      if (
        db
          .prepare(
            "SELECT id FROM deployments WHERE release_id=? AND state IN ('unknown','uploading','verifying')",
          )
          .get(id)
      )
        fail(409, 'DEPLOYMENT_UNKNOWN', '发布结果仍在核对，不能重复上传');
      if (
        row.state === 'failed' ||
        (row.state === 'built' && !row.artifact_dir)
      ) {
        db.prepare(
          "UPDATE releases SET state='queued',error=NULL WHERE id=?",
        ).run(id);
        db.prepare(
          "UPDATE jobs SET state='queued',attempts=0,next_attempt=0,error=NULL WHERE release_id=?",
        ).run(id);
      }
      db.prepare(
        "UPDATE deployments SET state='queued',error=NULL WHERE release_id=? AND state IN ('failed','blocked') AND generation=(SELECT max(generation) FROM deployments d2 WHERE d2.target=deployments.target)",
      ).run(id);
      const release = db
        .prepare('SELECT bundle,targets FROM releases WHERE id=?')
        .get(id) as any;
      const grant = createPublicationGrant(
        db,
        actor,
        JSON.parse(release.bundle).contents.map((x: any) => ({
          id: x.id,
          revision: x.revision,
        })),
        targets(JSON.parse(release.targets)),
        input.reason,
      );
      db.prepare('INSERT OR REPLACE INTO release_review_links VALUES(?,?)').run(
        id,
        grant,
      );
      audit(db, 'release.retry', id);
    })();
    return c.json({ data: { queued: true } }, 202);
  });
  app.get('/api/admin/comments', (c) => {
    const status = c.req.query('status');
    if (status && !['pending', 'approved', 'hidden'].includes(status))
      fail(400, 'INVALID_STATUS', '审核状态无效');
    const rows = status
      ? db
          .prepare(
            'SELECT * FROM comments WHERE status=? ORDER BY created_at DESC LIMIT 500',
          )
          .all(status)
      : db
          .prepare('SELECT * FROM comments ORDER BY created_at DESC LIMIT 500')
          .all();
    return c.json({
      data: (rows as any[]).map((r) => ({
        id: r.id,
        subjectId: r.subject_id,
        parentId: r.parent_id,
        name: r.name,
        email: r.email,
        website: r.website,
        body: r.body,
        status: r.status,
        isAdmin: !!r.is_admin,
        createdAt: r.created_at,
        moderationReason:
          (
            db
              .prepare(
                'SELECT reason FROM comment_preferences WHERE comment_id=?',
              )
              .get(r.id) as any
          )?.reason || '',
        subjectTitle: revisionOf(
          db,
          r.subject_id,
          rowOf(db, r.subject_id).revision,
        ).title,
      })),
    });
  });
  app.patch('/api/admin/comments/:id', async (c) => {
    const { status } = CommentModerationInputSchema
      .parse(await c.req.json());
    return c.json({ data: moderate(db, c.req.param('id'), status, targets()) });
  });
  app.post('/api/admin/comments/:id/reply', async (c) =>
    c.json(
      {
        data: replyToComment(
          db,
          c.req.param('id'),
          c.get('session').username,
          await c.req.json(),
        ),
      },
      201,
    ),
  );
  app.get('/api/admin/export', (c) => {
    c.header(
      'Content-Disposition',
      'attachment; filename="sedgeblog-export.json"',
    );
    return c.json(exportData(db));
  });
  app.post('/api/admin/backups', async (c) => {
    const session = c.get('session') as Session;
    const owns = () => {
      authorize(db, requestActor(db, session), 'backup.manage');
      return true;
    };
    return c.json(
      { data: await createFullBackup(db, undefined, { owns }) },
      201,
    );
  });
  app.get('/api/admin/backups', (c) =>
    c.json({
      data: (
        db
          .prepare(
            'SELECT id,path,created_at as createdAt,size FROM backups ORDER BY created_at DESC',
          )
          .all() as any[]
      ).map(({ path, ...row }) => ({
        ...row,
        format: path.endsWith('.tar.gz') ? 'tar.gz' : 'sqlite',
      })),
    }),
  );
  app.get('/api/admin/backups/:id', async (c) => {
    const row = db
      .prepare('SELECT path FROM backups WHERE id=?')
      .get(c.req.param('id')) as { path: string } | undefined;
    if (!row) fail(404, 'NOT_FOUND', '备份不存在');
    let size: number;
    try {
      size = (await stat(row.path)).size;
    } catch {
      fail(404, 'BACKUP_MISSING', '备份文件已不可用，请重新创建备份');
    }
    authorize(db, requestActor(db, c.get('session')), 'backup.manage');
    requireStepUp(db, c.get('session'));
    c.header(
      'Content-Disposition',
      `attachment; filename="${c.req.param('id')}.${row.path.endsWith('.tar.gz') ? 'tar.gz' : 'sqlite'}"`,
    );
    c.header(
      'Content-Type',
      row.path.endsWith('.tar.gz')
        ? 'application/gzip'
        : 'application/vnd.sqlite3',
    );
    c.header('Content-Length', String(size));
    return new Response(
      Readable.toWeb(createReadStream(row.path)) as ReadableStream,
      { headers: c.res.headers },
    );
  });
  app.post('/api/public/visitor', (c) => {
    rateLimit(db, 'visitor:' + hash(ip(c)), 60, 600);
    return c.json({ data: { token: newVisitor(db) } }, 201);
  });
  app.get('/api/public/subjects/:id', (c) => {
    const id = c.req.param('id'),
      content = publicSubject(db, id);
    let liked = false,
      likeSequence = 0;
    if (c.req.header('x-visitor-token')) {
      const actor = getActor(db, c.req.header('x-visitor-token'));
      const reaction = db
        .prepare(
          'SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?',
        )
        .get(id, actor) as { liked: number; sequence: number } | undefined;
      liked = !!reaction?.liked;
      likeSequence = reaction?.sequence || 0;
    }
    return c.json({
      data: {
        snapshot: snapshot(db, id),
        commentEnabled: content.commentEnabled,
        liked,
        likeSequence,
      },
    });
  });
  app.get('/api/public/subjects/:id/comments', (c) => {
    const id = c.req.param('id');
    publicSubject(db, id);
    const all = snapshot(db, id).comments;
    const cursor = c.req.query('cursor');
    const start = cursor ? all.findIndex((x) => x.id === cursor) + 1 : 0;
    const comments = all.slice(start, start + 50);
    return c.json({
      data: {
        comments,
        nextCursor: start + 50 < all.length ? comments.at(-1)?.id : null,
      },
    });
  });
  app.post('/api/public/subjects/:id/comments', async (c) => {
    rateLimit(db, 'comment-ip:' + hash(ip(c)), 120, 600);
    const result = addComment(
      db,
      c.req.param('id'),
      getActor(db, c.req.header('x-visitor-token')),
      await c.req.json(),
    );
    return c.json({ data: result.data }, result.repeated ? 200 : 201);
  });
  app.get('/api/public/operations/:id', (c) => {
    const actor = getActor(db, c.req.header('x-visitor-token'));
    const row = db
      .prepare('SELECT result FROM operations WHERE actor=? AND operation_id=?')
      .get(actor, c.req.param('id')) as { result: string } | undefined;
    if (!row)
      fail(404, 'OPERATION_NOT_FOUND', '尚未找到这次提交，请使用原内容重试');
    const data = JSON.parse(row.result);
    if (data.commentId) {
      const comment = db
        .prepare('SELECT status FROM comments WHERE id=?')
        .get(data.commentId) as { status: string } | undefined;
      if (comment) data.status = comment.status;
    }
    return c.json({ data });
  });
  app.put('/api/public/subjects/:id/like', async (c) =>
    c.json({
      data: like(
        db,
        c.req.param('id'),
        getActor(db, c.req.header('x-visitor-token')),
        await c.req.json(),
      ),
    }),
  );
  app.post('/api/public/subjects/:id/view', (c) => {
    const id = c.req.param('id');
    publicSubject(db, id);
    const actor = getActor(db, c.req.header('x-visitor-token'));
    db.transaction(() => {
      const changed = db
        .prepare('INSERT OR IGNORE INTO views VALUES(?,?,?)')
        .run(id, actor, now().slice(0, 10)).changes;
      if (changed)
        db.prepare('INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)').run(
          Date.now(),
        );
    })();
    return c.json({ data: { views: snapshot(db, id).views } });
  });
  app.get('/admin', (c) => c.redirect('/admin/'));
  const adminRoot = resolve(process.env.SEDGE_ADMIN_DIR || 'apps/admin/dist');
  app.use('/admin/*', async (c, next) => {
    c.header('X-Frame-Options', 'DENY');
    c.header('Referrer-Policy', 'no-referrer');
    c.header('Cache-Control', 'no-store');
    c.header(
      'Content-Security-Policy',
      "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; media-src 'self' https:; style-src 'self' 'unsafe-inline'; img-src 'self' https: data:; connect-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'self'",
    );
    await next();
  });
  app.use(
    '/admin/*',
    serveStatic({
      root: adminRoot,
      rewriteRequestPath: (p) => p.replace(/^\/admin/, ''),
    }),
  );
  app.get('/admin/*', async (c) => {
    try {
      return c.html(await readFile(resolve(adminRoot, 'index.html'), 'utf8'));
    } catch {
      return c.text('请先构建管理界面：npm run build -w @sedge/admin', 503);
    }
  });
  app.notFound((c) =>
    c.json({ error: { code: 'NOT_FOUND', message: '页面不存在' } }, 404),
  );
  return app;
}

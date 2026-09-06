import { requestActor, resolveActor, authorize } from './authorization.ts';
import { createPublicationGrant } from './reviews.ts';
import type { Hono } from 'hono';
import { z } from 'zod';
import { ThemeDigestSchema } from '@sedge/contracts';
import type { Db } from './db.ts';
import { fail } from './errors.ts';
import { deploymentTargets } from './config.ts';
import {
  getThemeState,
  selectTheme,
  saveThemeConfig,
  installTheme,
  copyThemeConfig,
  disableTheme,
  restoreTheme,
  themeScreenshot,
} from './themes.ts';
import {
  createThemePreview,
  getThemePreview,
  previewAccess,
  publishThemePreview,
} from './theme-previews.ts';

type AdminApp = Hono<any>;
const revision = z.number().int().nonnegative();
export function registerThemeRoutes(app: AdminApp, db: Db) {
  const guard = (c: any) => {
    const actor = requestActor(db, c.get('session'));
    authorize(db, actor, 'settings.manage');
    return actor;
  };
  app.get('/api/admin/themes', (c) =>
    c.json({ data: getThemeState(db, c.req.url) }),
  );
  app.post('/api/admin/themes/install', async (c) => {
    const form = await c.req.formData(),
      file = form.get('file');
    if (!(file instanceof File)) fail(400, 'FILE_REQUIRED', '请选择主题文件');
    if (form.get('trusted') !== 'true')
      fail(400, 'THEME_TRUST_REQUIRED', '安装前请确认你信任此主题的来源');
    if (!file.name.endsWith('.sedge-theme.zip'))
      fail(400, 'THEME_ARCHIVE_REQUIRED', '请选择 .sedge-theme.zip 主题包');
    return c.json(
      {
        data: await installTheme(
          db,
          new Uint8Array(await file.arrayBuffer()),
          c.get('session').username,
          guard(c),
        ),
      },
      201,
    );
  });
  app.put('/api/admin/themes/selection', async (c) => {
    const input = z
      .object({ packageDigest: ThemeDigestSchema, baseRevision: revision })
      .strict()
      .parse(await c.req.json());
    return c.json({
      data: selectTheme(db, input.packageDigest, input.baseRevision),
    });
  });
  app.put('/api/admin/themes/:digest/config', async (c) => {
    const input = z
      .object({ baseRevision: revision, options: z.unknown() })
      .strict()
      .parse(await c.req.json());
    return c.json({
      data: saveThemeConfig(
        db,
        c.req.param('digest'),
        input.baseRevision,
        input.options,
      ),
    });
  });
  app.post('/api/admin/themes/:digest/copy-config', async (c) => {
    const input = z
      .object({ fromDigest: ThemeDigestSchema, baseRevision: revision })
      .strict()
      .parse(await c.req.json());
    return c.json({
      data: copyThemeConfig(
        db,
        c.req.param('digest'),
        input.fromDigest,
        input.baseRevision,
      ),
    });
  });
  app.delete('/api/admin/themes/:digest', (c) =>
    c.json({ data: disableTheme(db, c.req.param('digest')) }),
  );
  app.post('/api/admin/themes/restore', async (c) => {
    const input = z
      .object({ releaseId: z.string().min(1).max(100), baseRevision: revision })
      .strict()
      .parse(await c.req.json());
    return c.json({
      data: restoreTheme(db, input.releaseId, input.baseRevision),
    });
  });
  app.get('/api/admin/themes/:digest/screenshot', (c) => {
    const { bytes, type } = themeScreenshot(db, c.req.param('digest'));
    c.header('Content-Type', type);
    c.header('X-Content-Type-Options', 'nosniff');
    return c.body(new Uint8Array(bytes));
  });
  app.post('/api/admin/theme-previews', async (c) => {
    const input = z
      .object({
        packageDigest: ThemeDigestSchema,
        configRevision: revision,
        selectionRevision: revision,
        selections: z
          .array(
            z
              .object({
                id: z.string().min(1).max(100),
                revision: z.number().int().positive(),
              })
              .strict(),
          )
          .max(500)
          .optional(),
      })
      .strict()
      .parse(await c.req.json());
    return c.json({ data: createThemePreview(db, input, c.req.url) }, 202);
  });
  app.get('/api/admin/theme-previews/:id', (c) =>
    c.json({ data: getThemePreview(db, c.req.param('id')) }),
  );
  app.post('/api/admin/theme-previews/:id/access', (c) =>
    c.json({ data: previewAccess(db, c.req.param('id'), c.req.url) }),
  );
  app.post('/api/admin/theme-previews/:id/publish', async (c) => {
    const input = z
      .object({
        targets: z.array(z.string().min(1).max(100)).max(20).optional(),
        reason: z.string().trim().max(2000).default(''),
      })
      .strict()
      .parse(await c.req.json());
    const configured = deploymentTargets(),
      targets = input.targets || configured;
    if (
      new Set(targets).size !== targets.length ||
      targets.some((target) => !configured.includes(target))
    )
      fail(400, 'TARGET_UNKNOWN', '发布目标未配置或重复');
    return c.json(
      {
        data: db.transaction(() => {
          const actor = requestActor(db, c.get('session'));
          authorize(db, actor, 'settings.manage');
          const preview = db
            .prepare(
              'SELECT bundle,published_release_id FROM theme_previews WHERE id=?',
            )
            .get(c.req.param('id')) as any;
          if (!preview) fail(404, 'NOT_FOUND', '预览不存在');
          if (preview.published_release_id)
            return publishThemePreview(db, c.req.param('id'), targets);
          const grant = createPublicationGrant(
            db,
            actor,
            JSON.parse(preview.bundle).contents.map((x: any) => ({
              id: x.id,
              revision: x.revision,
            })),
            targets,
            input.reason,
          );
          const result = publishThemePreview(db, c.req.param('id'), targets);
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
}

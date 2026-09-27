import test from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  rm,
  mkdir,
  writeFile,
  readFile,
  stat,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { openDb } from '../apps/server/src/db.ts';
import {
  saveContent,
  queueRelease,
  getContent,
  withdrawContent,
} from '../apps/server/src/content.ts';
import {
  getThemeState,
  selectTheme,
  saveThemeConfig,
  restoreTheme,
  disableTheme,
  themeRoot,
  copyThemeConfig,
} from '../apps/server/src/themes.ts';
import {
  createThemePreview,
  getThemePreview,
  runThemePreviewJob,
  publishThemePreview,
  previewAccess,
} from '../apps/server/src/theme-previews.ts';
import { createThemePreviewApp } from '../apps/server/src/theme-preview-server.ts';
import { createApp } from '../apps/server/src/app.ts';
import { newSession } from '../apps/server/src/auth.ts';
import {
  createFullBackup,
  restoreFullBackup,
} from '../apps/server/src/archive.ts';
import { readThemePackage } from '@sedge/theme-tools';
import type { ContentBundle } from '@sedge/contracts';
import { type BuiltArtifact, inventory, sha256 } from '@sedge/publisher';

async function fixture() {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-themes-'));
  const db = openDb(join(dir, 'blog.sqlite'));
  const previous = process.env.SEDGE_PREVIEW_ORIGIN;
  process.env.SEDGE_PREVIEW_ORIGIN = 'http://{id}.localhost:4329';
  const state = getThemeState(db);
  const post = saveContent(db, {
    title: '已公开文章',
    path: '/articles/public',
    body: '公开正文',
  });
  const published = queueRelease(db, [{ id: post.id, revision: 1 }], []);
  return {
    db,
    dir,
    state,
    post,
    published,
    async close() {
      db.close();
      if (previous === undefined) delete process.env.SEDGE_PREVIEW_ORIGIN;
      else process.env.SEDGE_PREVIEW_ORIGIN = previous;
      await rm(dir, { recursive: true, force: true });
    },
  };
}
// A bounded build double tests persistence/access-control branches; real Astro and runner builds have separate integration coverage.
async function branchBuild(
  bundle: ContentBundle,
  directory: string,
): Promise<BuiltArtifact> {
  await mkdir(directory, { recursive: true });
  await writeFile(
    join(directory, 'index.html'),
    `<h1>${bundle.contents.map((c) => c.title).join(',')}</h1>`,
  );
  await writeFile(join(directory, '404.html'), '<h1>未找到</h1>');
  const files = await inventory(directory);
  const manifest = {
    schemaVersion: 1 as const,
    releaseId: bundle.releaseId,
    generation: bundle.generation,
    bundleSha256: sha256(JSON.stringify(bundle)),
    files,
    sha256: sha256(JSON.stringify(files)),
  };
  await writeFile(directory + '.manifest.json', JSON.stringify(manifest));
  return { directory, manifest };
}
function previewInput(f: Awaited<ReturnType<typeof fixture>>) {
  const state = getThemeState(f.db),
    selected = state.themes.find(
      (t) => t.packageDigest === state.selectedDigest,
    )!;
  return {
    packageDigest: selected.packageDigest,
    configRevision: selected.config.revision,
    selectionRevision: state.selectionRevision,
  };
}

test('主题草稿与普通发布隔离，配置修订冻结且乐观锁拒绝覆盖', async () => {
  const f = await fixture();
  try {
    assert.deepEqual(f.state.themes.map((t) => t.manifest.id).sort(), [
      'sedge.column',
      'sedge.dream',
      'sedge.paper',
    ]);
    const column = f.state.themes.find(
      (t) => t.manifest.id === 'sedge.column',
    )!;
    selectTheme(f.db, column.packageDigest, f.state.selectionRevision);
    saveThemeConfig(f.db, column.packageDigest, 1, {
      ...column.config.options,
      accent: '#123456',
    });
    assert.throws(
      () =>
        saveThemeConfig(f.db, column.packageDigest, 1, column.config.options),
      /其他窗口/,
    );
    assert.throws(
      () => saveThemeConfig(f.db, column.packageDigest, 2, { unknown: true }),
      /未声明/,
    );
    assert.throws(
      () =>
        selectTheme(f.db, f.state.selectedDigest, f.state.selectionRevision),
      /其他窗口/,
    );
    const release = queueRelease(f.db, [], []);
    const bundle = JSON.parse(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(release.releaseId) as { bundle: string }
      ).bundle,
    ) as ContentBundle;
    assert.equal(bundle.schemaVersion, 2);
    assert.equal(bundle.theme?.id, 'sedge.paper');
    assert.equal(bundle.contents[0].path, '/articles/public');
    assert.equal(bundle.contents[0].id, f.post.id);
    assert.throws(() => disableTheme(f.db, column.packageDigest), /先选择/);
  } finally {
    await f.close();
  }
});

test('预览不选中私有稿，不排公开发布任务；过期配置不能发布', async () => {
  const f = await fixture();
  try {
    const draft = saveContent(f.db, {
      title: '私有草稿',
      path: '/private',
      body: 'PRIVATE',
    });
    const count = (
      f.db.prepare('SELECT count(*) n FROM jobs').get() as { n: number }
    ).n;
    const preview = createThemePreview(f.db, previewInput(f));
    assert.equal(preview.contentCount, 1);
    assert.equal(getContent(f.db, draft.id).publishedRevision, null);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM jobs').get() as { n: number }).n,
      count,
    );
    await runThemePreviewJob(f.db, { build: branchBuild });
    assert.equal(getThemePreview(f.db, preview.id).state, 'ready');
    const selected = getThemeState(f.db).themes.find(
      (t) => t.packageDigest === preview.theme.packageDigest,
    )!;
    saveThemeConfig(f.db, selected.packageDigest, selected.config.revision, {
      ...selected.config.options,
      accent: '#245678',
    });
    assert.equal(getThemePreview(f.db, preview.id).stale, true);
    assert.throws(() => publishThemePreview(f.db, preview.id, []), /重新预览/);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM jobs').get() as { n: number }).n,
      count,
    );
  } finally {
    await f.close();
  }
});

test('整站预览发布幂等，准确冻结配置，恢复主题草稿不复活文章', async () => {
  const f = await fixture();
  try {
    const column = f.state.themes.find(
      (t) => t.manifest.id === 'sedge.column',
    )!;
    selectTheme(f.db, column.packageDigest, f.state.selectionRevision);
    const preview = createThemePreview(f.db, previewInput(f));
    await runThemePreviewJob(f.db, { build: branchBuild });
    const first = publishThemePreview(f.db, preview.id, []),
      again = publishThemePreview(f.db, preview.id, []);
    assert.deepEqual(first, again);
    const bundleText = (
      f.db
        .prepare('SELECT bundle FROM releases WHERE id=?')
        .get(first.releaseId) as { bundle: string }
    ).bundle;
    const frozen = JSON.parse(bundleText) as ContentBundle;
    assert.equal(frozen.preview, undefined);
    assert.equal(frozen.theme?.id, 'sedge.column');
    assert.deepEqual(frozen.theme?.options, preview.theme.options);
    const current = getThemeState(f.db);
    restoreTheme(f.db, f.published.releaseId, current.selectionRevision);
    assert.equal(
      getThemeState(f.db).themes.find(
        (t) => t.packageDigest === getThemeState(f.db).selectedDigest,
      )?.manifest.id,
      'sedge.paper',
    );
    // Restoring the draft does not alter ordinary publishing until preview/publish is explicitly requested.
    const next = queueRelease(f.db, [], []);
    assert.equal(
      JSON.parse(
        (
          f.db
            .prepare('SELECT bundle FROM releases WHERE id=?')
            .get(next.releaseId) as { bundle: string }
        ).bundle,
      ).theme.id,
      'sedge.column',
    );
    withdrawContent(f.db, f.post.id, []);
    restoreTheme(f.db, first.releaseId, getThemeState(f.db).selectionRevision);
    const emptyPreview = createThemePreview(f.db, previewInput(f));
    assert.equal(emptyPreview.contentCount, 0);
    assert.equal(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(first.releaseId) as { bundle: string }
      ).bundle,
      bundleText,
    );
  } finally {
    await f.close();
  }
});

test('预览入口一次性、会话按主机隔离、匿名/过期/撤回均不可读，也不接收写操作', async () => {
  const f = await fixture();
  try {
    const draft = saveContent(f.db, {
      title: '私有预览标题',
      path: '/private-draft',
      body: 'PRIVATE',
    });
    const preview = createThemePreview(f.db, {
      ...previewInput(f),
      selections: [{ id: draft.id, revision: 1 }],
    });
    await runThemePreviewJob(f.db, { build: branchBuild });
    assert.equal(getContent(f.db, draft.id).publishedRevision, null);
    const app = createThemePreviewApp(f.db),
      access = previewAccess(f.db, preview.id);
    const origin = new URL(access.url).origin;
    assert.equal((await app.request(origin)).status, 401);
    const entry = await app.request(access.url);
    assert.equal(entry.status, 303);
    assert.equal((await app.request(access.url)).status, 401);
    const cookie = entry.headers.get('set-cookie')!.split(';')[0];
    assert.match(entry.headers.get('set-cookie')!, /HttpOnly/i);
    const artifactDirectory = (
      f.db
        .prepare('SELECT artifact_dir FROM theme_previews WHERE id=?')
        .get(preview.id) as { artifact_dir: string }
    ).artifact_dir;
    await mkdir(join(artifactDirectory, '_media/v1/pdf'), { recursive: true });
    await writeFile(
      join(artifactDirectory, '_media/v1/video.mp4'),
      Buffer.from('0123456789'),
    );
    await writeFile(
      join(artifactDirectory, '_media/v1/pdf/document.pdf'),
      Buffer.from('%PDF-1.7'),
    );
    const mediaUrl = origin + '/_media/v1/video.mp4';
    assert.equal((await app.request(mediaUrl)).status, 401);
    const partial = await app.request(mediaUrl, {
      headers: { cookie, Range: 'bytes=2-5' },
    });
    assert.equal(partial.status, 206);
    assert.equal(partial.headers.get('Content-Type'), 'video/mp4');
    assert.equal(partial.headers.get('Content-Range'), 'bytes 2-5/10');
    assert.equal(partial.headers.get('Content-Length'), '4');
    assert.equal(await partial.text(), '2345');
    assert.match(partial.headers.get('Cache-Control')!, /no-store/);
    const suffix = await app.request(mediaUrl, {
      headers: { cookie, Range: 'bytes=-3' },
    });
    assert.equal(await suffix.text(), '789');
    for (const range of [
      'bytes=100-',
      'bytes=4-2',
      'bytes=0-1,3-4',
      'bytes=-0',
    ]) {
      const invalid = await app.request(mediaUrl, {
        headers: { cookie, Range: range },
      });
      assert.equal(invalid.status, 416);
      assert.equal(invalid.headers.get('Content-Range'), 'bytes */10');
    }
    const head = await app.request(mediaUrl, {
      method: 'HEAD',
      headers: { cookie },
    });
    assert.equal(head.headers.get('Content-Length'), '10');
    assert.equal(await head.text(), '');
    const pdf = await app.request(origin + '/_media/v1/pdf/document.pdf', {
      headers: { cookie },
    });
    assert.equal(pdf.headers.get('Content-Type'), 'application/pdf');
    assert.match(pdf.headers.get('Content-Disposition')!, /^attachment;/);
    assert.match(pdf.headers.get('Content-Security-Policy')!, /sandbox/);
    await pdf.arrayBuffer();
    const page = await app.request(origin, { headers: { cookie } });
    assert.match(await page.text(), /私有预览标题/);
    assert.match(
      page.headers.get('Content-Security-Policy')!,
      /form-action 'none'/,
    );
    // Search handles submit in JavaScript; sandbox must let that event run while
    // actual form navigation remains forbidden by form-action and GET-only serving.
    assert.match(
      page.headers.get('Content-Security-Policy')!,
      /sandbox [^;]*allow-forms/,
    );
    assert.match(
      page.headers.get('Content-Security-Policy')!,
      /font-src 'self' data:/,
    );
    assert.ok(
      page.headers
        .get('Content-Security-Policy')!
        .includes(`worker-src ${origin}/pagefind/pagefind-worker.js;`),
    );
    assert.equal(
      (
        await app.request(`${origin}/pagefind/pagefind-worker.js`, {
          headers: { cookie, 'Service-Worker': 'script' },
        })
      ).status,
      403,
    );
    assert.match(page.headers.get('Cache-Control')!, /no-store/);
    assert.equal(
      (
        await app.request('http://another.localhost:4329', {
          headers: { cookie },
        })
      ).status,
      401,
    );
    assert.equal(
      (
        await app.request(origin + '/api/admin/session', {
          headers: { cookie },
        })
      ).status,
      404,
    );
    assert.equal(
      (await app.request(origin, { method: 'POST', headers: { cookie } }))
        .status,
      405,
    );
    f.db.prepare('UPDATE contents SET withdrawn=1 WHERE id=?').run(draft.id);
    assert.equal(
      (await app.request(mediaUrl, { headers: { cookie, Range: 'bytes=0-2' } }))
        .status,
      401,
    );
    assert.equal(
      (await app.request(origin, { headers: { cookie } })).status,
      401,
    );
    assert.equal(getThemePreview(f.db, preview.id).stale, true);
  } finally {
    await f.close();
  }
});

test('预览故障持久保存，重新生成不改变公开站点，配置复制保留类型校验', async () => {
  const f = await fixture();
  try {
    const preview = createThemePreview(f.db, previewInput(f));
    await runThemePreviewJob(f.db, {
      build: async () => {
        throw new Error('test builder interruption');
      },
    });
    assert.equal(getThemePreview(f.db, preview.id).state, 'failed');
    assert.throws(() => publishThemePreview(f.db, preview.id, []), /等待预览/);
    const another = createThemePreview(f.db, previewInput(f));
    assert.notEqual(another.id, preview.id);
    const column = f.state.themes.find(
      (t) => t.manifest.id === 'sedge.column',
    )!;
    const copied = copyThemeConfig(
      f.db,
      column.packageDigest,
      f.state.selectedDigest,
      1,
    );
    assert.equal(copied.theme.config.revision, 2);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM releases').get() as { n: number })
        .n,
      1,
    );
  } finally {
    await f.close();
  }
});

test('主题管理沿用登录和CSRF，预览来源即使误配白名单也不能写核心', async () => {
  const f = await fixture(),
    oldOrigins = process.env.ALLOWED_ORIGINS;
  try {
    const origin = 'http://example.localhost:4329';
    process.env.ALLOWED_ORIGINS = origin + ',http://localhost:3000';
    const app = createApp(f.db);
    assert.equal(
      (await app.request('http://localhost:3000/api/admin/themes')).status,
      401,
    );
    f.db
      .prepare('INSERT OR IGNORE INTO admins VALUES(?,?)')
      .run('owner', 'synthetic-session-only');
    const session = newSession(f.db, 'owner'),
      cookie = `sedge_session=${session.token}`;
    const listing = await app.request(
      'http://localhost:3000/api/admin/themes',
      { headers: { cookie } },
    );
    assert.equal(listing.status, 200);
    const payload = {
      packageDigest: f.state.selectedDigest,
      baseRevision: f.state.selectionRevision,
    };
    const unauthorized = await app.request(
      'http://localhost:3000/api/admin/themes/selection',
      {
        method: 'PUT',
        headers: { cookie, 'content-type': 'application/json' },
        body: JSON.stringify(payload),
      },
    );
    assert.equal(unauthorized.status, 403);
    const fromPreview = await app.request(
      'http://localhost:3000/api/public/visitor',
      { method: 'POST', headers: { origin } },
    );
    assert.equal(fromPreview.status, 403);
  } finally {
    if (oldOrigins === undefined) delete process.env.ALLOWED_ORIGINS;
    else process.env.ALLOWED_ORIGINS = oldOrigins;
    await f.close();
  }
});

test('完整备份保留主题源码原件和配置，干净恢复不恢复预览会话', async () => {
  const f = await fixture();
  try {
    const preview = createThemePreview(f.db, previewInput(f));
    await runThemePreviewJob(f.db, { build: branchBuild });
    const app = createThemePreviewApp(f.db);
    await app.request(previewAccess(f.db, preview.id).url);
    const backup = await createFullBackup(f.db, f.dir);
    assert.equal(backup.themeCount, 3);
    const restoredPath = join(f.dir, 'restored');
    const restored = await restoreFullBackup(
      join(f.dir, 'backups', backup.id + '.tar.gz'),
      restoredPath,
    );
    assert.equal(restored.themeCount, 3);
    const dockerfile = await readFile(
      join(restoredPath, 'code/Dockerfile.theme-builder'),
      'utf8',
    );
    for (const line of dockerfile.split('\n')) {
      if (!line.startsWith('COPY ') || line.includes('--from=')) continue;
      for (const source of line.trim().split(/\s+/).slice(1, -1))
        await stat(join(restoredPath, 'code', source));
    }
    const db = openDb(join(restoredPath, 'blog.sqlite'));
    try {
      assert.equal(
        (
          db.prepare('SELECT count(*) n FROM theme_preview_sessions').get() as {
            n: number;
          }
        ).n,
        0,
      );
      assert.equal(
        (
          db
            .prepare('SELECT state FROM theme_previews WHERE id=?')
            .get(preview.id) as { state: string }
        ).state,
        'expired',
      );
      const state = getThemeState(db);
      assert.equal(state.selectedDigest, f.state.selectedDigest);
      for (const theme of state.themes) {
        const pkg = readThemePackage(theme.packageDigest, themeRoot(db));
        assert.equal(pkg.packageDigest, theme.packageDigest);
        assert.ok(
          (
            await readFile(
              join(themeRoot(db), `${theme.packageDigest}.sedge-theme.zip`),
            )
          ).length > 0,
        );
      }
    } finally {
      db.close();
    }
  } finally {
    await f.close();
  }
});

test('完整备份的构建源码来自已知代码根，不依赖进程工作目录', async () => {
  const f = await fixture(),
    previous = process.cwd(),
    isolated = await mkdtemp(join(tmpdir(), 'sedge-code-root-'));
  try {
    createThemePreview(f.db, previewInput(f));
    await runThemePreviewJob(f.db, { build: branchBuild });
    process.chdir(isolated);
    const backup = await createFullBackup(f.db, f.dir);
    const restoredPath = join(f.dir, 'restored-code-root');
    const restored = await restoreFullBackup(
      join(f.dir, 'backups', backup.id + '.tar.gz'),
      restoredPath,
    );
    assert.equal(restored.themeCount, 3);
    const manifest = JSON.parse(
      await readFile(join(restoredPath, 'manifest.json'), 'utf8'),
    ) as { files: { path: string }[] };
    for (const source of [
      'package.json',
      'package-lock.json',
      'Dockerfile.theme-builder',
      'tools/theme-runner.ts',
    ])
      assert.ok(
        manifest.files.some((file) => file.path === 'code/' + source),
        source,
      );
    await stat(
      join(restoredPath, 'code', 'packages', 'contracts', 'package.json'),
    );
  } finally {
    process.chdir(previous);
    await rm(isolated, { recursive: true, force: true });
    await f.close();
  }
});

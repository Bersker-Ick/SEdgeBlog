import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { openDb, now, type Db } from '../apps/server/src/db.ts';
import { AppError } from '../apps/server/src/errors.ts';
import {
  saveContent,
  getContent,
  queueRelease,
  withdrawContent,
} from '../apps/server/src/content.ts';
import { moderate } from '../apps/server/src/interactions.ts';
import {
  getThemeState,
  selectTheme,
  saveThemeConfig,
  restoreTheme,
} from '../apps/server/src/themes.ts';
import {
  createThemePreview,
  getThemePreview,
  runThemePreviewJob,
  publishThemePreview,
  previewAccess,
} from '../apps/server/src/theme-previews.ts';
import { createThemePreviewApp } from '../apps/server/src/theme-preview-server.ts';
import { runWorkerOnce, type WorkerHooks } from '../apps/server/src/worker.ts';
import { inventory, sha256, type BuiltArtifact } from '@sedge/publisher';
import type { ContentBundle } from '@sedge/contracts';

async function fixture() {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-theme-acceptance-'));
  const previous = {
    data: process.env.SEDGE_DATA_DIR,
    preview: process.env.SEDGE_PREVIEW_ORIGIN,
  };
  process.env.SEDGE_DATA_DIR = directory;
  process.env.SEDGE_PREVIEW_ORIGIN = 'http://{id}.localhost:4330';
  const db = openDb(join(directory, 'blog.sqlite'));
  return {
    db,
    directory,
    async close() {
      if (db.open) db.close();
      if (previous.data === undefined) delete process.env.SEDGE_DATA_DIR;
      else process.env.SEDGE_DATA_DIR = previous.data;
      if (previous.preview === undefined)
        delete process.env.SEDGE_PREVIEW_ORIGIN;
      else process.env.SEDGE_PREVIEW_ORIGIN = previous.preview;
      await rm(directory, { recursive: true, force: true });
    },
  };
}
const input = (title = '公开第一版', path = '/articles/theme-acceptance') => ({
  title,
  path,
  body: `正文：${title}`,
  kind: 'post',
  format: 'markdown',
});
const stored = (db: Db, releaseId: string): ContentBundle =>
  JSON.parse(
    (
      db.prepare('SELECT bundle FROM releases WHERE id=?').get(releaseId) as {
        bundle: string;
      }
    ).bundle,
  );
function previewInput(db: Db) {
  const state = getThemeState(db),
    selected = state.themes.find(
      (theme) => theme.packageDigest === state.selectedDigest,
    )!;
  return {
    packageDigest: selected.packageDigest,
    configRevision: selected.config.revision,
    selectionRevision: state.selectionRevision,
  };
}
function publishPost(db: Db) {
  const post = saveContent(db, input());
  return {
    post,
    release: queueRelease(db, [{ id: post.id, revision: 1 }], []),
  };
}
// This small builder exercises the persisted preview/worker lifecycle only.
// Actual Astro/theme/runner output is checked separately in theme-site and theme-tools tests.
async function lifecycleBuild(
  bundle: ContentBundle,
  directory: string,
): Promise<BuiltArtifact> {
  await mkdir(directory, { recursive: true });
  await writeFile(
    join(directory, 'index.html'),
    `<h1>${bundle.contents.map((content) => content.title).join('、')}</h1>`,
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
const hasCode = (code: string) => (error: unknown) =>
  error instanceof AppError && error.code === code;
async function readyPreview(
  db: Db,
  selections?: { id: string; revision: number }[],
) {
  const preview = createThemePreview(db, {
    ...previewInput(db),
    ...(selections ? { selections } : {}),
  });
  assert.equal(await runThemePreviewJob(db, { build: lifecycleBuild }), true);
  assert.equal(getThemePreview(db, preview.id).state, 'ready');
  return preview;
}
function addApprovedComment(db: Db, subjectId: string) {
  const id = randomUUID();
  db.prepare(
    "INSERT INTO comments(id,subject_id,parent_id,actor,name,email,website,body,status,created_at) VALUES(?,?,NULL,'synthetic','合成读者','reader@example.invalid','','之后隐藏的合成留言','approved',?)",
  ).run(id, subjectId, now());
  return id;
}

test('独立验收：首个内容发布及 NULL 快照迁移都不能带入仅保存的 Paper 外观草稿', async () => {
  const f = await fixture();
  try {
    const state = getThemeState(f.db),
      paper = state.themes.find(
        (theme) => theme.manifest.id === 'sedge.paper',
      )!;
    const initial = structuredClone(paper.config);
    saveThemeConfig(f.db, paper.packageDigest, paper.config.revision, {
      ...paper.config.options,
      accent: '#112233',
    });
    const { post, release } = publishPost(f.db);
    assert.equal(
      stored(f.db, release.releaseId).theme?.configRevision,
      initial.revision,
    );
    assert.deepEqual(
      stored(f.db, release.releaseId).theme?.options,
      initial.options,
    );
    // A database from an interrupted migration may already contain drafts but no publishing baseline.
    f.db
      .prepare('UPDATE theme_state SET published_snapshot=NULL WHERE id=1')
      .run();
    const next = queueRelease(f.db, [], []);
    assert.deepEqual(
      stored(f.db, next.releaseId).theme?.options,
      initial.options,
    );
    assert.equal(getContent(f.db, post.id).publishedRevision, 1);
    assert.equal(
      getThemeState(f.db).themes.find(
        (theme) => theme.packageDigest === paper.packageDigest,
      )!.config.options.accent,
      '#112233',
    );
  } finally {
    await f.close();
  }
});

test('独立验收：明确预览修订在继续写稿后保持冻结，发布不夹带更新私有草稿', async () => {
  const f = await fixture();
  try {
    const { post } = publishPost(f.db);
    saveContent(f.db, { ...input('明确预览第二版'), baseRevision: 1 }, post.id);
    const preview = await readyPreview(f.db, [{ id: post.id, revision: 2 }]);
    saveContent(f.db, { ...input('尚未选择第三版'), baseRevision: 2 }, post.id);
    assert.equal(getThemePreview(f.db, preview.id).stale, false);
    const published = publishThemePreview(f.db, preview.id, []);
    const content = stored(f.db, published.releaseId).contents.find(
      (content) => content.id === post.id,
    )!;
    assert.equal(content.revision, 2);
    assert.equal(content.title, '明确预览第二版');
    assert.equal(getContent(f.db, post.id).revision, 3);
    assert.equal(getContent(f.db, post.id).publishedRevision, 2);
    assert.deepEqual(publishThemePreview(f.db, preview.id, []), published);
  } finally {
    await f.close();
  }
});

test('独立验收：通用设置、历史跳转、内容选择改变分别使旧预览失效', async () => {
  const f = await fixture();
  try {
    const { post } = publishPost(f.db);
    const mutations = [
      () => {
        const settings = JSON.parse(
          (
            f.db.prepare('SELECT value FROM settings WHERE id=1').get() as {
              value: string;
            }
          ).value,
        );
        settings.title = '设置已改变';
        f.db
          .prepare('UPDATE settings SET value=? WHERE id=1')
          .run(JSON.stringify(settings));
      },
      () =>
        f.db
          .prepare('INSERT INTO redirects VALUES(?,?)')
          .run('/old-theme-article', post.content.path),
      () => {
        saveContent(f.db, { ...input('新选中修订'), baseRevision: 1 }, post.id);
        queueRelease(f.db, [{ id: post.id, revision: 2 }], []);
      },
    ];
    for (const mutate of mutations) {
      const preview = await readyPreview(f.db);
      mutate();
      const before = (
        f.db.prepare('SELECT count(*) n FROM releases').get() as { n: number }
      ).n;
      assert.equal(getThemePreview(f.db, preview.id).stale, true);
      assert.throws(
        () => publishThemePreview(f.db, preview.id, []),
        hasCode('THEME_PREVIEW_STALE'),
      );
      assert.equal(
        (f.db.prepare('SELECT count(*) n FROM releases').get() as { n: number })
          .n,
        before,
      );
    }
  } finally {
    await f.close();
  }
});

test('独立验收：留言在构建期间隐藏会终止预览，已打开的其他预览也立即失去访问', async () => {
  const f = await fixture();
  try {
    const { post } = publishPost(f.db),
      commentId = addApprovedComment(f.db, post.id);
    const openPreview = await readyPreview(f.db),
      app = createThemePreviewApp(f.db);
    const access = previewAccess(f.db, openPreview.id),
      origin = new URL(access.url).origin;
    const entry = await app.request(access.url),
      cookie = entry.headers.get('set-cookie')!.split(';')[0];
    assert.equal(
      (await app.request(origin, { headers: { cookie } })).status,
      200,
    );
    const inFlight = createThemePreview(f.db, previewInput(f.db));
    await runThemePreviewJob(f.db, {
      build: async (bundle, directory) => {
        assert.ok(
          bundle.contents[0].snapshot.comments.some(
            (comment) => comment.id === commentId,
          ),
        );
        moderate(f.db, commentId, 'hidden', []);
        return lifecycleBuild(bundle, directory);
      },
    });
    assert.equal(getThemePreview(f.db, inFlight.id).state, 'expired');
    assert.equal(
      (await app.request(origin, { headers: { cookie } })).status,
      401,
    );
    assert.throws(
      () => previewAccess(f.db, openPreview.id),
      hasCode('THEME_PREVIEW_STALE'),
    );
    assert.throws(
      () => publishThemePreview(f.db, openPreview.id, []),
      hasCode('THEME_PREVIEW_STALE'),
    );
  } finally {
    await f.close();
  }
});

test('独立验收：worker 从中断的 building 预览恢复，仍构建原始包与原始配置', async () => {
  const f = await fixture();
  try {
    publishPost(f.db);
    const seen: ContentBundle[] = [];
    const hooks: WorkerHooks = {
      build: async (bundle, directory) => {
        seen.push(bundle);
        return lifecycleBuild(bundle, directory);
      },
      deploy: async () => {
        throw Error('此验收不允许部署');
      },
      reconcile: async () => {
        throw Error('此验收不允许远端核对');
      },
    };
    // Consume the ordinary content build before testing preview scheduling.
    await runWorkerOnce(f.db, { hooks, targets: [], dataDir: f.directory });
    const preview = createThemePreview(f.db, previewInput(f.db));
    f.db
      .prepare("UPDATE theme_previews SET state='building' WHERE id=?")
      .run(preview.id);
    const state = getThemeState(f.db),
      column = state.themes.find(
        (theme) => theme.manifest.id === 'sedge.column',
      )!;
    selectTheme(f.db, column.packageDigest, state.selectionRevision);
    await runWorkerOnce(f.db, { hooks, targets: [], dataDir: f.directory });
    assert.equal(getThemePreview(f.db, preview.id).state, 'ready');
    assert.equal(getThemePreview(f.db, preview.id).stale, true);
    assert.deepEqual(seen.at(-1)?.theme, preview.theme);
    assert.equal(seen.at(-1)?.preview, true);
    assert.throws(
      () => publishThemePreview(f.db, preview.id, []),
      hasCode('THEME_PREVIEW_STALE'),
    );
  } finally {
    await f.close();
  }
});

test('独立验收：HTTPS 预览票据绑定主机，转发头不能跨预览复用会话', async () => {
  const f = await fixture();
  try {
    process.env.SEDGE_PREVIEW_ORIGIN = 'https://{id}.preview.example.test';
    publishPost(f.db);
    const one = await readyPreview(f.db),
      two = await readyPreview(f.db),
      app = createThemePreviewApp(f.db);
    const first = previewAccess(f.db, one.id),
      second = previewAccess(f.db, two.id);
    const wrongEntry = new URL(first.url);
    wrongEntry.hostname = new URL(second.url).hostname;
    assert.equal((await app.request(wrongEntry)).status, 401);
    const entry = await app.request(first.url),
      setCookie = entry.headers.get('set-cookie')!;
    assert.equal(entry.status, 303);
    assert.match(setCookie, /__Host-sedge_preview=/);
    assert.match(setCookie, /; Secure/);
    assert.match(setCookie, /; HttpOnly/);
    assert.doesNotMatch(setCookie, /; Domain=/i);
    const cookie = setCookie.split(';')[0],
      origin = new URL(first.url).origin;
    assert.equal(
      (await app.request(origin, { headers: { cookie } })).status,
      200,
    );
    const other = new URL(second.url).origin;
    assert.equal(
      (
        await app.request(other, {
          headers: {
            cookie,
            'X-Forwarded-Host': new URL(first.url).host,
            'X-Forwarded-Proto': 'https',
          },
        })
      ).status,
      401,
    );
    assert.equal((await app.request(first.url)).status, 401);
    for (const method of ['POST', 'PUT', 'DELETE'])
      assert.equal(
        (await app.request(origin, { method, headers: { cookie } })).status,
        405,
      );
  } finally {
    await f.close();
  }
});

test('独立验收：过期票据与过期会话不能读取预览或换取新会话', async () => {
  const f = await fixture();
  try {
    publishPost(f.db);
    const preview = await readyPreview(f.db),
      app = createThemePreviewApp(f.db);
    const expiredAccess = previewAccess(f.db, preview.id);
    f.db
      .prepare(
        "UPDATE theme_preview_tickets SET expires_at='2000-01-01T00:00:00.000Z'",
      )
      .run();
    assert.equal((await app.request(expiredAccess.url)).status, 401);
    assert.equal(
      (
        f.db.prepare('SELECT count(*) n FROM theme_preview_sessions').get() as {
          n: number;
        }
      ).n,
      0,
    );
    const access = previewAccess(f.db, preview.id),
      entry = await app.request(access.url),
      cookie = entry.headers.get('set-cookie')!.split(';')[0];
    f.db
      .prepare(
        "UPDATE theme_preview_sessions SET expires_at='2000-01-01T00:00:00.000Z'",
      )
      .run();
    assert.equal(
      (await app.request(new URL(access.url).origin, { headers: { cookie } }))
        .status,
      401,
    );
    f.db
      .prepare(
        "UPDATE theme_previews SET expires_at='2000-01-01T00:00:00.000Z' WHERE id=?",
      )
      .run(preview.id);
    assert.equal(getThemePreview(f.db, preview.id).state, 'expired');
    assert.throws(
      () => publishThemePreview(f.db, preview.id, []),
      hasCode('THEME_PREVIEW_EXPIRED'),
    );
  } finally {
    await f.close();
  }
});

test('独立验收：历史主题恢复仅改变外观草稿，采用当前内容和当前可见留言', async () => {
  const f = await fixture();
  try {
    const { post } = publishPost(f.db),
      commentId = addApprovedComment(f.db, post.id);
    const historical = queueRelease(f.db, [], []),
      historicalBytes = (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(historical.releaseId) as { bundle: string }
      ).bundle;
    const discarded = saveContent(
      f.db,
      input('之后撤回文章', '/articles/withdrawn'),
    );
    queueRelease(f.db, [{ id: discarded.id, revision: 1 }], []);
    moderate(f.db, commentId, 'hidden', []);
    withdrawContent(f.db, discarded.id, []);
    saveContent(f.db, { ...input('当前公开修订'), baseRevision: 1 }, post.id);
    queueRelease(f.db, [{ id: post.id, revision: 2 }], []);
    const before = getContent(f.db, post.id).publishedRevision;
    restoreTheme(
      f.db,
      historical.releaseId,
      getThemeState(f.db).selectionRevision,
    );
    assert.equal(getContent(f.db, post.id).publishedRevision, before);
    const preview = await readyPreview(f.db),
      bundle = JSON.parse(
        (
          f.db
            .prepare('SELECT bundle FROM theme_previews WHERE id=?')
            .get(preview.id) as { bundle: string }
        ).bundle,
      ) as ContentBundle;
    assert.deepEqual(
      bundle.contents.map((content) => content.id),
      [post.id],
    );
    assert.equal(bundle.contents[0].revision, 2);
    assert.equal(bundle.contents[0].snapshot.comments.length, 0);
    assert.equal(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(historical.releaseId) as { bundle: string }
      ).bundle,
      historicalBytes,
    );
  } finally {
    await f.close();
  }
});

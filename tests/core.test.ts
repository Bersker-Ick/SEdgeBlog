import { frozenTestArtifact } from './helpers/frozen-artifact.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm, readFile, writeFile, mkdir } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, dirname } from 'node:path';
import { randomUUID } from 'node:crypto';
import { openDb, now, type Db } from '../apps/server/src/db.ts';
import { passwordHash, newVisitor, hash } from '../apps/server/src/auth.ts';
import { createApp } from '../apps/server/src/app.ts';
import {
  saveContent,
  queueRelease,
  getContent,
  withdrawContent,
  rollback,
  snapshot,
} from '../apps/server/src/content.ts';
import { addComment, like, moderate } from '../apps/server/src/interactions.ts';
import { createBackup, exportData } from '../apps/server/src/backup.ts';
import {
  runWorkerOnce,
  acquireWorker,
  maintainExpiringRows,
  type WorkerHooks,
} from '../apps/server/src/worker.ts';
import { deploymentTargets } from '../apps/server/src/config.ts';
import type { DeploymentTarget } from '@sedge/publisher';
import { sha256 } from '@sedge/publisher';
const input = (title = '初稿', path = '/archives/test') => ({
  title,
  path,
  body: '未发布的秘密内容',
  format: 'markdown',
  kind: 'post',
});
function published(db: Db, path = '/archives/test') {
  const post = saveContent(db, input('公开文章', path));
  queueRelease(db, [{ id: post.id, revision: post.revision }], []);
  return post;
}
const comment = () => ({
  operationId: randomUUID(),
  name: '读者',
  email: 'reader@example.invalid',
  body: '第一条评论',
  website: '',
  parentId: null,
  honeypot: '',
});
async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-test-'));
  const db = openDb(join(root, 'blog.sqlite'));
  return {
    root,
    db,
    close: async () => {
      if (db.open) db.close();
      await rm(root, { recursive: true, force: true });
    },
  };
}

test('SQLite实际连接设置与不可变修订、乐观锁、路径保护', async () => {
  const f = await fixture();
  try {
    assert.equal(f.db.pragma('journal_mode', { simple: true }), 'wal');
    assert.equal(f.db.pragma('synchronous', { simple: true }), 2);
    const a = saveContent(f.db, input());
    const b = saveContent(f.db, { ...input('第二稿'), baseRevision: 1 }, a.id);
    assert.equal(b.revision, 2);
    assert.throws(
      () => saveContent(f.db, { ...input('冲突'), baseRevision: 1 }, a.id),
      /其他窗口/,
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM revisions').get() as any).n,
      2,
    );
    assert.throws(() => saveContent(f.db, input('重复')), /其他内容/);
    assert.throws(() => saveContent(f.db, input('穿越', '/a/../b')));
    assert.throws(() => saveContent(f.db, input('系统', '/admin/login')));
    assert.throws(() => saveContent(f.db, input('首页', '/')));
  } finally {
    await f.close();
  }
});

test('冻结只包含选定修订，草稿与私有评论邮箱不泄漏', async () => {
  const f = await fixture();
  try {
    const a = saveContent(f.db, input('文章A', '/archives/a')),
      b = saveContent(f.db, input('PRIVATE_TITLE', '/archives/b'));
    const r = queueRelease(f.db, [{ id: a.id, revision: 1 }], []);
    saveContent(
      f.db,
      { ...input('PRIVATE_NEW_TITLE', '/archives/a'), baseRevision: 1 },
      a.id,
    );
    const actor = hash(newVisitor(f.db));
    const receipt = addComment(f.db, a.id, actor, comment());
    const saved = (
      f.db
        .prepare('SELECT bundle FROM releases WHERE id=?')
        .get(r.releaseId) as any
    ).bundle;
    const bundle = JSON.parse(saved);
    assert.equal(bundle.contents.length, 1);
    assert.equal(bundle.contents[0].revision, 1);
    assert(!saved.includes('PRIVATE'));
    assert(!saved.includes('reader@example.invalid'));
    assert.equal(getContent(f.db, b.id).publishedRevision, null);
    assert.equal(snapshot(f.db, a.id).comments.length, 0);
    moderate(f.db, receipt.data.commentId, 'approved', []);
    assert.equal(JSON.parse(saved).contents[0].snapshot.comments.length, 0);
    const r2 = queueRelease(f.db, [], []);
    const public2 = (
      f.db
        .prepare('SELECT bundle FROM releases WHERE id=?')
        .get(r2.releaseId) as any
    ).bundle;
    assert(!public2.includes('reader@example.invalid'));
    assert.equal(JSON.parse(public2).contents[0].snapshot.comments.length, 1);
  } finally {
    await f.close();
  }
});

test('评论提交幂等、丢响应同ID重试、重启持久、主体隔离与冲突', async () => {
  const f = await fixture();
  try {
    const a = published(f.db),
      actor = hash(newVisitor(f.db)),
      req = comment();
    const first = addComment(f.db, a.id, actor, req);
    assert.equal(first.repeated, false);
    const second = addComment(f.db, a.id, actor, req);
    assert.equal(second.repeated, true);
    assert.equal(first.data.commentId, second.data.commentId);
    assert.throws(
      () => addComment(f.db, a.id, actor, { ...req, body: '改变正文' }),
      /内容已经改变/,
    );
    f.db.close();
    const reopened = openDb(join(f.root, 'blog.sqlite'));
    try {
      assert.equal(
        addComment(reopened, a.id, actor, req).data.commentId,
        first.data.commentId,
      );
      assert.equal(
        (reopened.prepare('SELECT count(*) n FROM comments').get() as any).n,
        1,
      );
      const other = hash(newVisitor(reopened));
      assert.equal(
        reopened
          .prepare('SELECT * FROM operations WHERE actor=? AND operation_id=?')
          .get(other, req.operationId),
        undefined,
      );
      assert.notEqual(
        addComment(reopened, a.id, other, req).data.commentId,
        first.data.commentId,
      );
    } finally {
      reopened.close();
    }
  } finally {
    await f.close();
  }
});

test('评论回复不能跨对象、关闭评论拒绝新提交、隐藏父评论不暴露私人内容', async () => {
  const f = await fixture();
  try {
    const a = published(f.db),
      b = published(f.db, '/ly'),
      actor = hash(newVisitor(f.db));
    const parent = addComment(f.db, a.id, actor, comment());
    moderate(f.db, parent.data.commentId, 'approved', []);
    assert.throws(
      () =>
        addComment(f.db, b.id, actor, {
          ...comment(),
          parentId: parent.data.commentId,
        }),
      /回复的评论不可用/,
    );
    const child = addComment(f.db, a.id, actor, {
      ...comment(),
      parentId: parent.data.commentId,
    });
    moderate(f.db, child.data.commentId, 'approved', []);
    moderate(f.db, parent.data.commentId, 'hidden', []);
    assert.equal(snapshot(f.db, a.id).comments[0].parentId, null);
    const updated = saveContent(
      f.db,
      { ...input('关闭'), commentEnabled: false, baseRevision: 1 },
      a.id,
    );
    queueRelease(f.db, [{ id: a.id, revision: updated.revision }], []);
    assert.throws(() => addComment(f.db, a.id, actor, comment()), /关闭新评论/);
  } finally {
    await f.close();
  }
});

test('点赞设置目标状态并防乱序，旧请求不重新累计', async () => {
  const f = await fixture();
  try {
    const a = published(f.db),
      actor = hash(newVisitor(f.db)),
      first = { operationId: randomUUID(), liked: true, sequence: 1 };
    assert.equal(like(f.db, a.id, actor, first).likes, 1);
    assert.equal(like(f.db, a.id, actor, first).likes, 1);
    assert.equal(
      like(f.db, a.id, actor, {
        operationId: randomUUID(),
        liked: false,
        sequence: 3,
      }).likes,
      0,
    );
    const late = like(f.db, a.id, actor, {
      operationId: randomUUID(),
      liked: true,
      sequence: 2,
    });
    assert.equal(late.liked, false);
    assert.equal(late.sequence, 3);
    assert.equal(snapshot(f.db, a.id).likes, 0);
  } finally {
    await f.close();
  }
});

test('撤回禁止历史包回滚并持久创建清理发布；回滚为新代次', async () => {
  const f = await fixture();
  try {
    const a = published(f.db);
    const r = queueRelease(f.db, [], []);
    const back = rollback(f.db, r.releaseId, []);
    assert(back.generation > r.generation);
    withdrawContent(f.db, a.id, []);
    assert.throws(() => rollback(f.db, r.releaseId, []), /撤回/);
    const latest = f.db
      .prepare('SELECT bundle FROM releases ORDER BY generation DESC LIMIT 1')
      .get() as any;
    assert.equal(JSON.parse(latest.bundle).contents.length, 0);
  } finally {
    await f.close();
  }
});

test('登录鉴权与CSRF、公共回执所有权、预览鉴权', async () => {
  const f = await fixture();
  try {
    f.db
      .prepare('INSERT INTO admins VALUES(?,?)')
      .run('owner', await passwordHash('test-password-long-2026'));
    const app = createApp(f.db);
    const req = (
      path: string,
      method = 'GET',
      body?: unknown,
      headers: Record<string, string> = {},
    ) =>
      app.request(path, {
        method,
        headers: {
          Origin: 'http://localhost:3000',
          ...(body ? { 'Content-Type': 'application/json' } : {}),
          ...headers,
        },
        ...(body ? { body: JSON.stringify(body) } : {}),
      });
    assert.equal((await req('/api/admin/contents')).status, 401);
    assert.equal(
      (
        await req('/api/admin/preview', 'POST', {
          format: 'markdown',
          body: '# secret',
        })
      ).status,
      401,
    );
    const login = await req('/api/auth/login', 'POST', {
      username: 'owner',
      password: 'test-password-long-2026',
    });
    assert.equal(login.status, 200);
    const cookie = login.headers.get('set-cookie')!.split(';')[0];
    assert(login.headers.get('set-cookie')!.includes('HttpOnly'));
    const session = (await login.json()).data;
    assert.equal(
      (await req('/api/admin/contents', 'POST', input(), { Cookie: cookie }))
        .status,
      403,
    );
    const saved = await req('/api/admin/contents', 'POST', input(), {
      Cookie: cookie,
      'X-CSRF-Token': session.csrfToken,
    });
    assert.equal(saved.status, 201);
    assert.equal(
      (
        await req(
          '/api/admin/settings',
          'PUT',
          {},
          {
            Cookie: cookie,
            'X-CSRF-Token': session.csrfToken,
            Origin: 'https://hostile.invalid',
          },
        )
      ).status,
      403,
    );
    assert.equal(
      (
        await req(
          '/api/auth/logout',
          'POST',
          {},
          { Cookie: cookie, 'X-CSRF-Token': session.csrfToken },
        )
      ).status,
      200,
    );
    assert.equal(
      (await req('/api/admin/session', 'GET', undefined, { Cookie: cookie }))
        .status,
      401,
    );
    const a = published(f.db, '/archives/another');
    const token1 = (await (await req('/api/public/visitor', 'POST', {})).json())
      .data.token;
    const token2 = (await (await req('/api/public/visitor', 'POST', {})).json())
      .data.token;
    const payload = comment();
    assert.equal(
      (
        await req(`/api/public/subjects/${a.id}/comments`, 'POST', payload, {
          'X-Visitor-Token': token1,
        })
      ).status,
      201,
    );
    assert.equal(
      (
        await req(
          '/api/public/operations/' + payload.operationId,
          'GET',
          undefined,
          { 'X-Visitor-Token': token2 },
        )
      ).status,
      404,
    );
    assert.equal(
      (
        await req(
          '/api/public/operations/' + payload.operationId,
          'GET',
          undefined,
          { 'X-Visitor-Token': token1 },
        )
      ).status,
      200,
    );
  } finally {
    await f.close();
  }
});

test('一致在线备份在WAL写入后可恢复，导出保留原稿不包含会话密钥', async () => {
  const f = await fixture();
  try {
    const a = published(f.db);
    addComment(f.db, a.id, hash(newVisitor(f.db)), comment());
    const b = await createBackup(f.db, f.root);
    const backup = join(f.root, 'backups', b.id + '.sqlite');
    const restored = openDb(backup);
    try {
      assert.equal(restored.pragma('integrity_check', { simple: true }), 'ok');
      assert.equal(
        (restored.prepare('SELECT count(*) n FROM comments').get() as any).n,
        1,
      );
      assert.equal(getContent(restored, a.id).content.body, '未发布的秘密内容');
    } finally {
      restored.close();
    }
    const exported = exportData(f.db);
    assert.equal(exported.contents.length, 1);
    assert(!JSON.stringify(exported).includes('password_hash'));
    assert(!JSON.stringify(exported).includes('token_hash'));
  } finally {
    await f.close();
  }
});

test('持久worker隔离未知平台；恢复不重发上传，另一个平台继续', async () => {
  const f = await fixture();
  try {
    const a = saveContent(f.db, input());
    const release = queueRelease(
      f.db,
      [{ id: a.id, revision: 1 }],
      ['cf', 'eo'],
    );
    const target = (id: string): DeploymentTarget => ({
      id,
      provider: 'cloudflare-pages',
      projectName: 'sedge-test',
      environment: 'preview',
      accountId: 'a'.repeat(32),
    });
    const targets = [target('cf'), target('eo')];
    const deployCalls: string[] = [];
    const hooks: WorkerHooks = {
      build: frozenTestArtifact,
      deploy: async (t) => {
        deployCalls.push(t.id);
        return {
          state: t.id === 'cf' ? 'unknown' : 'verifying',
          deploymentId: t.id === 'cf' ? null : 'eo-1',
          url: null,
        };
      },
      reconcile: async (t) =>
        t.id === 'cf'
          ? { state: 'unknown' }
          : {
              state: 'succeeded',
              deploymentId: 'eo-1',
              url: 'https://example.invalid',
            },
    };
    await runWorkerOnce(f.db, { targets, hooks, dataDir: f.root });
    await runWorkerOnce(f.db, { targets, hooks });
    await runWorkerOnce(f.db, { targets, hooks });
    assert.deepEqual(deployCalls, ['cf', 'eo']);
    await runWorkerOnce(f.db, { targets, hooks });
    assert.equal(
      (
        f.db
          .prepare("SELECT state FROM deployments WHERE target='eo'")
          .get() as any
      ).state,
      'succeeded',
    );
    assert.equal(
      (
        f.db
          .prepare("SELECT state FROM deployments WHERE target='cf'")
          .get() as any
      ).state,
      'unknown',
    );
    const later = queueRelease(f.db, [], ['cf']);
    await runWorkerOnce(f.db, { targets, hooks });
    await runWorkerOnce(f.db, { targets, hooks });
    assert.deepEqual(deployCalls, ['cf', 'eo']);
    f.db
      .prepare(
        "UPDATE deployments SET state='uploading' WHERE target='cf' AND release_id=?",
      )
      .run(release.releaseId);
    await runWorkerOnce(f.db, { targets, hooks });
    assert.deepEqual(deployCalls, ['cf', 'eo']);
    assert.equal(
      (
        f.db
          .prepare(
            "SELECT state FROM deployments WHERE release_id=? AND target='cf'",
          )
          .get(later.releaseId) as any
      ).state,
      'queued',
    );
    assert(acquireWorker(f.db, 'owner-a'));
    assert(!acquireWorker(f.db, 'owner-b'));
  } finally {
    await f.close();
  }
});

test('目标配置短暂缺失不能解除未知部署屏障', async () => {
  const f = await fixture();
  try {
    const a = saveContent(f.db, input());
    queueRelease(f.db, [{ id: a.id, revision: 1 }], ['cf']);
    const t: DeploymentTarget = {
      id: 'cf',
      provider: 'cloudflare-pages',
      projectName: 'test',
      environment: 'preview',
      accountId: 'a'.repeat(32),
    };
    let uploads = 0;
    const hooks: WorkerHooks = {
      build: frozenTestArtifact,
      deploy: async () => {
        uploads++;
        return { state: 'unknown', deploymentId: null, url: null };
      },
      reconcile: async () => ({ state: 'unknown' }),
    };
    await runWorkerOnce(f.db, { targets: [t], hooks, dataDir: f.root });
    await runWorkerOnce(f.db, { targets: [t], hooks });
    await runWorkerOnce(f.db, { targets: [], hooks });
    assert.equal(
      (f.db.prepare('SELECT state FROM deployments').get() as any).state,
      'unknown',
    );
    queueRelease(f.db, [], ['cf']);
    await runWorkerOnce(f.db, { targets: [t], hooks, dataDir: f.root });
    await runWorkerOnce(f.db, { targets: [t], hooks });
    assert.equal(uploads, 1);
  } finally {
    await f.close();
  }
});

test('撤回持久记录历史清理，清理发布成功后才删除旧副本', async () => {
  const f = await fixture();
  try {
    const a = saveContent(f.db, input());
    queueRelease(f.db, [{ id: a.id, revision: 1 }], ['cf']);
    const t: DeploymentTarget = {
      id: 'cf',
      provider: 'cloudflare-pages',
      projectName: 'test',
      environment: 'preview',
      accountId: 'a'.repeat(32),
    };
    const removed: string[] = [];
    const hooks: WorkerHooks = {
      build: async (b, d) => {
        const files = [
          'index.html',
          'archives/test/index.html',
          'pagefind/chunk.pf_fragment',
        ]
          .sort((a, b) => a.localeCompare(b, 'en'))
          .map((path) => ({ path, bytes: 1, sha256: sha256('x') }));
        const manifest = {
          schemaVersion: 1 as const,
          releaseId: b.releaseId,
          generation: b.generation,
          bundleSha256: sha256(JSON.stringify(b)),
          files,
          sha256: sha256(JSON.stringify(files)),
        };
        for (const file of files) {
          const path = join(d, file.path);
          await mkdir(dirname(path), { recursive: true });
          await writeFile(path, 'x');
        }
        await writeFile(d + '.manifest.json', JSON.stringify(manifest));
        return { directory: d, manifest };
      },
      deploy: async (_t, _d, r) => ({
        state: 'verifying',
        deploymentId: r,
        url: null,
      }),
      reconcile: async (_t, id) => ({
        state: 'succeeded',
        deploymentId: id || undefined,
        url: 'https://example.invalid',
      }),
      remove: async (_t, id, _releaseId, verification) => {
        assert.equal(verification?.url, 'https://example.invalid');
        assert.deepEqual(
          new Set(verification?.paths),
          new Set([
            '/index.html',
            '/',
            '/archives/test/index.html',
            '/archives/test/',
            '/archives/test',
            '/pagefind/chunk.pf_fragment',
          ]),
        );
        removed.push(id);
        return { state: 'deleted' };
      },
    };
    await runWorkerOnce(f.db, { targets: [t], hooks, dataDir: f.root });
    await runWorkerOnce(f.db, { targets: [t], hooks });
    await runWorkerOnce(f.db, { targets: [t], hooks });
    withdrawContent(f.db, a.id, ['cf']);
    assert.equal(
      (f.db.prepare('SELECT state FROM cleanup_jobs').get() as any).state,
      'waiting',
    );
    assert.equal(removed.length, 0);
    await runWorkerOnce(f.db, { targets: [t], hooks, dataDir: f.root });
    assert.equal(removed.length, 0);
    await runWorkerOnce(f.db, { targets: [t], hooks });
    await runWorkerOnce(f.db, { targets: [t], hooks });
    assert.equal(removed.length, 1);
    assert.equal(
      (f.db.prepare('SELECT state FROM cleanup_jobs').get() as any).state,
      'deleted',
    );
    const old = f.db
      .prepare(
        'SELECT r.artifact_dir FROM cleanup_jobs c JOIN releases r ON r.id=c.release_id',
      )
      .get() as { artifact_dir: string };
    const source = await readFile(old.artifact_dir + '.manifest.json', 'utf8');
    await rm(old.artifact_dir + '.manifest.json');
    f.db.prepare("UPDATE cleanup_jobs SET state='waiting'").run();
    await runWorkerOnce(f.db, { targets: [t], hooks });
    assert.equal(
      (f.db.prepare('SELECT state FROM cleanup_jobs').get() as any).state,
      'unknown',
    );
    assert.equal(removed.length, 1);
    await writeFile(
      old.artifact_dir + '.manifest.json',
      JSON.stringify({ ...JSON.parse(source), releaseId: 'wrong-release' }),
    );
    await runWorkerOnce(f.db, { targets: [t], hooks });
    assert.equal(
      (f.db.prepare('SELECT state FROM cleanup_jobs').get() as any).state,
      'unknown',
    );
    assert.equal(removed.length, 1);
    await writeFile(old.artifact_dir + '.manifest.json', source);
    await runWorkerOnce(f.db, { targets: [t], hooks });
    assert.equal(
      (f.db.prepare('SELECT state FROM cleanup_jobs').get() as any).state,
      'deleted',
    );
    assert.equal(removed.length, 2);
  } finally {
    await f.close();
  }
});

test('完整备份校验并恢复原稿、图片和数据库，拒绝覆盖目标', async () => {
  const f = await fixture();
  try {
    const { createFullBackup, restoreFullBackup } =
      await import('../apps/server/src/archive.ts');
    const a = published(f.db);
    const bytes = Buffer.from('owned-original-image');
    const id = randomUUID();
    f.db
      .prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)')
      .run(
        id,
        'sorkai/test-own.png',
        'https://example.invalid/test.png',
        'https://example.invalid/test.png',
        'image.png',
        'image/png',
        bytes.length,
        hash(bytes.toString()),
        now(),
      );
    const full = await createFullBackup(f.db, f.root, {
      getMedia: async () => bytes,
    });
    const path = join(f.root, 'backups', full.id + '.tar.gz');
    const destination = join(f.root, 'recovery');
    const restored = await restoreFullBackup(path, destination);
    assert.equal(restored.mediaCount, 1);
    assert.deepEqual(await readFile(join(destination, 'media', id)), bytes);
    const db = openDb(join(destination, 'blog.sqlite'));
    try {
      assert.equal(getContent(db, a.id).content.title, '公开文章');
      assert.equal(db.pragma('integrity_check', { simple: true }), 'ok');
    } finally {
      db.close();
    }
    await assert.rejects(
      () => restoreFullBackup(path, destination),
      /already exists/,
    );
    await assert.rejects(
      () =>
        createFullBackup(f.db, f.root, {
          getMedia: async () => Buffer.from('tampered'),
        }),
      /不一致/,
    );
  } finally {
    await f.close();
  }
});

test('admin CSP permits bounded WASM file hashing and HTTPS media without JavaScript eval', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-csp-'));
  const db = openDb(join(dir, 'blog.sqlite'));
  try {
    const response = await createApp(db).request('/admin/');
    assert.equal(response.headers.get('referrer-policy'), 'no-referrer');
    const csp = response.headers.get('content-security-policy') || '';
    assert.match(csp, /script-src 'self' 'wasm-unsafe-eval'/);
    assert.doesNotMatch(csp, /(?:^|\s)'unsafe-eval'(?:;|\s|$)/);
    assert.match(csp, /media-src 'self' https:/);
  } finally {
    db.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test('数据库备份摘要按流式计算并与副本文件一致', async () => {
  const f = await fixture();
  try {
    published(f.db);
    const backup = await createBackup(f.db, f.root);
    const record = f.db
      .prepare('SELECT path,size FROM backups WHERE id=?')
      .get(backup.id) as { path: string; size: number };
    const sidecar = JSON.parse(
      await readFile(record.path + '.json', 'utf8'),
    ) as { id: string; size: number; sha256: string };
    assert.equal(sidecar.id, backup.id);
    assert.equal(sidecar.size, record.size);
    assert.equal(sidecar.sha256, sha256(await readFile(record.path)));
    assert.equal(sidecar.sha256.length, 64);
  } finally {
    await f.close();
  }
});
test('发布目标配置读取一次并按文件变化重载，读取失败保留上一次有效配置', async () => {
  const file = join(
      await mkdtemp(join(tmpdir(), 'sedge-targets-')),
      'targets.json',
    ),
    previous = process.env.SEDGE_TARGETS_FILE;
  try {
    process.env.SEDGE_TARGETS_FILE = file;
    await writeFile(file, JSON.stringify([{ id: 'alpha' }]));
    assert.deepEqual(deploymentTargets(), ['alpha']);
    assert.deepEqual(deploymentTargets(), ['alpha']);
    // A manual deployment must take effect without a restart.
    await writeFile(file, JSON.stringify([{ id: 'alpha' }, { id: 'beta' }]));
    assert.deepEqual(deploymentTargets(), ['alpha', 'beta']);
    await writeFile(file, '{ not json');
    assert.deepEqual(deploymentTargets(), ['alpha', 'beta']);
    await writeFile(file, JSON.stringify({ id: 'gamma' }));
    assert.deepEqual(deploymentTargets(), ['alpha', 'beta']);
    delete process.env.SEDGE_TARGETS_FILE;
    assert.deepEqual(deploymentTargets(), []);
  } finally {
    if (previous === undefined) delete process.env.SEDGE_TARGETS_FILE;
    else process.env.SEDGE_TARGETS_FILE = previous;
    await rm(dirname(file), { recursive: true, force: true });
  }
});
test('过期令牌与限流键按保留窗口清理，仍在使用的行不受影响且可重复执行', async () => {
  const f = await fixture();
  try {
    const past = new Date(Date.now() - 3 * 86400_000).toISOString(),
      live = new Date(Date.now() + 3 * 86400_000).toISOString();
    f.db.prepare('INSERT INTO visitors VALUES(?,?)').run('stale', past);
    f.db.prepare('INSERT INTO visitors VALUES(?,?)').run('live', live);
    f.db
      .prepare('INSERT INTO sessions VALUES(?,?,?,?)')
      .run('stale', 'owner', 'c', past);
    f.db
      .prepare('INSERT INTO rate_limits VALUES(?,?,?)')
      .run('stale', 9, Date.now() - 60_000);
    f.db
      .prepare('INSERT INTO rate_limits VALUES(?,?,?)')
      .run('live', 1, Date.now() + 60_000);
    const staleSubscriber = randomUUID(),
      liveSubscriber = randomUUID();
    for (const [id, email] of [
      [staleSubscriber, 'stale@example.invalid'],
      [liveSubscriber, 'live@example.invalid'],
    ])
      f.db
        .prepare(
          'INSERT INTO subscribers(id,email,state,created_at) VALUES(?,?,?,?)',
        )
        .run(id, email, 'pending', new Date().toISOString());
    f.db
      .prepare('INSERT INTO subscription_tokens VALUES(?,?,?,?)')
      .run('stale', staleSubscriber, 'confirm', past);
    f.db
      .prepare('INSERT INTO subscription_tokens VALUES(?,?,?,?)')
      .run('live', liveSubscriber, 'confirm', live);
    f.db
      .prepare('INSERT INTO asset_part_leases VALUES(?,?,?,?)')
      .run('upload', 0, 'owner', Date.now() - 1000);
    maintainExpiringRows(f.db);
    maintainExpiringRows(f.db);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM visitors').get() as any).n,
      1,
    );
    assert.equal(
      (f.db.prepare('SELECT token_hash FROM visitors').get() as any).token_hash,
      'live',
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM sessions').get() as any).n,
      0,
    );
    assert.deepEqual(
      (f.db.prepare('SELECT key FROM rate_limits').all() as any[]).map(
        (r) => r.key,
      ),
      ['live'],
    );
    assert.deepEqual(
      (
        f.db
          .prepare('SELECT token_hash FROM subscription_tokens')
          .all() as any[]
      ).map((r) => r.token_hash),
      ['live'],
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM asset_part_leases').get() as any).n,
      0,
    );
  } finally {
    await f.close();
  }
});

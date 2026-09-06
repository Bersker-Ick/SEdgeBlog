import { frozenTestArtifact } from './helpers/frozen-artifact.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { openDb, type Db } from '../apps/server/src/db.ts';
import { newSession, newVisitor, hash } from '../apps/server/src/auth.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import { addComment, moderate, like } from '../apps/server/src/interactions.ts';
import { createApp } from '../apps/server/src/app.ts';
import { runWorkerOnce, type WorkerHooks } from '../apps/server/src/worker.ts';
import {
  createFullBackup,
  restoreFullBackup,
} from '../apps/server/src/archive.ts';
import {
  inventory,
  sha256,
  DeploymentError,
  type DeploymentTarget,
  type ArtifactManifest,
} from '@sedge/publisher';

async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-acceptance-'));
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
const input = (path = '/archives/acceptance') => ({
  title: '验收文章',
  path,
  kind: 'post',
  format: 'markdown',
  body: '正文',
});
const target: DeploymentTarget = {
  id: 'cf',
  provider: 'cloudflare-pages',
  projectName: 'acceptance-only',
  environment: 'preview',
  accountId: 'a'.repeat(32),
};
const comment = () => ({
  operationId: randomUUID(),
  name: '合成读者',
  email: 'reader@example.invalid',
  body: '合成留言',
  website: '',
  parentId: null,
  honeypot: '',
});
function published(db: Db) {
  const post = saveContent(db, input());
  queueRelease(db, [{ id: post.id, revision: 1 }], []);
  return post;
}
function requestAsAdmin(db: Db, path: string, body: unknown) {
  db.prepare('INSERT OR IGNORE INTO admins VALUES(?,?)').run(
    'acceptance',
    'synthetic-session-only',
  );
  const session = newSession(db, 'acceptance');
  return createApp(db).request(path, {
    method: 'POST',
    headers: {
      Cookie: `sedge_session=${session.token}`,
      'X-CSRF-Token': session.csrfToken,
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(body),
  });
}

test('验收：旧失败构建重试不能跨过较新同目标的未知部署', async () => {
  const f = await fixture();
  const previousTargets = process.env.SEDGE_TARGETS_FILE;
  await writeFile(join(f.root, 'targets.json'), JSON.stringify([target]));
  process.env.SEDGE_TARGETS_FILE = join(f.root, 'targets.json');
  try {
    const post = saveContent(f.db, input());
    const older = queueRelease(f.db, [{ id: post.id, revision: 1 }], ['cf']);
    let firstBuild = true;
    const uploads: string[] = [];
    const hooks: WorkerHooks = {
      build: async (bundle, directory) => {
        if (bundle.releaseId === older.releaseId && firstBuild) {
          firstBuild = false;
          throw new DeploymentError('BUILD_FAILED', '合成构建故障');
        }
        return frozenTestArtifact(bundle, directory);
      },
      deploy: async (_target, _directory, releaseId) => {
        uploads.push(releaseId);
        return { state: 'unknown', deploymentId: null, url: null };
      },
      reconcile: async () => ({ state: 'unknown' }),
    };
    await runWorkerOnce(f.db, { targets: [target], hooks, dataDir: f.root });
    const newer = queueRelease(f.db, [], ['cf']);
    await runWorkerOnce(f.db, { targets: [target], hooks, dataDir: f.root });
    await runWorkerOnce(f.db, { targets: [target], hooks, dataDir: f.root });
    assert.deepEqual(uploads, [newer.releaseId]);
    assert.equal(
      (
        await requestAsAdmin(
          f.db,
          `/api/admin/releases/${older.releaseId}/retry`,
          {},
        )
      ).status,
      202,
    );
    await runWorkerOnce(f.db, { targets: [target], hooks, dataDir: f.root });
    await runWorkerOnce(f.db, { targets: [target], hooks, dataDir: f.root });
    assert.deepEqual(
      uploads,
      [newer.releaseId],
      '旧发布不能在较新发布结果未知时再次上传',
    );
  } finally {
    if (previousTargets === undefined) delete process.env.SEDGE_TARGETS_FILE;
    else process.env.SEDGE_TARGETS_FILE = previousTargets;
    await f.close();
  }
});

test('验收：管理员回复和持久快照任务标记必须同事务', async () => {
  const f = await fixture();
  try {
    const post = published(f.db);
    const parent = addComment(f.db, post.id, hash(newVisitor(f.db)), comment());
    moderate(f.db, parent.data.commentId, 'approved', []);
    f.db.prepare('DELETE FROM snapshot_dirty').run();
    f.db.exec(
      "CREATE TRIGGER fail_snapshot BEFORE INSERT ON snapshot_dirty BEGIN SELECT RAISE(ABORT,'synthetic snapshot failure'); END;",
    );
    const response = await requestAsAdmin(
      f.db,
      `/api/admin/comments/${parent.data.commentId}/reply`,
      { body: '应随事务一起回滚的回复' },
    );
    assert.equal(response.status, 500);
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM comments WHERE is_admin=1')
          .get() as { n: number }
      ).n,
      0,
      '任务持久标记失败时不能留下已提交回复',
    );
  } finally {
    await f.close();
  }
});

test('验收：仅点赞也要持久标记待刷新的静态快照', async () => {
  const f = await fixture();
  try {
    const post = published(f.db);
    like(f.db, post.id, hash(newVisitor(f.db)), {
      operationId: randomUUID(),
      liked: true,
      sequence: 1,
    });
    assert(
      f.db.prepare('SELECT changed_at FROM snapshot_dirty WHERE id=1').get(),
      '没有评论审批或发文时，点赞也必须进入周期快照',
    );
  } finally {
    await f.close();
  }
});

test('验收：仅访问计数也要持久标记待刷新的静态快照', async () => {
  const f = await fixture();
  try {
    const post = published(f.db);
    const token = newVisitor(f.db);
    const response = await createApp(f.db).request(
      `/api/public/subjects/${post.id}/view`,
      {
        method: 'POST',
        headers: {
          'X-Visitor-Token': token,
          'Content-Type': 'application/json',
        },
        body: '{}',
      },
    );
    assert.equal(response.status, 200);
    assert(
      f.db.prepare('SELECT changed_at FROM snapshot_dirty WHERE id=1').get(),
      '没有评论审批或发文时，访问计数也必须进入周期快照',
    );
  } finally {
    await f.close();
  }
});

test('验收：选择历史修订时也要在冻结事务内拒绝公开路径冲突', async () => {
  const f = await fixture();
  try {
    const a = saveContent(f.db, input('/archives/shared'));
    saveContent(f.db, { ...input('/archives/moved'), baseRevision: 1 }, a.id);
    const b = saveContent(f.db, {
      ...input('/archives/shared'),
      title: '另一个内容',
    });
    assert.throws(
      () =>
        queueRelease(
          f.db,
          [
            { id: a.id, revision: 1 },
            { id: b.id, revision: 1 },
          ],
          [],
        ),
      '不能接受两个实际公开路径相同的选定修订',
    );
    assert.equal(
      (
        f.db
          .prepare(
            'SELECT count(*) n FROM contents WHERE selected_revision IS NOT NULL',
          )
          .get() as { n: number }
      ).n,
      0,
      '路径检查失败必须回滚全部选择',
    );
  } finally {
    await f.close();
  }
});

test('验收：冻结前按前台规则检查尾斜杠路由冲突', async () => {
  const f = await fixture();
  try {
    assert.throws(() => {
      const reserved = saveContent(f.db, input('/archives/'));
      queueRelease(f.db, [{ id: reserved.id, revision: 1 }], []);
    }, '归档页尾斜杠别名不能被文章占用');
  } finally {
    await f.close();
  }
});

test('验收：冻结前拒绝与已生成的标签路由冲突', async () => {
  const f = await fixture();
  try {
    const tagged = saveContent(f.db, {
      ...input('/archives/tagged'),
      tags: ['topic'],
    });
    const collision = saveContent(f.db, {
      ...input('/tags/topic'),
      kind: 'page',
    });
    assert.throws(
      () =>
        queueRelease(
          f.db,
          [
            { id: tagged.id, revision: 1 },
            { id: collision.id, revision: 1 },
          ],
          [],
        ),
      '真实标签页与内容不能映射到相同输出路径',
    );
  } finally {
    await f.close();
  }
});

test('验收：恢复只保留五份产物的备份不能留下无产物且不会重建的排队部署', async () => {
  const f = await fixture();
  try {
    const post = saveContent(f.db, input());
    const hooks: WorkerHooks = {
      build: async (bundle, directory) => {
        await mkdir(directory, { recursive: true });
        await writeFile(
          join(directory, 'index.html'),
          `<h1>${bundle.generation}</h1>`,
        );
        const files = await inventory(directory);
        const manifest: ArtifactManifest = {
          schemaVersion: 1,
          releaseId: bundle.releaseId,
          generation: bundle.generation,
          bundleSha256: sha256(JSON.stringify(bundle)),
          files,
          sha256: sha256(JSON.stringify(files)),
        };
        await writeFile(directory + '.manifest.json', JSON.stringify(manifest));
        return { directory, manifest };
      },
      deploy: async () => {
        throw Error('本测试不允许发起网络部署');
      },
      reconcile: async () => ({ state: 'unknown' }),
    };
    for (let i = 0; i < 6; i++) {
      queueRelease(f.db, i === 0 ? [{ id: post.id, revision: 1 }] : [], ['cf']);
      await runWorkerOnce(f.db, { targets: [target], hooks, dataDir: f.root });
    }
    const backup = await createFullBackup(f.db, f.root);
    assert.equal(backup.releaseCount, 5);
    const destination = join(f.root, 'restored');
    await restoreFullBackup(
      join(f.root, 'backups', backup.id + '.tar.gz'),
      destination,
    );
    const restored = openDb(join(destination, 'blog.sqlite'));
    try {
      const stranded = restored
        .prepare(
          "SELECT d.id FROM deployments d JOIN releases r ON r.id=d.release_id JOIN jobs j ON j.release_id=r.id WHERE d.state='queued' AND r.artifact_dir IS NULL AND j.state NOT IN ('queued','running')",
        )
        .all();
      assert.equal(
        stranded.length,
        0,
        '被备份淘汰的旧产物仍有排队部署，恢复必须重建或安全废止',
      );
    } finally {
      restored.close();
    }
  } finally {
    await f.close();
  }
});

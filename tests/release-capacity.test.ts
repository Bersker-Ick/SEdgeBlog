import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { randomUUID } from 'node:crypto';
import { openDb } from '../apps/server/src/db.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import { runWorkerOnce, type WorkerHooks } from '../apps/server/src/worker.ts';
import {
  releaseCapacityPage,
  acknowledgeReleaseCapacity,
} from '../apps/server/src/release-capacity.ts';
import { createApp } from '../apps/server/src/app.ts';
import { newSession } from '../apps/server/src/auth.ts';
import { frozenTestArtifact } from './helpers/frozen-artifact.ts';
import type { DeploymentTarget } from '@sedge/publisher';
import type { ContentBundle } from '@sedge/contracts';

const targets: DeploymentTarget[] = [
  {
    id: 'cf',
    provider: 'cloudflare-pages',
    projectName: 'capacity-test',
    environment: 'preview',
    accountId: 'a'.repeat(32),
  },
  {
    id: 'eo',
    provider: 'edgeone',
    projectName: 'capacity-test',
    environment: 'preview',
  },
];
async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-capacity-'));
  let db = openDb(join(root, 'blog.sqlite'));
  db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'synthetic-only');
  initAuthorization(db);
  const post = saveContent(db, {
    title: '容量验收',
    path: '/capacity-test',
    body: '公开正文',
  });
  const release = queueRelease(
    db,
    [{ id: post.id, revision: 1 }],
    targets.map((t) => t.id),
  );
  const calls: string[] = [],
    reconciled: string[] = [];
  let mediaBytes = 128,
    builds = 0;
  const hooks: WorkerHooks = {
    build: async (bundle, directory, options) => {
      builds++;
      assert.equal(options?.assetRoot, join(root, 'assets'));
      if (mediaBytes) {
        await mkdir(join(directory, '_media/v1'), { recursive: true });
        await writeFile(
          join(directory, '_media/v1/media.mp4'),
          Buffer.alloc(mediaBytes),
        );
      }
      return frozenTestArtifact(bundle, directory);
    },
    deploy: async (target, _directory, id) => {
      assert.equal(
        (
          db
            .prepare(
              'SELECT count(*) n FROM deployment_preflights WHERE release_id=?',
            )
            .get(id) as any
        ).n,
        2,
      );
      calls.push(`${id}:${target.id}`);
      return {
        state: target.id === 'cf' ? 'unknown' : 'verifying',
        deploymentId: target.id === 'cf' ? null : `${id}-${target.id}`,
        url: null,
      };
    },
    reconcile: async (target, id) => {
      reconciled.push(target.id);
      return target.id === 'cf'
        ? { state: 'unknown' }
        : {
            state: 'succeeded',
            deploymentId: id || 'eo',
            url: 'https://example.invalid',
          };
    },
  };
  return {
    root,
    post,
    release,
    hooks,
    calls,
    reconciled,
    get db() {
      return db;
    },
    get builds() {
      return builds;
    },
    setMedia: (bytes: number) => {
      mediaBytes = bytes;
    },
    actor: () => resolveActor(db, 'owner'),
    page: () => releaseCapacityPage(db, release.releaseId),
    tick: (chosen = targets) =>
      runWorkerOnce(db, { targets: chosen, hooks, dataDir: root }),
    restart: () => {
      db.close();
      db = openDb(join(root, 'blog.sqlite'));
    },
    close: async () => {
      if (db.open) db.close();
      await rm(root, { recursive: true, force: true });
    },
  };
}
const fingerprints = (page: ReturnType<typeof releaseCapacityPage>) =>
  page.reports
    .filter(
      (report) =>
        report.needsAcknowledgement &&
        !page.acknowledged.includes(report.fingerprint),
    )
    .map((report) => report.fingerprint);

test('全目标预检在首次上传前持久化，重启与同操作确认幂等，未知结果不重传', async () => {
  const f = await fixture();
  try {
    await f.tick();
    await f.tick();
    assert.deepEqual(f.calls, []);
    const page = f.page();
    assert.equal(page.reports.length, 2);
    assert.equal(
      page.reports.find((r) => r.targetId === 'eo')?.needsAcknowledgement,
      true,
    );
    assert.deepEqual(page.acknowledged, []);
    assert.ok(
      (f.db.prepare('SELECT state FROM deployments').all() as any[]).every(
        (row) => row.state === 'blocked',
      ),
    );
    const quota = JSON.parse(
      (
        f.db
          .prepare(
            "SELECT quota_snapshot FROM deployment_preflights WHERE target_id='eo'",
          )
          .get() as any
      ).quota_snapshot,
    );
    assert.equal(quota.remainingBytes, null);
    assert.match(quota.scope, /shared/);
    f.restart();
    await f.tick();
    assert.deepEqual(f.calls, []);
    assert.deepEqual(
      f.page().reports.map((r) => r.fingerprint),
      page.reports.map((r) => r.fingerprint),
    );
    const input = {
      operationId: randomUUID(),
      fingerprints: fingerprints(page),
    };
    const first = await acknowledgeReleaseCapacity(
      f.db,
      f.actor(),
      f.release.releaseId,
      input,
      targets,
    );
    const replay = await acknowledgeReleaseCapacity(
      f.db,
      f.actor(),
      f.release.releaseId,
      input,
      targets,
    );
    assert.deepEqual(first.acknowledged, replay.acknowledged);
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM release_capacity_operations')
          .get() as any
      ).n,
      1,
    );
    assert.equal(
      (
        f.db
          .prepare(
            "SELECT count(*) n FROM audit WHERE action='release.capacity.acknowledge'",
          )
          .get() as any
      ).n,
      1,
    );
    await f.tick();
    await f.tick();
    await f.tick();
    assert.deepEqual(f.calls, [
      `${f.release.releaseId}:cf`,
      `${f.release.releaseId}:eo`,
    ]);
    assert.ok(f.reconciled.includes('cf'));
  } finally {
    await f.close();
  }
});
test('任意目标单文件硬限制阻断全部目标，确认请求不能绕过', async () => {
  const f = await fixture();
  try {
    f.setMedia(25_000_001);
    await f.tick();
    await f.tick();
    assert.deepEqual(f.calls, []);
    const page = f.page();
    assert.equal(page.reports.find((r) => r.targetId === 'cf')?.blocked, false);
    assert.equal(page.reports.find((r) => r.targetId === 'eo')?.blocked, true);
    await assert.rejects(
      () =>
        acknowledgeReleaseCapacity(
          f.db,
          f.actor(),
          f.release.releaseId,
          { operationId: randomUUID(), fingerprints: fingerprints(page) },
          targets,
        ),
      /已知限制/,
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM release_capacity_acknowledgements')
          .get() as any
      ).n,
      0,
    );
  } finally {
    await f.close();
  }
});
test('冻结素材独自超限时构建前就保存可定位版本的input报告，不读取大文件或运行构建', async () => {
  const f = await fixture();
  try {
    const bundle = JSON.parse(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(f.release.releaseId) as any
      ).bundle,
    ) as ContentBundle;
    bundle.localAssets = [
      {
        path: '/_media/v1/f1.mp4',
        sourcePath: 'versions/v1/f1.mp4',
        mime: 'video/mp4',
        size: 30 * 1024 * 1024,
        sha256: 'a'.repeat(64),
        sourceId: 's1',
        versionId: 'v1',
        fileId: 'f1',
      },
    ];
    f.db
      .prepare('UPDATE releases SET bundle=? WHERE id=?')
      .run(JSON.stringify(bundle), f.release.releaseId);
    await f.tick();
    assert.equal(f.builds, 0);
    assert.deepEqual(f.calls, []);
    const page = f.page();
    assert.ok(page.reports.every((r) => r.stage === 'input' && r.blocked));
    assert.ok(
      page.reports.every((r) =>
        r.issues.some(
          (i) => i.path === '_media/v1/f1.mp4' && i.severity === 'error',
        ),
      ),
    );
    assert.equal(page.reports[0].totalBytes, 30 * 1024 * 1024);
    assert.equal(
      (f.db.prepare('SELECT state FROM releases').get() as any).state,
      'failed',
    );
  } finally {
    await f.close();
  }
});
test('一个所选目标配置缺失时其他目标也不得上传', async () => {
  const f = await fixture();
  try {
    await f.tick();
    await f.tick([targets[0]]);
    assert.deepEqual(f.calls, []);
    assert.ok(
      f
        .page()
        .reports.some(
          (r) =>
            r.targetId === 'eo' &&
            r.issues.some((i) => i.code === 'TARGET_NOT_CONFIGURED'),
        ),
    );
  } finally {
    await f.close();
  }
});
test('目标变化使旧指纹失效；确认后文件篡改仍会阻止实际上传', async () => {
  const f = await fixture();
  try {
    await f.tick();
    await f.tick();
    const old = fingerprints(f.page());
    const changed = [
      targets[0],
      { ...targets[1], projectName: 'changed-project' },
    ];
    await assert.rejects(
      () =>
        acknowledgeReleaseCapacity(
          f.db,
          f.actor(),
          f.release.releaseId,
          { operationId: randomUUID(), fingerprints: old },
          changed,
        ),
      /重新核对/,
    );
    assert.deepEqual(f.page().acknowledged, []);
    await acknowledgeReleaseCapacity(
      f.db,
      f.actor(),
      f.release.releaseId,
      { operationId: randomUUID(), fingerprints: fingerprints(f.page()) },
      changed,
    );
    const directory = (
      f.db.prepare('SELECT artifact_dir FROM releases').get() as any
    ).artifact_dir;
    await writeFile(join(directory, 'index.html'), 'tampered');
    await f.tick(changed);
    assert.deepEqual(f.calls, []);
    assert.match(
      (
        f.db
          .prepare("SELECT error FROM deployments WHERE target='cf'")
          .get() as any
      ).error,
      /摘要/,
    );
  } finally {
    await f.close();
  }
});
test('容量确认不能绕过发布授权，确认人的权限版本改变后不再自动发布', async () => {
  const f = await fixture();
  try {
    await f.tick();
    await f.tick();
    await acknowledgeReleaseCapacity(
      f.db,
      f.actor(),
      f.release.releaseId,
      { operationId: randomUUID(), fingerprints: fingerprints(f.page()) },
      targets,
    );
    f.db
      .prepare(
        'UPDATE account_profiles SET permissions_version=permissions_version+1',
      )
      .run();
    await f.tick();
    assert.deepEqual(f.calls, []);
    assert.deepEqual(f.page().acknowledged, []);
    f.db
      .prepare('UPDATE releases SET revoked=1 WHERE id=?')
      .run(f.release.releaseId);
    await assert.rejects(
      () =>
        acknowledgeReleaseCapacity(
          f.db,
          f.actor(),
          f.release.releaseId,
          { operationId: randomUUID(), fingerprints: fingerprints(f.page()) },
          targets,
        ),
      /撤回/,
    );
  } finally {
    await f.close();
  }
});
test('旧发布等待容量确认不妨碍后续减少素材的修正发布', async () => {
  const f = await fixture();
  try {
    await f.tick();
    await f.tick();
    f.setMedia(0);
    const corrected = queueRelease(
      f.db,
      [],
      targets.map((t) => t.id),
    );
    await f.tick();
    await f.tick();
    // Independent targets of the same release advance in one tick; the frozen
    // earlier release stays blocked and needs no acknowledgement.
    assert.deepEqual(f.calls, [
      `${corrected.releaseId}:cf`,
      `${corrected.releaseId}:eo`,
    ]);
    assert.deepEqual(f.page().acknowledged, []);
  } finally {
    await f.close();
  }
});
test('容量API沿用账号权限和CSRF，GET只读且ACK只作用于明确风险指纹', async () => {
  const f = await fixture(),
    previous = process.env.SEDGE_TARGETS_FILE;
  try {
    await writeFile(join(f.root, 'targets.json'), JSON.stringify(targets));
    process.env.SEDGE_TARGETS_FILE = join(f.root, 'targets.json');
    await f.tick();
    await f.tick();
    const app = createApp(f.db),
      owner = newSession(f.db, 'owner'),
      url = `/api/admin/releases/${f.release.releaseId}/capacity`;
    assert.equal((await app.request(url)).status, 401);
    const cookie = `sedge_session=${owner.token}`;
    const get = await app.request(url, { headers: { cookie } });
    assert.equal(get.status, 200);
    assert.equal(((await get.json()) as any).data.reports.length, 2);
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM release_capacity_acknowledgements')
          .get() as any
      ).n,
      0,
    );
    const body = {
      operationId: randomUUID(),
      fingerprints: fingerprints(f.page()),
    };
    assert.equal(
      (
        await app.request(url + '/acknowledge', {
          method: 'POST',
          headers: { cookie, 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        })
      ).status,
      403,
    );
    const accepted = await app.request(url + '/acknowledge', {
      method: 'POST',
      headers: {
        cookie,
        'Content-Type': 'application/json',
        'X-CSRF-Token': owner.csrfToken,
      },
      body: JSON.stringify(body),
    });
    assert.equal(accepted.status, 200);
    assert.equal(((await accepted.json()) as any).data.acknowledged.length, 2);
    const conflict = await app.request(url + '/acknowledge', {
      method: 'POST',
      headers: {
        cookie,
        'Content-Type': 'application/json',
        'X-CSRF-Token': owner.csrfToken,
      },
      body: JSON.stringify({ ...body, fingerprints: ['0'.repeat(64)] }),
    });
    assert.equal(conflict.status, 409);
    f.db
      .prepare('INSERT INTO admins VALUES(?,?)')
      .run('author', 'synthetic-only');
    initAuthorization(f.db);
    const authorId = resolveActor(f.db, 'author').accountId;
    f.db
      .prepare("UPDATE account_profiles SET role='author' WHERE account_id=?")
      .run(authorId);
    const author = newSession(f.db, 'author');
    assert.equal(
      (
        await app.request(url, {
          headers: { cookie: `sedge_session=${author.token}` },
        })
      ).status,
      403,
    );
  } finally {
    if (previous === undefined) delete process.env.SEDGE_TARGETS_FILE;
    else process.env.SEDGE_TARGETS_FILE = previous;
    await f.close();
  }
});

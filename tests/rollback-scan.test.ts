import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID, createHash } from 'node:crypto';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import { createStoragePolicy } from '../apps/server/src/storage-policies.ts';
import {
  createAssetUpload,
  receiveAssetPart,
  completeAssetUpload,
  runAssetJob,
  getAsset,
  assetMediaManifest,
  assetSourceDownload,
} from '../apps/server/src/assets.ts';
import {
  freezeBundleMedia,
  assertBundleScanAccepted,
} from '../apps/server/src/bundled-media.ts';
import { createApp } from '../apps/server/src/app.ts';
import { newSession } from '../apps/server/src/auth.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import { runWorkerOnce, type WorkerHooks } from '../apps/server/src/worker.ts';

test('compatible Node rollback retains rejected attachment quarantine', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-rollback-scan-'));
  const db = openDb(join(root, 'blog.sqlite'));
  const scanCommand = process.env.SEDGE_ASSET_CLAMSCAN,
    scanDatabase = process.env.SEDGE_ASSET_SCAN_DATABASE;
  await writeFile(
    join(root, 'fixture.ndb'),
    'SyntheticFixture:0:*:414243444546',
  );
  process.env.SEDGE_ASSET_CLAMSCAN = '/usr/bin/true';
  process.env.SEDGE_ASSET_SCAN_DATABASE = root;
  try {
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'unused');
    initAuthorization(db);
    const actor = resolveActor(db, 'owner');
    const policy = createStoragePolicy(db, actor, {
      operationId: randomUUID(),
      name: '本地',
      driver: 'local-bundle',
    });
    const bytes = Buffer.from(
      '%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n',
    );
    const sha256 = createHash('sha256').update(bytes).digest('hex');
    const id = randomUUID();
    await createAssetUpload(db, actor, {
      operationId: id,
      name: 'document.pdf',
      mime: 'application/pdf',
      size: bytes.length,
      sha256,
      storagePolicyId: policy.id,
    });
    await receiveAssetPart(
      db,
      actor,
      id,
      0,
      sha256,
      new Blob([bytes]).stream(),
    );
    const receipt = await completeAssetUpload(db, actor, id);
    await runAssetJob(db, {
      jobId: receipt.jobId!,
      scan: async () => ({
        state: 'clean',
        version: 'synthetic-initial-scan',
        message: '',
      }),
    });
    const asset = getAsset(db, actor, receipt.sourceId!);
    assert.equal(asset.state, 'ready');
    const bundle: any = {
      contents: [{ format: 'markdown', body: `[附件](${asset.url})` }],
      settings: { siteUrl: 'https://blog.example' },
      extensions: {},
    };
    freezeBundleMedia(db, bundle);
    const post = saveContent(db, {
      title: '附件文章',
      path: '/archives/scan',
      body: `[附件](${asset.url})`,
      format: 'markdown',
      kind: 'post',
    });
    const release = queueRelease(
      db,
      [{ id: post.id, revision: post.revision }],
      [],
    );
    // Matches the state left by a Go rescan: immutable version stays ready.
    db.prepare(
      "UPDATE asset_sources SET scan_state='rejected',revision=revision+1 WHERE id=?",
    ).run(asset.id);
    assert.equal(getAsset(db, actor, asset.id).state, 'ready');
    assert.equal(assetMediaManifest(db).attachments.length, 0);
    assert.throws(
      () => freezeBundleMedia(db, structuredClone(bundle)),
      /未通过检查/,
    );
    assert.throws(() => assertBundleScanAccepted(db, bundle), /未通过检查/);
    await assert.rejects(
      assetSourceDownload(db, actor, asset.id),
      /未通过检查/,
    );
    const app = createApp(db),
      session = newSession(db, 'owner');
    for (const method of ['GET', 'HEAD'])
      assert.equal(
        (
          await app.request(asset.url!, {
            method,
            headers: { cookie: `sedge_session=${session.token}` },
          })
        ).status,
        422,
      );
    let externalCalls = 0;
    const hooks: WorkerHooks = {
      build: async () => {
        externalCalls++;
        throw Error('rejected release must not build');
      },
      deploy: async () => {
        externalCalls++;
        throw Error('rejected release must not deploy');
      },
      reconcile: async () => {
        externalCalls++;
        throw Error('rejected release must not reconcile');
      },
    };
    await runWorkerOnce(db, { targets: [], hooks, dataDir: root });
    assert.equal(externalCalls, 0);
    assert.equal(
      (
        db
          .prepare('SELECT state FROM releases WHERE id=?')
          .get(release.releaseId) as any
      ).state,
      'failed',
    );
    db.prepare("UPDATE jobs SET state='cancelled' WHERE release_id=?").run(
      release.releaseId,
    );
    const targets = ['queued', 'unknown', 'verifying'].map((state) => ({
      id: state,
      provider: 'cloudflare-pages' as const,
      projectName: 'isolated-scan-test',
      environment: 'preview' as const,
      accountId: 'a'.repeat(32),
    }));
    for (const target of targets)
      db.prepare(
        'INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,1,?)',
      ).run(randomUUID(), release.releaseId, target.id, target.id);
    await runWorkerOnce(db, { targets, hooks, dataDir: root });
    assert.equal(externalCalls, 0);
    for (const target of targets) {
      const row = db
        .prepare(
          'SELECT state,error FROM deployments WHERE release_id=? AND target=?',
        )
        .get(release.releaseId, target.id) as any;
      assert.equal(row.state, target.id === 'queued' ? 'blocked' : target.id);
      assert.match(row.error, /未通过检查/);
    }
    // A remote URL with a query or fragment cannot hide a rejected known file.
    db.prepare('UPDATE asset_files SET url=? WHERE version_id=?').run(
      'https://media.example/document.pdf',
      asset.versions[0]!.id,
    );
    bundle.contents[0].body =
      '[附件](https://media.example/document.pdf?download=1#page=2)';
    assert.throws(() => freezeBundleMedia(db, bundle), /未通过检查/);
  } finally {
    if (scanCommand === undefined) delete process.env.SEDGE_ASSET_CLAMSCAN;
    else process.env.SEDGE_ASSET_CLAMSCAN = scanCommand;
    if (scanDatabase === undefined)
      delete process.env.SEDGE_ASSET_SCAN_DATABASE;
    else process.env.SEDGE_ASSET_SCAN_DATABASE = scanDatabase;
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

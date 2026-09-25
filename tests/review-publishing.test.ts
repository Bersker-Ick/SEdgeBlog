import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { openDb } from '../apps/server/src/db.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import { runWorkerOnce } from '../apps/server/src/worker.ts';
import { collectArtifact } from '../packages/theme-tools/src/build.ts';
import {
  inventory,
  sha256,
  deployArtifact,
  type DeploymentTarget,
} from '../packages/publisher/src/index.ts';

const target: DeploymentTarget = {
  id: 'cf',
  provider: 'cloudflare-pages',
  projectName: 'original',
  environment: 'production',
  branch: 'main',
  accountId: '0'.repeat(32),
  tokenEnv: 'REVIEW_CF_TOKEN',
};

async function artifact(directory: string, releaseId: string) {
  await mkdir(directory, { recursive: true });
  await writeFile(join(directory, 'index.html'), 'fixture');
  const files = await inventory(directory);
  await writeFile(
    directory + '.manifest.json',
    JSON.stringify({ releaseId, files, sha256: sha256(JSON.stringify(files)) }),
  );
}

test('产物清单与隔离构建收集均拒绝私密目录中的普通文件', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-private-'));
  try {
    for (const path of [
      '.git/config',
      'nested/node_modules/library/index.js',
    ]) {
      const directory = join(root, path.startsWith('.git') ? 'git' : 'modules');
      await mkdir(join(directory, path, '..'), { recursive: true });
      await writeFile(join(directory, path), 'private fixture');
      await assert.rejects(() => inventory(directory), /不允许发布/);
      await assert.rejects(() => collectArtifact(directory), /不允许发布/);
    }
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('生产目标指定预览分支时在获取上传凭据前失败', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-branch-'));
  const originalFetch = globalThis.fetch;
  process.env.REVIEW_CF_TOKEN = 'isolated-test-token';
  const calls: string[] = [];
  globalThis.fetch = async (input) => {
    calls.push(String(input));
    return Response.json({
      success: true,
      result: { name: 'original', production_branch: 'main' },
    });
  };
  try {
    await artifact(root, 'r1');
    await assert.rejects(
      () => deployArtifact({ ...target, branch: 'preview' }, root, 'r1'),
      /分支.*环境/,
    );
    assert.equal(calls.length, 1);
    assert.ok(!calls[0].includes('upload-token'));
  } finally {
    globalThis.fetch = originalFetch;
    delete process.env.REVIEW_CF_TOKEN;
    await rm(root, { recursive: true, force: true });
    await rm(root + '.manifest.json', { force: true });
  }
});

test('未知发布保持原项目绑定，配置改向不会核对或上传，恢复原配置可继续', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-target-'));
  const db = openDb(join(root, 'blog.sqlite'));
  const calls: string[] = [];
  try {
    const post = saveContent(db, {
      title: 'fixture',
      path: '/fixture',
      body: 'body',
    });
    const release = queueRelease(db, [{ id: post.id, revision: 1 }], ['cf']);
    const directory = join(root, 'artifact');
    await artifact(directory, release.releaseId);
    db.prepare("UPDATE jobs SET state='succeeded'").run();
    db.prepare(
      "UPDATE releases SET state='built',artifact_dir=? WHERE id=?",
    ).run(directory, release.releaseId);
    db.prepare(
      'INSERT INTO deployments(id,release_id,target,generation) VALUES(?,?,?,?)',
    ).run('d1', release.releaseId, 'cf', release.generation);
    const hooks = {
      build: async () => {
        throw Error('unexpected build');
      },
      deploy: async (t: DeploymentTarget) => {
        calls.push('deploy:' + t.projectName);
        return { state: 'unknown', deploymentId: null, url: null };
      },
      reconcile: async (t: DeploymentTarget) => {
        calls.push('reconcile:' + t.projectName);
        return { state: 'unknown' };
      },
    } as any;
    await runWorkerOnce(db, { dataDir: root, targets: [target], hooks });
    assert.deepEqual(calls, ['deploy:original']);
    await runWorkerOnce(db, {
      dataDir: root,
      targets: [{ ...target, projectName: 'replacement' }],
      hooks,
    });
    assert.deepEqual(calls, ['deploy:original']);
    const row = db.prepare('SELECT state,error FROM deployments').get() as any;
    assert.equal(row.state, 'unknown');
    assert.match(row.error, /目标身份已改变/);
    await runWorkerOnce(db, { dataDir: root, targets: [target], hooks });
    assert.deepEqual(calls, ['deploy:original', 'reconcile:original']);
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('主题归档登记前复核发起账号，处理中停用后不能写入信任记录', async () => {
  const { resolveActor } = await import('../apps/server/src/authorization.ts');
  const { installTheme, getThemeState } =
    await import('../apps/server/src/themes.ts');
  const { packTheme } = await import('../packages/theme-tools/src/index.ts');
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-theme-auth-'));
  const db = openDb(join(root, 'blog.sqlite'));
  try {
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'test-only');
    const actor = resolveActor(db, 'owner');
    const state = getThemeState(db);
    const bytes = await packTheme('themes/column');
    const before = db.prepare('SELECT count(*) n FROM audit').get() as any;
    const operation = installTheme(db, bytes, actor.username, actor);
    db.prepare(
      "UPDATE account_profiles SET status='disabled',security_version=security_version+1 WHERE account_id=?",
    ).run(actor.accountId);
    await assert.rejects(operation, /停用|失效|重新登录/);
    assert.equal(
      (db.prepare('SELECT count(*) n FROM audit').get() as any).n,
      before.n,
    );
    assert.equal(
      (db.prepare('SELECT count(*) n FROM themes').get() as any).n,
      state.themes.length,
    );
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('接受的 Ogg 音频后缀都能保留原URL随站打包并纳入分段交付预检', async () => {
  const { declaredAssetType } =
    await import('../apps/server/src/asset-process.ts');
  const { mergeBundledAssets } =
    await import('../packages/publisher/src/bundled-assets.ts');
  const { capacityReportsForFiles } =
    await import('../packages/publisher/src/storage-preflight.ts');
  const { isBundledMediaUrl } =
    await import('../packages/contracts/src/storage.ts');
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-ogg-'));
  const versionId = '12345678-1234-1234-1234-123456789abc';
  const fileId = '12345678-1234-1234-1234-123456789def';
  try {
    for (const ext of ['ogg', 'oga', 'opus']) {
      const media = {
        path: `/_media/${versionId}/${fileId}.${ext}`,
        sourcePath: `versions/${versionId}/original.${ext}`,
        sha256: sha256('fixture'),
        size: 7,
        mime: declaredAssetType(`original.${ext}`, 'audio/ogg', 7).canonical,
        sourceId: versionId,
        versionId,
        fileId,
      };
      assert.ok(isBundledMediaUrl(media.path));
      await mkdir(join(root, 'assets', 'versions', versionId), {
        recursive: true,
      });
      await writeFile(join(root, 'assets', media.sourcePath), 'fixture');
      const output = join(root, ext);
      await mergeBundledAssets(output, [media], join(root, 'assets'));
      const report = capacityReportsForFiles(
        await inventory(output),
        [target],
        { artifactSha256: 'a'.repeat(64) },
      )[0];
      assert.ok(
        report.issues.some(
          (issue) => issue.code === 'PROVIDER_MEDIA_RANGE_UNAVAILABLE',
        ),
      );
    }
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('数据库备份即使存入已存在目录也仅允许文件所有者读取', async () => {
  const { stat, chmod } = await import('node:fs/promises');
  const { createBackup } = await import('../apps/server/src/backup.ts');
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-backup-'));
  const db = openDb(join(root, 'blog.sqlite'));
  try {
    await mkdir(join(root, 'backups'));
    await chmod(join(root, 'backups'), 0o755);
    const backup = await createBackup(db, root);
    assert.equal(
      (await stat(join(root, 'backups', backup.id + '.sqlite'))).mode & 0o777,
      0o600,
    );
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('OGA/Opus 经真实媒体探测和 ClamAV 检查后可鉴权读取、冻结引用和合并发布', async (t) => {
  const { access, readFile } = await import('node:fs/promises');
  const { constants } = await import('node:fs');
  const { randomUUID } = await import('node:crypto');
  const { assetProbeCommand } =
    await import('../apps/server/src/asset-process.ts');
  const scanner =
    process.platform === 'darwin'
      ? '/opt/homebrew/bin/clamscan'
      : '/usr/bin/clamscan';
  try {
    await access(scanner, constants.X_OK);
    await access(assetProbeCommand(), constants.X_OK);
  } catch {
    t.skip('需要已安装的 ffprobe 与 ClamAV；后缀/打包/容量核心回归独立运行');
    return;
  }
  const { createStoragePolicy } =
    await import('../apps/server/src/storage-policies.ts');
  const { resolveActor } = await import('../apps/server/src/authorization.ts');
  const {
    createAssetUpload,
    receiveAssetPart,
    completeAssetUpload,
    runAssetJob,
    getAsset,
    assetRoot,
  } = await import('../apps/server/src/assets.ts');
  const { freezeBundleMedia } =
    await import('../apps/server/src/bundled-media.ts');
  const { mergeBundledAssets, writeDeliveryHeaders } =
    await import('../packages/publisher/src/bundled-assets.ts');
  const { createApp } = await import('../apps/server/src/app.ts');
  const { newSession } = await import('../apps/server/src/auth.ts');
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-ogg-e2e-'));
  const db = openDb(join(root, 'blog.sqlite'));
  const priorScanner = process.env.SEDGE_ASSET_CLAMSCAN;
  const priorDatabase = process.env.SEDGE_ASSET_SCAN_DATABASE;
  try {
    await writeFile(join(root, 'review.ndb'), 'ReviewFixture:0:*:414243444546');
    process.env.SEDGE_ASSET_CLAMSCAN = scanner;
    process.env.SEDGE_ASSET_SCAN_DATABASE = root;
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'test-only');
    const actor = resolveActor(db, 'owner');
    const policy = createStoragePolicy(db, actor, {
      operationId: randomUUID(),
      name: '音频随站文件',
      driver: 'local-bundle',
    });
    const bytes = await readFile('tests/fixtures/assets/silence.ogg');
    const app = createApp(db),
      session = newSession(db, 'owner');
    for (const ext of ['oga', 'opus']) {
      const id = randomUUID();
      await createAssetUpload(db, actor, {
        operationId: id,
        name: `silence.${ext}`,
        mime: 'audio/ogg',
        size: bytes.length,
        sha256: sha256(bytes),
        storagePolicyId: policy.id,
      });
      await receiveAssetPart(
        db,
        actor,
        id,
        0,
        sha256(bytes),
        new Blob([bytes]).stream(),
      );
      const receipt = await completeAssetUpload(db, actor, id);
      await runAssetJob(db, { jobId: receipt.jobId! });
      const asset = getAsset(db, actor, receipt.sourceId!);
      assert.equal(asset.state, 'ready', JSON.stringify(asset.versions));
      assert.equal(asset.scanState, 'clean');
      assert.equal(asset.playable, true);
      assert.ok(asset.url!.endsWith('.' + ext));
      assert.equal((await app.request(asset.url!)).status, 401);
      const response = await app.request(asset.url!, {
        headers: { cookie: `sedge_session=${session.token}` },
      });
      assert.equal(response.status, 200);
      assert.equal(response.headers.get('content-type'), 'audio/ogg');
      assert.equal(
        sha256(Buffer.from(await response.arrayBuffer())),
        sha256(bytes),
      );
      const range = await app.request(asset.url!, {
        headers: {
          cookie: `sedge_session=${session.token}`,
          range: 'bytes=0-9',
        },
      });
      assert.equal(range.status, 206);
      assert.equal((await range.arrayBuffer()).byteLength, 10);
      const bundle: any = {
        contents: [{ format: 'markdown', body: `[试听](${asset.url})` }],
        settings: {},
        theme: { options: {} },
      };
      freezeBundleMedia(db, bundle);
      assert.equal(bundle.localAssets.length, 1);
      assert.equal(bundle.mediaManifest.attachments.length, 1);
      const output = join(root, 'release-' + ext);
      await mergeBundledAssets(output, bundle.localAssets, assetRoot(db));
      await writeDeliveryHeaders(output);
      assert.equal(
        sha256(await readFile(join(output, asset.url!.slice(1)))),
        sha256(bytes),
      );
    }
  } finally {
    if (priorScanner === undefined) delete process.env.SEDGE_ASSET_CLAMSCAN;
    else process.env.SEDGE_ASSET_CLAMSCAN = priorScanner;
    if (priorDatabase === undefined)
      delete process.env.SEDGE_ASSET_SCAN_DATABASE;
    else process.env.SEDGE_ASSET_SCAN_DATABASE = priorDatabase;
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('旧 unknown/verifying 与历史清理缺少目标快照时禁止用当前配置补造身份', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-legacy-target-'));
  const db = openDb(join(root, 'blog.sqlite'));
  let remoteCalls = 0;
  try {
    const post = saveContent(db, {
      title: 'fixture',
      path: '/legacy-target',
      body: 'body',
    });
    const release = queueRelease(db, [{ id: post.id, revision: 1 }], ['cf']);
    db.prepare("UPDATE jobs SET state='succeeded'").run();
    db.prepare("UPDATE releases SET state='built' WHERE id=?").run(
      release.releaseId,
    );
    const hooks = {
      build: async () => {
        throw Error('unexpected build');
      },
      deploy: async () => {
        remoteCalls++;
        throw Error('unexpected upload');
      },
      reconcile: async () => {
        remoteCalls++;
        return { state: 'unknown' };
      },
      remove: async () => {
        remoteCalls++;
        return { state: 'unknown' };
      },
    } as any;
    for (const state of ['unknown', 'verifying', 'succeeded']) {
      db.prepare('DELETE FROM cleanup_jobs').run();
      db.prepare('DELETE FROM deployments').run();
      db.prepare(
        'INSERT INTO deployments(id,release_id,target,generation,state,provider_id) VALUES(?,?,?,?,?,?)',
      ).run(
        'legacy-deployment',
        release.releaseId,
        'cf',
        release.generation,
        state,
        'provider-deployment',
      );
      if (state === 'succeeded')
        db.prepare(
          'INSERT INTO cleanup_jobs(id,deployment_id,release_id,target,updated_at) VALUES(?,?,?,?,?)',
        ).run(
          'cleanup',
          'legacy-deployment',
          release.releaseId,
          'cf',
          new Date().toISOString(),
        );
      await runWorkerOnce(db, {
        dataDir: root,
        targets: [{ ...target, projectName: 'replacement' }],
        hooks,
      });
      assert.equal(remoteCalls, 0, state);
      assert.equal(
        (
          db
            .prepare('SELECT count(*) n FROM deployment_target_bindings')
            .get() as any
        ).n,
        0,
      );
      const error =
        state === 'succeeded'
          ? (db.prepare('SELECT error FROM cleanup_jobs').get() as any).error
          : (db.prepare('SELECT error FROM deployments').get() as any).error;
      assert.match(error, /快照缺失|快照.*缺失/);
    }
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('完整备份的临时归档从创建起即为0600，不在生成期间暴露私密数据', async () => {
  const { readdirSync, statSync } = await import('node:fs');
  const { chmod } = await import('node:fs/promises');
  const { randomBytes } = await import('node:crypto');
  const { createFullBackup } = await import('../apps/server/src/archive.ts');
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-full-backup-mode-'));
  const db = openDb(join(root, 'blog.sqlite'));
  const modes: number[] = [];
  await mkdir(join(root, 'backups'));
  await chmod(join(root, 'backups'), 0o755);
  // Keep the real compressed write observable without relying on coalesced
  // platform-specific filesystem watch events.
  db.exec('CREATE TABLE backup_fixture(payload BLOB)');
  db.prepare('INSERT INTO backup_fixture VALUES(?)').run(
    randomBytes(2 * 1024 ** 2),
  );
  const monitor = setInterval(() => {
    for (const name of readdirSync(join(root, 'backups'))) {
      if (!name.endsWith('.partial')) continue;
      try {
        modes.push(statSync(join(root, 'backups', name)).mode & 0o777);
      } catch {}
    }
  }, 1);
  try {
    await createFullBackup(db, root);
    assert.ok(modes.length > 0, '观察到正在生成的临时归档');
    assert.ok(
      modes.every((mode) => mode === 0o600),
      JSON.stringify(modes),
    );
  } finally {
    clearInterval(monitor);
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('完整归档写完后权限失效只清理本次未登记输出，不留下孤立备份', async () => {
  const { readdirSync } = await import('node:fs');
  const { createFullBackup } = await import('../apps/server/src/archive.ts');
  const root = await mkdtemp(join(tmpdir(), 'sedge-review-backup-final-auth-'));
  const db = openDb(join(root, 'blog.sqlite'));
  let denied = false;
  try {
    await mkdir(join(root, 'backups'));
    await writeFile(join(root, 'backups', 'existing.txt'), 'existing');
    await assert.rejects(
      () =>
        createFullBackup(db, root, {
          owns: () => {
            const names = readdirSync(join(root, 'backups'));
            if (names.some((name) => name.endsWith('.tar.gz.json'))) {
              denied = true;
              return false;
            }
            return true;
          },
        }),
      /ownership lost/i,
    );
    assert.equal(denied, true);
    assert.equal(
      (db.prepare('SELECT count(*) n FROM backups').get() as any).n,
      0,
    );
    assert.deepEqual(readdirSync(join(root, 'backups')), ['existing.txt']);
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});

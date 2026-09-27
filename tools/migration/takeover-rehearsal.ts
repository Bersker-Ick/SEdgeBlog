/** Offline synthetic Node -> Go -> Node writer handoff and full restore drill. */
import assert from 'node:assert/strict';
import { createHash, randomBytes, randomUUID, scryptSync } from 'node:crypto';
import { mkdtemp, mkdir, writeFile, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { spawn } from 'node:child_process';

const repo = resolve(import.meta.dirname, '../..');
const output = resolve(
  process.argv[2] || '.local/evidence/migration-takeover.json',
);
const acceptance = JSON.parse(
  await readFile(
    join(repo, 'tests/fixtures/migration/takeover-acceptance.json'),
    'utf8',
  ),
);
assert.equal(acceptance.syntheticOnly, true);
const scratch = await mkdtemp(join(tmpdir(), 'sedge-takeover-rehearsal-'));
const data = join(scratch, 'data'),
  database = join(data, 'blog.sqlite');
const report: Record<string, unknown> = {
  schemaVersion: 1,
  syntheticOnly: true,
  startedAt: new Date().toISOString(),
  stages: [],
};
const stages = report.stages as Record<string, unknown>[];
const hash = (value: string | Uint8Array) =>
  createHash('sha256').update(value).digest('hex');
// Never inherit a real cloud, SMTP, AI, executor, storage, or database binding.
delete process.env.SNAPSHOT_INTERVAL_SECONDS;
for (const key of Object.keys(process.env))
  if (
    /^(SEDGE_|OSS_|COS_|AWS_|CF_|CLOUDFLARE_|EDGEONE_|TENCENT_|TRUST_PROXY|ALLOWED_ORIGINS|NODE_ENV)/.test(
      key,
    )
  )
    delete process.env[key];
Object.assign(process.env, {
  SEDGE_DATA_DIR: data,
  SEDGE_DB: database,
  SEDGE_CODE_ROOT: repo,
  SEDGE_ASSET_ROOT: join(data, 'assets'),
  SEDGE_SECURITY_KEYRING_FILE: join(scratch, 'keys', 'security.json'),
  SEDGE_STORAGE_SECRETS_FILE: join(scratch, 'keys', 'storage.json'),
  SEDGE_TEST_TAKEOVER_ROOT: scratch,
});
await mkdir(data, { recursive: true });
await mkdir(join(scratch, 'keys'));
await writeFile(
  join(scratch, 'synthetic-only.json'),
  JSON.stringify({
    schemaVersion: 1,
    syntheticOnly: true,
    purpose: 'migration-takeover',
  }),
);
await writeFile(
  process.env.SEDGE_SECURITY_KEYRING_FILE!,
  JSON.stringify({
    active: 'synthetic',
    keys: { synthetic: randomBytes(32).toString('base64') },
  }),
  { mode: 0o600 },
);
let db: any;
try {
  const { openDb } = await import('../../apps/server/src/db.ts');
  const { createApp } = await import('../../apps/server/src/app.ts');
  const { initAuthorization, resolveActor } =
    await import('../../apps/server/src/authorization.ts');
  const { saveContent, queueRelease, getContent, revisionOf } =
    await import('../../apps/server/src/content.ts');
  const { newSession, getSession } =
    await import('../../apps/server/src/auth.ts');
  const { sealSecret, openSecret } =
    await import('../../apps/server/src/security.ts');
  const { storageIdentity, getStoragePolicyConfig } =
    await import('../../apps/server/src/storage-policies.ts');
  const { assetStorageBinding, verifyAssetBackupFiles } =
    await import('../../apps/server/src/assets.ts');
  const { StorageConfigSchema } =
    await import('../../packages/contracts/src/index.ts');
  db = openDb(database);
  const username = 'synthetic-owner',
    accountId = randomUUID(),
    salt = randomBytes(16).toString('hex');
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    username,
    `scrypt:${salt}:${scryptSync('Synthetic-Only-Rehearsal-123!', salt, 64).toString('hex')}`,
  );
  db.prepare('INSERT INTO account_ids VALUES(?,?)').run(username, accountId);
  initAuthorization(db);
  createApp(db);
  // 演练必须先确认账号可解析成 actor，后续写入与授权都以此账号为准。
  resolveActor(db, username);
  const legacy = saveContent(db, {
    title: '合成旧文章',
    path: '/synthetic-legacy',
    body: '# 历史正文\r\n\r\n保留原始字节与修订。',
    tags: ['迁移'],
    commentEnabled: true,
  });
  const revised = saveContent(
    db,
    {
      ...legacy.content,
      title: '合成旧文章第二稿',
      body: legacy.content.body + '\r\n第二次保存。',
      baseRevision: 1,
    },
    legacy.id,
  );
  const release = queueRelease(
    db,
    [{ id: legacy.id, revision: 1 }],
    ['synthetic-target'],
  );
  const deploymentId = randomUUID();
  db.prepare(
    "INSERT INTO deployments(id,release_id,target,generation,state,error) VALUES(?,?,?,?,'unknown',?)",
  ).run(
    deploymentId,
    release.releaseId,
    'synthetic-target',
    release.generation,
    '合成未知结果：不代表已向任何平台提交',
  );
  const session = newSession(db, username, 'totp', 'synthetic-rehearsal');
  const secret = 'JBSWY3DPEHPK3PXP';
  const sealed = sealSecret(accountId, 'totp', secret);
  db.prepare('INSERT INTO account_totp VALUES(?,?,?,-1,?)').run(
    accountId,
    sealed.encrypted,
    sealed.keyId,
    new Date().toISOString(),
  );
  const policyId = randomUUID(),
    config = StorageConfigSchema.parse({
      prefix: '',
      publicBaseUrl: '/_media',
    });
  const identity = storageIdentity('local-bundle', config),
    binding = {
      policyId,
      policyRevision: 1,
      driver: 'local-bundle' as const,
      identity,
    };
  db.prepare('INSERT INTO storage_policies VALUES(?,?,?,1,1,?,?)').run(
    policyId,
    '合成随站素材',
    'local-bundle',
    JSON.stringify(['owner']),
    JSON.stringify(['pdf']),
  );
  db.prepare('INSERT INTO storage_policy_revisions VALUES(?,1,?,?,?)').run(
    policyId,
    JSON.stringify(config),
    identity,
    new Date().toISOString(),
  );
  const sourceId = randomUUID(),
    versionId = randomUUID(),
    fileId = randomUUID();
  const bytes = Buffer.from(
    '%PDF-1.4\n% synthetic migration fixture; no remote media\n%%EOF\n',
  );
  const assetPath = `sources/${sourceId}/original.pdf`,
    filePath = `versions/${versionId}/original.pdf`;
  for (const path of [assetPath, filePath]) {
    await mkdir(dirname(join(data, 'assets', path)), { recursive: true });
    await writeFile(join(data, 'assets', path), bytes);
  }
  const stamp = new Date().toISOString();
  db.prepare(
    "INSERT INTO asset_sources(id,account_id,name,mime,kind,size,sha256,path,scan_state,alt,group_name,created_at) VALUES(?,?,?,'application/pdf','pdf',?,?,?,'clean','','',?)",
  ).run(
    sourceId,
    accountId,
    'synthetic.pdf',
    bytes.length,
    hash(bytes),
    assetPath,
    stamp,
  );
  db.prepare(
    "INSERT INTO asset_versions(id,source_id,recipe,processor_version,identity,state,created_at) VALUES(?,?,?,'native-file-v1',?,'ready',?)",
  ).run(versionId, sourceId, '{}', hash(versionId), stamp);
  db.prepare(
    "INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,url,storage_id) VALUES(?,?,'original',?,'application/pdf',?,?,?,?)",
  ).run(
    fileId,
    versionId,
    filePath,
    bytes.length,
    hash(bytes),
    `/_media/${versionId}/original.pdf`,
    identity,
  );
  db.prepare("INSERT INTO asset_storage_bindings VALUES('version',?,?)").run(
    versionId,
    JSON.stringify(binding),
  );
  const capture = () => ({
    revisions: db
      .prepare('SELECT * FROM revisions WHERE content_id=? ORDER BY revision')
      .all(legacy.id),
    release: db
      .prepare('SELECT * FROM releases WHERE id=?')
      .get(release.releaseId),
    session: db
      .prepare('SELECT * FROM sessions WHERE token_hash=?')
      .get(session.tokenHash),
    sessionSecurity: db
      .prepare('SELECT * FROM session_security WHERE token_hash=?')
      .get(session.tokenHash),
    totp: db
      .prepare('SELECT * FROM account_totp WHERE account_id=?')
      .get(accountId),
    binding: db
      .prepare(
        "SELECT * FROM asset_storage_bindings WHERE entity_type='version' AND entity_id=?",
      )
      .get(versionId),
    storage: db
      .prepare('SELECT * FROM storage_policy_revisions WHERE policy_id=?')
      .get(policyId),
    themes: db.prepare('SELECT * FROM themes ORDER BY package_digest').all(),
    themeConfigs: db
      .prepare('SELECT * FROM theme_configs ORDER BY package_digest,revision')
      .all(),
    themeState: db.prepare('SELECT * FROM theme_state').get(),
    deployment: db
      .prepare('SELECT * FROM deployments WHERE id=?')
      .get(deploymentId),
  });
  const original = capture();
  const input = {
    accountId,
    username,
    legacyId: legacy.id,
    legacyRevision: revised.revision,
    releaseId: release.releaseId,
    deploymentId,
    sessionToken: session.token,
    csrf: session.csrfToken,
    totpSecret: secret,
    sourceId,
    versionId,
    fileId,
    assetPath,
    filePath,
    assetSHA256: hash(bytes),
    binding,
    original,
  };
  await writeFile(join(scratch, 'input.json'), JSON.stringify(input), {
    mode: 0o600,
  });
  db.pragma('wal_checkpoint(TRUNCATE)');
  db.close();
  db = null;
  stages.push({
    name: 'node-preparation-and-writer-close',
    passed: true,
    contents: 1,
    revisions: 2,
    selectedRevision: 1,
    deploymentState: 'unknown',
    themes: original.themes.length,
    assetSHA256: hash(bytes),
  });
  const subprocess = await new Promise<{ code: number | null; output: string }>(
    (done, reject) => {
      const child = spawn(
        'go',
        [
          'test',
          '-race',
          './internal/migrationtest',
          '-run',
          '^TestNodeTakeoverAndRestore$',
          '-count=1',
          '-timeout=180s',
          '-v',
        ],
        {
          cwd: join(repo, 'apps/core-go'),
          env: process.env,
          stdio: ['ignore', 'pipe', 'pipe'],
        },
      );
      let text = '';
      child.stdout.on('data', (b) => {
        text += b;
      });
      child.stderr.on('data', (b) => {
        text += b;
      });
      child.once('error', reject);
      child.once('close', (code) => done({ code, output: text }));
    },
  );
  if (subprocess.code !== 0)
    throw Error(`Go takeover/restore helper failed:\n${subprocess.output}`);
  const go = JSON.parse(
    await readFile(join(scratch, 'go-result.json'), 'utf8'),
  );
  stages.push({
    name: 'go-takeover-writes-backup-restore-and-writer-close',
    passed: true,
    ...go,
  });
  // The Go helper has exited: the original Node writer opens the same upgraded DB.
  db = openDb(database);
  createApp(db);
  const after = capture();
  assert.deepEqual(after, {
    ...original,
    revisions: [...original.revisions, after.revisions.at(-1)],
  });
  assert.equal(after.revisions.length, 3);
  assert.equal(getContent(db, legacy.id).revision, 3);
  assert.equal(revisionOf(db, legacy.id, 1).body, legacy.content.body);
  assert.equal(
    revisionOf(db, legacy.id, 3).body,
    'Go 接管后追加的第三稿；保留旧选定修订。',
  );
  assert.equal(getContent(db, legacy.id).publishedRevision, 1);
  assert.equal(
    getContent(db, go.newContentId).content.body,
    'Go 新增文章：数据库回退时必须保留。',
  );
  const comment = db
    .prepare('SELECT * FROM comments WHERE id=?')
    .get(go.commentId) as any;
  assert.equal(comment.body, 'Go 接管后新增的合成评论');
  assert.equal(comment.status, 'pending');
  assert(
    getSession(db, session.token),
    'Existing Node session failed after Go handoff',
  );
  assert.equal(
    openSecret(
      accountId,
      'totp',
      after.totp.encrypted_secret,
      after.totp.key_id,
    ),
    secret,
  );
  assert.deepEqual(assetStorageBinding(db, 'version', versionId), binding);
  assert.deepEqual(getStoragePolicyConfig(db, binding), config);
  await verifyAssetBackupFiles(db, join(data, 'assets'));
  const nodeContinued = saveContent(db, {
    title: 'Node 回退后继续写作',
    path: '/synthetic-node-resumed',
    body: '保留 Go 新数据后，原 Node 写入路径仍可用。',
  });
  assert.equal(getContent(db, nodeContinued.id).revision, 1);
  stages.push({
    name: 'original-node-reopen-read-and-write',
    passed: true,
    oldRevisionHashes: original.revisions.map((r: any) => hash(r.value)),
    frozenBundleSHA256: hash(original.release.bundle),
    retainedGoContent: true,
    retainedGoComment: true,
    sessionRetained: true,
    totpCiphertextRetained: true,
    selectedRevisionRetained: true,
    storageBindingRetained: true,
    themeSnapshotRetained: true,
    unknownDeploymentRetained: true,
    nodeWriteAfterRollback: true,
  });
  db.pragma('wal_checkpoint(TRUNCATE)');
  db.close();
  db = null;
  for (const check of acceptance.goRequiredChecks)
    assert.equal(go[check], true, `Missing Go acceptance check: ${check}`);
  for (const check of acceptance.nodeRequiredChecks)
    assert.equal(
      stages[2][check],
      true,
      `Missing Node acceptance check: ${check}`,
    );
  assert.equal(stages[0].revisions, acceptance.requiredInitialRevisionCount);
  assert.equal(go.newRevision, acceptance.requiredGoRevisionCount);
  assert.equal(stages[0].selectedRevision, acceptance.requiredSelectedRevision);
  assert.equal(stages[0].deploymentState, acceptance.requiredDeploymentState);
  report.passed = true;
  report.finishedAt = new Date().toISOString();
  report.boundary =
    '隔离合成数据；未启动云发布、邮件、AI 或执行器；完整备份不包含密钥和 Docker 镜像，恢复后保持安全锁。';
} catch (error) {
  report.passed = false;
  report.error = error instanceof Error ? error.message : String(error);
  process.exitCode = 1;
} finally {
  if (db) db.close();
  await mkdir(dirname(output), { recursive: true });
  await writeFile(output, JSON.stringify(report, null, 2) + '\n');
  await rm(scratch, { recursive: true, force: true });
}
console.log(
  JSON.stringify({
    passed: report.passed,
    report: output,
    stages: stages.length,
  }),
);

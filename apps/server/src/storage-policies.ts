import { randomUUID, createHash } from 'node:crypto';
import {
  StorageConfigSchema,
  StoragePolicyInputSchema,
  StoragePolicyPatchSchema,
  type StorageConfig,
  type StorageDriver,
  type StoragePolicyBinding,
  type StoragePolicyView,
  type StoragePolicyPage,
} from '@sedge/contracts';
import type { Db } from './db.ts';
import { authorize, can, type AccountActor } from './authorization.ts';
import { fail } from './errors.ts';
import {
  storageCredentialsAvailable,
  saveStorageCredentials,
  storageCredentialFingerprint,
} from './storage-secrets.ts';
import { validateStorageUrl } from './storage-network.ts';
type PolicyRow = {
  id: string;
  name: string;
  driver: StorageDriver;
  revision: number;
  enabled: number;
  allowed_roles: string;
  allowed_kinds: string;
};
const hash = (value: unknown) =>
  createHash('sha256').update(JSON.stringify(value)).digest('hex');
export function storageIdentity(driver: StorageDriver, config: StorageConfig) {
  // Preserve legacy OSS identity exactly, including configured endpoint spelling.
  return hash(
    driver === 'oss'
      ? [config.bucket, config.endpoint, config.prefix, config.publicBaseUrl]
      : [
          driver,
          config.bucket,
          config.region,
          config.endpoint,
          config.prefix,
          config.publicBaseUrl,
          config.forcePathStyle,
        ],
  );
}
export function validateStorageConfig(
  driver: StorageDriver,
  value: StorageConfig,
): StorageConfig {
  const config = StorageConfigSchema.parse(value);
  if (driver === 'local-bundle')
    return StorageConfigSchema.parse({ prefix: '', publicBaseUrl: '/_media' });
  if (
    !/^[a-zA-Z0-9][a-zA-Z0-9.-]{0,199}$/.test(config.bucket) ||
    !/^[a-zA-Z0-9-]*$/.test(config.region)
  )
    fail(400, 'STORAGE_CONFIG', '请填写有效的存储桶和地域');
  if (!/^[-\w/]+$/.test(config.prefix) || config.prefix.includes('//'))
    fail(
      400,
      'STORAGE_PREFIX',
      '对象前缀只能包含字母、数字、下划线、短横线和目录分隔符',
    );
  config.prefix = config.prefix.replace(/^\/+|\/+$/g, '');
  if (!config.prefix) fail(400, 'STORAGE_PREFIX', '请设置非空对象前缀');
  if (driver === 'cos' && !config.region)
    fail(400, 'STORAGE_CONFIG', 'COS 需要地域');
  if (!config.endpoint)
    config.endpoint =
      driver === 'cos'
        ? `https://${config.bucket}.cos.${config.region}.myqcloud.com`
        : driver === 's3' && config.region
          ? `https://s3.${config.region}.amazonaws.com`
          : '';
  if (driver === 'oss' && !config.endpoint.includes('://'))
    config.endpoint = `https://${config.endpoint}`;
  validateStorageUrl(config.endpoint, driver === 's3');
  const publicUrl = validateStorageUrl(config.publicBaseUrl, false, true),
    admin = new URL(process.env.SEDGE_ADMIN_ORIGIN || 'http://localhost:3000');
  if (publicUrl.hostname === admin.hostname)
    fail(400, 'STORAGE_ORIGIN', '媒体需要使用独立于后台的 HTTPS 来源');
  config.publicBaseUrl = config.publicBaseUrl.replace(/\/+$/g, '');
  if (
    config.credentialRef &&
    !/^(?:env:(?:legacy-oss|[A-Z][A-Z0-9_]{0,79})|file:[a-f0-9-]{36})$/.test(
      config.credentialRef,
    )
  )
    fail(400, 'STORAGE_CREDENTIAL_REF', '存储凭据引用无效');
  return config;
}
export function initStoragePolicies(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS storage_policies(id TEXT PRIMARY KEY,name TEXT NOT NULL,driver TEXT NOT NULL,revision INTEGER NOT NULL,enabled INTEGER NOT NULL,allowed_roles TEXT NOT NULL,allowed_kinds TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS storage_policy_revisions(policy_id TEXT NOT NULL REFERENCES storage_policies(id),revision INTEGER NOT NULL,config TEXT NOT NULL,identity TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(policy_id,revision));
 CREATE TABLE IF NOT EXISTS storage_policy_state(id INTEGER PRIMARY KEY CHECK(id=1),default_policy_id TEXT REFERENCES storage_policies(id));
 CREATE TABLE IF NOT EXISTS storage_policy_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));
 CREATE TABLE IF NOT EXISTS storage_policy_capabilities(policy_id TEXT NOT NULL,revision INTEGER NOT NULL,identity TEXT NOT NULL,credential_fingerprint TEXT NOT NULL,verified_at TEXT NOT NULL,PRIMARY KEY(policy_id,revision));
 CREATE TABLE IF NOT EXISTS storage_policy_probes(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,binding TEXT NOT NULL,object_key TEXT NOT NULL,expected TEXT NOT NULL,state TEXT NOT NULL,result TEXT,checkpoint TEXT,credential_fingerprint TEXT,lease_until INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(actor_id,operation_id));`);
  db.transaction(() => {
    const config = StorageConfigSchema.parse({
      bucket: process.env.OSS_BUCKET || 'kai-p',
      region: process.env.OSS_REGION || '',
      endpoint:
        process.env.OSS_ENDPOINT || 'https://oss-accelerate.aliyuncs.com',
      publicBaseUrl: (
        process.env.OSS_PUBLIC_URL || 'https://img.kai233.top'
      ).replace(/\/$/, ''),
      prefix: (process.env.OSS_PREFIX || 'sorkai').replace(/^\/+|\/+$/g, ''),
      credentialRef: 'env:legacy-oss',
    });
    db.prepare(
      'INSERT OR IGNORE INTO storage_policies VALUES(?,?,?,?,?,?,?)',
    ).run(
      'legacy-oss',
      '原有 OSS',
      'oss',
      1,
      1,
      JSON.stringify(['owner', 'admin', 'editor', 'author']),
      JSON.stringify(['image', 'audio', 'video', 'pdf']),
    );
    db.prepare(
      'INSERT OR IGNORE INTO storage_policy_revisions VALUES(?,?,?,?,?)',
    ).run(
      'legacy-oss',
      1,
      JSON.stringify(config),
      storageIdentity('oss', config),
      new Date().toISOString(),
    );
    db.prepare('INSERT OR IGNORE INTO storage_policy_state VALUES(1,?)').run(
      'legacy-oss',
    );
  })();
}
function row(db: Db, id: string): PolicyRow {
  const p = db
    .prepare('SELECT * FROM storage_policies WHERE id=?')
    .get(id) as PolicyRow;
  if (!p) fail(404, 'STORAGE_NOT_FOUND', '存储位置不存在');
  return p;
}
function bindingFor(
  db: Db,
  p: PolicyRow,
  revision = p.revision,
): StoragePolicyBinding {
  const r = db
    .prepare(
      'SELECT identity FROM storage_policy_revisions WHERE policy_id=? AND revision=?',
    )
    .get(p.id, revision) as any;
  if (!r) fail(409, 'STORAGE_REVISION', '存储修订不存在');
  return {
    policyId: p.id,
    policyRevision: revision,
    driver: p.driver,
    identity: r.identity,
  };
}
export function legacyStorageBinding(db: Db) {
  return bindingFor(db, row(db, 'legacy-oss'), 1);
}
export function getStoragePolicyConfig(
  db: Db,
  binding: StoragePolicyBinding,
): StorageConfig {
  const p = row(db, binding.policyId),
    r = db
      .prepare(
        'SELECT * FROM storage_policy_revisions WHERE policy_id=? AND revision=?',
      )
      .get(binding.policyId, binding.policyRevision) as any;
  if (!r || p.driver !== binding.driver || r.identity !== binding.identity)
    fail(409, 'STORAGE_BINDING_CHANGED', '素材存储绑定不一致，请核对后重试');
  return StorageConfigSchema.parse(JSON.parse(r.config));
}
export function authorizeStorageBinding(
  db: Db,
  actor: AccountActor,
  binding: StoragePolicyBinding,
  kind?: string,
  options?: { forProbe?: boolean },
) {
  authorize(db, actor, 'media.write');
  const p = row(db, binding.policyId);
  getStoragePolicyConfig(db, binding);
  if (kind && !JSON.parse(p.allowed_kinds).includes(kind))
    fail(403, 'STORAGE_KIND', '此存储位置不接受当前素材类型');
  if (!p.enabled || !JSON.parse(p.allowed_roles).includes(actor.role))
    fail(403, 'STORAGE_UNAVAILABLE', '当前账号不能使用此存储位置');
  if (!options?.forProbe) assertStorageWriteCapability(db, binding);
}
export function selectStoragePolicy(
  db: Db,
  actor: AccountActor,
  policyId?: string,
  kind?: string,
  options?: { forProbe?: boolean },
): StoragePolicyBinding {
  const id =
    policyId ||
    (
      db
        .prepare(
          'SELECT default_policy_id FROM storage_policy_state WHERE id=1',
        )
        .get() as any
    )?.default_policy_id;
  if (!id) fail(409, 'STORAGE_DEFAULT_REQUIRED', '请管理员先设置默认存储位置');
  const p = row(db, id),
    binding = bindingFor(db, p);
  authorizeStorageBinding(db, actor, binding, kind, options);
  if (kind && !JSON.parse(p.allowed_kinds).includes(kind))
    fail(403, 'STORAGE_KIND', '此存储位置不接受当前素材类型');
  if (
    p.id !== 'legacy-oss' &&
    p.driver !== 'local-bundle' &&
    !storageCredentialsAvailable(
      db,
      getStoragePolicyConfig(db, binding).credentialRef,
    )
  )
    fail(503, 'STORAGE_SECRET_UNAVAILABLE', '存储凭据不可用，请管理员重新绑定');
  return binding;
}
function view(db: Db, actor: AccountActor, p: PolicyRow): StoragePolicyView {
  const config = getStoragePolicyConfig(db, bindingFor(db, p)),
    configured =
      p.driver === 'local-bundle' ||
      storageCredentialsAvailable(db, config.credentialRef);
  return {
    id: p.id,
    name: p.name,
    driver: p.driver,
    revision: p.revision,
    enabled: !!p.enabled,
    isDefault:
      (
        db
          .prepare(
            'SELECT default_policy_id FROM storage_policy_state WHERE id=1',
          )
          .get() as any
      )?.default_policy_id === p.id,
    allowedRoles: JSON.parse(p.allowed_roles),
    allowedKinds: JSON.parse(p.allowed_kinds),
    credentialsConfigured: configured,
    ...(can(db, actor, 'storage.manage') ? { config } : {}),
    requiresWriteProbe:
      p.driver === 's3' &&
      !storageWriteCapabilityAvailable(db, bindingFor(db, p)),
    canUse:
      !!p.enabled &&
      configured &&
      JSON.parse(p.allowed_roles).includes(actor.role) &&
      storageWriteCapabilityAvailable(db, bindingFor(db, p)),
  };
}
export function storagePolicyPage(
  db: Db,
  actor: AccountActor,
): StoragePolicyPage {
  authorize(db, actor, 'media.write');
  return {
    items: (
      db
        .prepare('SELECT * FROM storage_policies ORDER BY rowid')
        .all() as PolicyRow[]
    ).map((p) => view(db, actor, p)),
    defaultPolicyId:
      (
        db
          .prepare(
            'SELECT default_policy_id FROM storage_policy_state WHERE id=1',
          )
          .get() as any
      )?.default_policy_id || null,
    canManage: can(db, actor, 'storage.manage'),
  };
}
function mutation(
  db: Db,
  actor: AccountActor,
  operationId: string,
  request: unknown,
  write: () => string,
): StoragePolicyView {
  authorize(db, actor, 'storage.manage');
  return db.transaction(() => {
    const requestHash = hash(request),
      prior = db
        .prepare(
          'SELECT * FROM storage_policy_operations WHERE actor_id=? AND operation_id=?',
        )
        .get(actor.accountId, operationId) as any;
    if (prior) {
      if (prior.request_hash !== requestHash)
        fail(409, 'OPERATION_CONFLICT', '操作编号已用于不同请求');
      return view(db, actor, row(db, prior.result));
    }
    const id = write();
    db.prepare('INSERT INTO storage_policy_operations VALUES(?,?,?,?)').run(
      actor.accountId,
      operationId,
      requestHash,
      id,
    );
    return view(db, actor, row(db, id));
  })();
}
export function createStoragePolicy(db: Db, actor: AccountActor, raw: unknown) {
  const input = StoragePolicyInputSchema.parse(raw);
  return mutation(db, actor, input.operationId, ['create', input], () => {
    const config = validateStorageConfig(input.driver, input.config);
    if (input.driver !== 'local-bundle' && input.credentials)
      config.credentialRef = saveStorageCredentials(db, input.credentials);
    if (
      input.driver !== 'local-bundle' &&
      !storageCredentialsAvailable(db, config.credentialRef)
    )
      fail(
        400,
        'STORAGE_CREDENTIALS',
        '请填写凭据或选择已配置的服务端凭据引用',
      );
    const id = randomUUID();
    db.prepare('INSERT INTO storage_policies VALUES(?,?,?,?,?,?,?)').run(
      id,
      input.name,
      input.driver,
      1,
      +input.enabled,
      JSON.stringify([...new Set(input.allowedRoles)]),
      JSON.stringify([...new Set(input.allowedKinds)]),
    );
    db.prepare('INSERT INTO storage_policy_revisions VALUES(?,?,?,?,?)').run(
      id,
      1,
      JSON.stringify(config),
      storageIdentity(input.driver, config),
      new Date().toISOString(),
    );
    return id;
  });
}
export function patchStoragePolicy(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  const input = StoragePolicyPatchSchema.parse(raw);
  return mutation(db, actor, input.operationId, ['patch', id, input], () => {
    const p = row(db, id);
    if (p.revision !== input.baseRevision)
      fail(409, 'STORAGE_REVISION', '存储位置已更新，请刷新后重试');
    const config = validateStorageConfig(p.driver, input.config),
      old = getStoragePolicyConfig(db, bindingFor(db, p));
    if (!config.credentialRef && p.driver !== 'local-bundle')
      config.credentialRef = old.credentialRef;
    if (input.credentials && p.driver !== 'local-bundle')
      config.credentialRef = saveStorageCredentials(db, input.credentials);
    if (
      p.driver !== 'local-bundle' &&
      input.enabled &&
      !storageCredentialsAvailable(db, config.credentialRef)
    )
      fail(400, 'STORAGE_CREDENTIALS', '请先重新绑定存储凭据');
    const revision = p.revision + 1;
    db.prepare(
      'UPDATE storage_policies SET name=?,revision=?,enabled=?,allowed_roles=?,allowed_kinds=? WHERE id=?',
    ).run(
      input.name,
      revision,
      +input.enabled,
      JSON.stringify([...new Set(input.allowedRoles)]),
      JSON.stringify([...new Set(input.allowedKinds)]),
      id,
    );
    db.prepare('INSERT INTO storage_policy_revisions VALUES(?,?,?,?,?)').run(
      id,
      revision,
      JSON.stringify(config),
      storageIdentity(p.driver, config),
      new Date().toISOString(),
    );
    return id;
  });
}
export function defaultStoragePolicy(
  db: Db,
  actor: AccountActor,
  id: string,
  input: { operationId: string; baseRevision: number },
) {
  return mutation(db, actor, input.operationId, ['default', id, input], () => {
    const p = row(db, id);
    if (p.revision !== input.baseRevision)
      fail(409, 'STORAGE_REVISION', '存储位置已更新，请刷新后重试');
    selectStoragePolicy(db, actor, id);
    db.prepare(
      'UPDATE storage_policy_state SET default_policy_id=? WHERE id=1',
    ).run(id);
    return id;
  });
}

export function storageWriteCapabilityAvailable(
  db: Db,
  binding: StoragePolicyBinding,
): boolean {
  if (binding.driver !== 's3') return true;
  try {
    const config = getStoragePolicyConfig(db, binding),
      proof = db
        .prepare(
          'SELECT * FROM storage_policy_capabilities WHERE policy_id=? AND revision=?',
        )
        .get(binding.policyId, binding.policyRevision) as any;
    return (
      !!proof &&
      proof.identity === binding.identity &&
      proof.credential_fingerprint ===
        storageCredentialFingerprint(db, config.credentialRef)
    );
  } catch {
    return false;
  }
}
export function assertStorageWriteCapability(
  db: Db,
  binding: StoragePolicyBinding,
) {
  if (!storageWriteCapabilityAvailable(db, binding))
    fail(409, 'STORAGE_PROBE_REQUIRED', '此存储位置需要管理员先完成写入测试');
}
export function recordStorageWriteCapability(
  db: Db,
  binding: StoragePolicyBinding,
  verifiedFingerprint?: string,
) {
  const config = getStoragePolicyConfig(db, binding),
    current = storageCredentialFingerprint(db, config.credentialRef);
  if (verifiedFingerprint && verifiedFingerprint !== current)
    fail(409, 'STORAGE_CREDENTIALS_CHANGED', '凭据已更新，请重新完成写入测试');
  db.prepare(
    'INSERT OR REPLACE INTO storage_policy_capabilities VALUES(?,?,?,?,?)',
  ).run(
    binding.policyId,
    binding.policyRevision,
    binding.identity,
    current,
    new Date().toISOString(),
  );
}

/** Restoring application data never re-enables an external writer or certifies a cloud cleanup. */
export function resetStoragePoliciesAfterRestore(db: Db) {
  initStoragePolicies(db);
  db.transaction(() => {
    db.prepare(
      "UPDATE storage_policies SET enabled=0 WHERE driver!='local-bundle'",
    ).run();
    db.prepare('DELETE FROM storage_policy_capabilities').run();
    db.prepare(
      "UPDATE storage_policy_probes SET state='cleanup',lease_until=0,result=? WHERE state!='completed'",
    ).run(
      JSON.stringify({
        ok: false,
        message: '备份恢复后需核对探针对象与分片，并确认清理结果',
        retrySameOperation: true,
      }),
    );
  })();
}

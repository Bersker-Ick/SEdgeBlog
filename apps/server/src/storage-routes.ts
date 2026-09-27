import type { Hono } from 'hono';
import { StorageDefaultInputSchema as DefaultInput, StorageProbeInputSchema as ProbeInput } from '@sedge/contracts';
import { randomUUID, createHash } from 'node:crypto';
import { mkdtemp, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { Db } from './db.ts';
import { requestActor, authorize, type AccountActor } from './authorization.ts';
import { requireStepUp } from './security.ts';
import {
  storagePolicyPage,
  createStoragePolicy,
  patchStoragePolicy,
  defaultStoragePolicy,
  selectStoragePolicy,
  authorizeStorageBinding,
  recordStorageWriteCapability,
} from './storage-policies.ts';
import { storageAdapter, AssetWriteConflict } from './asset-storage.ts';
import { storageCredentialFingerprint } from './storage-secrets.ts';
import { getStoragePolicyConfig } from './storage-policies.ts';
import { fail } from './errors.ts';
const probeBytes = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAACXBIWXMAAAPoAAAD6AG1e1JrAAAAEklEQVQImWPQiFqlEbWKAUIBAB7WBLFk2KfyAAAAAElFTkSuQmCC',
  'base64',
);
export function storageProbeBytes() {
  return Buffer.from(probeBytes);
}
const digest = (value: unknown) =>
  createHash('sha256').update(JSON.stringify(value)).digest('hex');
export async function probeStoragePolicy(
  db: Db,
  actor: AccountActor,
  id: string,
  raw: unknown,
) {
  const input = ProbeInput.parse(raw);
  authorize(db, actor, 'storage.manage');
  const selected = selectStoragePolicy(db, actor, id, undefined, {
      forProbe: true,
    }),
    requestHash = digest([id, input]);
  if (selected.driver === 'local-bundle')
    return { ok: true, message: '本地素材随站点发布，无需连接远端存储' };
  const record = db.transaction(() => {
    const prior = db
      .prepare(
        'SELECT * FROM storage_policy_probes WHERE actor_id=? AND operation_id=?',
      )
      .get(actor.accountId, input.operationId) as any;
    if (prior) {
      if (prior.request_hash !== requestHash)
        fail(409, 'OPERATION_CONFLICT', '操作编号已用于不同请求');
      authorizeStorageBinding(db, actor, JSON.parse(prior.binding), undefined, {
        forProbe: true,
      });
      if (prior.state === 'completed') return prior;
      if (prior.lease_until > Date.now())
        fail(409, 'STORAGE_PROBE_RUNNING', '此检查仍在进行，请稍后查看');
    } else {
      const config = storageAdapter(db, selected, { forProbe: true }),
        objectKey = `${config.prefix}/.sedge-probes/${randomUUID()}.png`,
        expected = {
          owner: `storage-probe:${actor.accountId}:${input.operationId}`,
          sha256: createHash('sha256').update(probeBytes).digest('hex'),
          size: probeBytes.length,
          mime: 'image/png',
        };
      db.prepare(
        'INSERT INTO storage_policy_probes(actor_id,operation_id,request_hash,binding,object_key,expected,state,credential_fingerprint) VALUES(?,?,?,?,?,?,?,?)',
      ).run(
        actor.accountId,
        input.operationId,
        requestHash,
        JSON.stringify(selected),
        objectKey,
        JSON.stringify(expected),
        'reserved',
        storageCredentialFingerprint(
          db,
          getStoragePolicyConfig(db, selected).credentialRef,
        ),
      );
    }
    db.prepare(
      'UPDATE storage_policy_probes SET lease_until=? WHERE actor_id=? AND operation_id=?',
    ).run(Date.now() + 180000, actor.accountId, input.operationId);
    return db
      .prepare(
        'SELECT * FROM storage_policy_probes WHERE actor_id=? AND operation_id=?',
      )
      .get(actor.accountId, input.operationId) as any;
  })();
  if (record.state === 'completed') {
    const original = JSON.parse(record.binding);
    if (
      original.policyRevision !== selected.policyRevision ||
      record.credential_fingerprint !==
        storageCredentialFingerprint(
          db,
          getStoragePolicyConfig(db, selected).credentialRef,
        )
    )
      return { ok: false, message: '存储配置或凭据已更新，请开始新的检查' };
    return JSON.parse(record.result);
  }
  const binding = JSON.parse(record.binding),
    expected = JSON.parse(record.expected),
    storage = storageAdapter(db, binding, { forProbe: true });
  const reauthorize = () => {
    authorize(db, actor, 'storage.manage');
    authorizeStorageBinding(db, actor, binding, undefined, { forProbe: true });
  };
  let result = {
      ok: true,
      message:
        input.mode === 'read'
          ? '存储读取检查通过'
          : '探针上传、内容核对与交付检查通过，探针已清理',
    },
    temporary: string | undefined;
  let cleanupRequired = record.state === 'cleanup';
  try {
    reauthorize();
    await storage.check();
    if (input.mode === 'write') {
      if (record.state !== 'cleanup') {
        temporary = await mkdtemp(join(tmpdir(), 'sedge-storage-probe-'));
        const path = join(temporary, 'probe.png');
        await writeFile(path, probeBytes, { mode: 0o600 });
        if (!(await storage.inspect(record.object_key, expected))) {
          reauthorize();
          await storage.write(
            record.object_key,
            path,
            expected,
            record.checkpoint ? JSON.parse(record.checkpoint) : undefined,
            async (checkpoint) => {
              reauthorize();
              db.prepare(
                'UPDATE storage_policy_probes SET checkpoint=?,lease_until=? WHERE actor_id=? AND operation_id=?',
              ).run(
                JSON.stringify(checkpoint),
                Date.now() + 180000,
                actor.accountId,
                input.operationId,
              );
            },
          );
        }
        reauthorize();
        if (!(await storage.inspect(record.object_key, expected)))
          throw Error('探针内容尚未确认');
        cleanupRequired = true;
        if (binding.driver === 's3') {
          reauthorize();
          await storage.abortOwnedUpload(
            record.object_key,
            expected,
            record.checkpoint ? JSON.parse(record.checkpoint) : undefined,
          );
          let rejected = false;
          try {
            reauthorize();
            await storage.write(
              record.object_key,
              path,
              expected,
              undefined,
              async (cp) => {
                reauthorize();
                db.prepare(
                  'UPDATE storage_policy_probes SET checkpoint=? WHERE actor_id=? AND operation_id=?',
                ).run(JSON.stringify(cp), actor.accountId, input.operationId);
              },
            );
          } catch (e) {
            if (e instanceof AssetWriteConflict) rejected = true;
            else throw e;
          }
          if (
            !rejected ||
            !(await storage.inspect(record.object_key, expected))
          )
            throw Error('存储未提供所需条件写入能力');
        }
        await storage.verifyDelivery(
          `${storage.publicUrl}/${record.object_key}`,
          expected,
          false,
        );
      }
    }
  } catch {
    result = {
      ok: false,
      message: '检查未通过，请核对存储权限、媒体域名和响应设置后重试',
    };
    cleanupRequired = input.mode === 'write';
  } finally {
    if (temporary) await rm(temporary, { recursive: true, force: true });
    if (cleanupRequired) {
      db.prepare(
        "UPDATE storage_policy_probes SET state='cleanup',result=? WHERE actor_id=? AND operation_id=?",
      ).run(JSON.stringify(result), actor.accountId, input.operationId);
      try {
        reauthorize();
        await storage.removeOwned(record.object_key, expected);
        const current = db
          .prepare(
            'SELECT checkpoint FROM storage_policy_probes WHERE actor_id=? AND operation_id=?',
          )
          .get(actor.accountId, input.operationId) as any;
        reauthorize();
        await storage.abortOwnedUpload(
          record.object_key,
          expected,
          current?.checkpoint ? JSON.parse(current.checkpoint) : undefined,
        );
      } catch {
        db.prepare(
          'UPDATE storage_policy_probes SET lease_until=0 WHERE actor_id=? AND operation_id=?',
        ).run(actor.accountId, input.operationId);
        // 释放租约后必须立刻把“清理未完成”回给调用方，其余收尾逻辑不再执行；
        // 此处 try 的异常已被上层 catch 转成 result，不会被这个 return 吞掉。
        // 改写成 result 赋值会让下面的“续接 cleanup”分支覆盖这条回执，属行为变更。
        // eslint-disable-next-line no-unsafe-finally
        return {
          ok: false,
          message: '探针清理尚未完成，请使用相同操作重试核对',
          retrySameOperation: true,
        };
      }
      // Resume cleanup without repeating a successful/failed write test.
      if (record.state === 'cleanup' && record.result)
        result = JSON.parse(record.result);
    }
  }
  reauthorize();
  if (input.mode === 'write' && result.ok) {
    try {
      recordStorageWriteCapability(db, binding, record.credential_fingerprint);
    } catch {
      result = { ok: false, message: '凭据已更新，请重新完成写入测试' };
    }
  }
  db.prepare(
    "UPDATE storage_policy_probes SET state='completed',result=?,lease_until=0 WHERE actor_id=? AND operation_id=?",
  ).run(JSON.stringify(result), actor.accountId, input.operationId);
  return result;
}
export function registerStorageRoutes(app: Hono<any>, db: Db) {
  const actor = (c: any) => requestActor(db, c.get('session'));
  const manager = (c: any) => {
    const who = actor(c);
    authorize(db, who, 'storage.manage');
    requireStepUp(db, c.get('session'));
    return who;
  };
  app.get('/api/admin/storage-policies', (c) =>
    c.json({ data: storagePolicyPage(db, actor(c)) }),
  );
  app.post('/api/admin/storage-policies', async (c) => {
    const input = await c.req.json();
    const who = manager(c);
    return c.json({ data: createStoragePolicy(db, who, input) }, 201);
  });
  app.patch('/api/admin/storage-policies/:id', async (c) => {
    const input = await c.req.json();
    const who = manager(c);
    return c.json({
      data: patchStoragePolicy(db, who, c.req.param('id'), input),
    });
  });
  app.post('/api/admin/storage-policies/:id/default', async (c) => {
    const input = await c.req.json();
    const who = manager(c);
    return c.json({
      data: defaultStoragePolicy(
        db,
        who,
        c.req.param('id'),
        DefaultInput.parse(input),
      ),
    });
  });
  app.post('/api/admin/storage-policies/:id/probe', async (c) => {
    const input = await c.req.json();
    const who = manager(c);
    return c.json({
      data: await probeStoragePolicy(db, who, c.req.param('id'), input),
    });
  });
}

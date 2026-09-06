import { createHash } from 'node:crypto';
import { resolve } from 'node:path';
import { ossClient } from './media.ts';
import { fail } from './errors.ts';
export interface AssetObject {
  owner: string;
  sha256: string;
  size: number;
  mime: string;
}
export interface AssetStorage {
  identity: string;
  prefix: string;
  publicUrl: string;
  inspect(key: string, expected: AssetObject): Promise<boolean>;
  write(
    key: string,
    path: string,
    expected: AssetObject,
    checkpoint: unknown,
    onCheckpoint: (value: unknown) => Promise<void>,
  ): Promise<void>;
  verifyDelivery(
    url: string,
    expected: AssetObject,
    download: boolean,
  ): Promise<void>;
}
export class AssetObjectMismatch extends Error {}
export class AssetDeliveryError extends Error {}
export class AssetWriteConflict extends AssetObjectMismatch {}
export function assetStorage(): AssetStorage {
  const client = ossClient(),
    prefix = (process.env.OSS_PREFIX || 'sorkai').replace(/^\/+|\/+$/g, ''),
    publicUrl = (
      process.env.OSS_PUBLIC_URL || 'https://img.kai233.top'
    ).replace(/\/$/, '');
  let origin: URL;
  try {
    origin = new URL(publicUrl);
  } catch {
    fail(503, 'ASSET_STORAGE', '素材存储地址配置无效');
  }
  const admin = new URL(
    process.env.SEDGE_ADMIN_ORIGIN || 'http://localhost:3000',
  );
  if (
    origin.protocol !== 'https:' ||
    origin.username ||
    origin.password ||
    origin.search ||
    origin.hash ||
    origin.hostname === admin.hostname ||
    !/^[-\w/]+$/.test(prefix) ||
    prefix.includes('//')
  )
    fail(503, 'ASSET_STORAGE', '素材必须使用独立的 HTTPS 媒体来源');
  return {
    identity: createHash('sha256')
      .update(
        JSON.stringify([
          process.env.OSS_BUCKET || 'kai-p',
          process.env.OSS_ENDPOINT || 'https://oss-accelerate.aliyuncs.com',
          prefix,
          publicUrl,
        ]),
      )
      .digest('hex'),
    prefix,
    publicUrl,
    async inspect(key, expected) {
      let head;
      try {
        head = await client.head(key);
      } catch (e) {
        if ((e as any)?.code === 'NoSuchKey') return false;
        throw Error('素材状态暂时无法核对');
      }
      const headers = head.res.headers as Record<string, string>;
      if (
        headers['x-oss-meta-sedgeblog'] !== expected.owner ||
        headers['x-oss-meta-sha256'] !== expected.sha256 ||
        Number(headers['content-length']) !== expected.size ||
        headers['content-type']?.split(';')[0] !== expected.mime
      )
        throw new AssetObjectMismatch('远端素材归属或类型不一致，不能覆盖');
      const object = await client.getStream(key),
        hash = createHash('sha256');
      let total = 0;
      for await (const data of object.stream) {
        total += data.length;
        if (total > expected.size) {
          object.stream.destroy();
          throw new AssetObjectMismatch('远端素材大小不一致');
        }
        hash.update(data);
      }
      if (total !== expected.size || hash.digest('hex') !== expected.sha256)
        throw new AssetObjectMismatch('远端素材摘要不一致');
      return true;
    },
    async write(key, path, expected, checkpoint, onCheckpoint) {
      await client.multipartUpload(key, resolve(path), {
        partSize: 5 * 1024 * 1024,
        parallel: 1,
        mime: expected.mime,
        checkpoint: checkpoint as any,
        headers: {
          'x-oss-forbid-overwrite': 'true',
          'Cache-Control': 'public, max-age=31536000, immutable',
          'Content-Type': expected.mime,
          'X-Content-Type-Options': 'nosniff',
          ...(expected.mime === 'application/pdf'
            ? { 'Content-Disposition': 'attachment; filename="document.pdf"' }
            : {}),
          'x-oss-meta-sedgeblog': expected.owner,
          'x-oss-meta-sha256': expected.sha256,
        },
        progress: async (_percentage, value) => {
          if (value !== undefined) await onCheckpoint(value);
        },
      });
    },
    async verifyDelivery(url, expected, download) {
      const response = await fetch(url, {
        method: 'HEAD',
        redirect: 'error',
        signal: AbortSignal.timeout(10000),
        headers: { accept: '*/*' },
        credentials: 'omit',
      });
      if (
        !response.ok ||
        response.headers.get('content-type')?.split(';')[0] !== expected.mime ||
        response.headers.get('x-content-type-options')?.toLowerCase() !==
          'nosniff' ||
        (download &&
          !/^attachment(?:;|$)/i.test(
            response.headers.get('content-disposition') || '',
          ))
      )
        throw new AssetDeliveryError(
          '媒体来源的下载响应尚未通过检查，请联系管理员核对类型和下载设置',
        );
    },
  };
}

// Policy-bound tasks never consult the current default or current environment location.
export function storageAdapter(
  db: import('./db.ts').Db,
  binding: import('@sedge/contracts').StoragePolicyBinding,
  options?: { forProbe?: boolean },
): import('./storage-object-driver.ts').ManagedAssetStorage {
  const config = getStoragePolicyConfig(db, binding);
  if (!options?.forProbe) assertStorageWriteCapability(db, binding);
  if (binding.driver === 'local-bundle')
    fail(409, 'LOCAL_DELIVERY', '本地素材由站点构建交付');
  const adapter = objectStorage(
    binding.identity,
    config.prefix,
    config.publicBaseUrl,
    cloudDriver(
      binding.driver,
      config,
      storageCredentials(db, config.credentialRef),
    ),
  );
  if (binding.driver === 'oss') {
    const write = adapter.write.bind(adapter);
    adapter.write = async (key, path, expected, checkpoint, onCheckpoint) => {
      const old = checkpoint as any;
      if (
        old &&
        old.version === undefined &&
        typeof old.uploadId === 'string' &&
        Array.isArray(old.doneParts)
      ) {
        if (
          old.name !== key ||
          old.fileSize !== expected.size ||
          old.partSize !== 5 * 1024 * 1024
        )
          throw new AssetObjectMismatch('原续传记录与素材绑定不一致');
        checkpoint = {
          version: 1,
          identity: binding.identity,
          key,
          sha256: expected.sha256,
          size: expected.size,
          uploadId: old.uploadId,
          parts: [...old.doneParts].sort((a, b) => a.number - b.number),
        };
        await onCheckpoint(checkpoint);
      }
      return write(key, path, expected, checkpoint, onCheckpoint);
    };
  }
  return adapter;
}
import {
  getStoragePolicyConfig,
  assertStorageWriteCapability,
} from './storage-policies.ts';
import { storageCredentials } from './storage-secrets.ts';
import { objectStorage } from './storage-object-driver.ts';
import { cloudDriver } from './storage-cloud-drivers.ts';

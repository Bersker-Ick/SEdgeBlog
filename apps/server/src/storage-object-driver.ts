import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import type { Readable } from 'node:stream';
import {
  AssetObjectMismatch,
  AssetDeliveryError,
  type AssetObject,
  type AssetStorage,
} from './asset-storage.ts';
import { deliveryRequest } from './storage-network.ts';
export interface ObjectDriver {
  head(key: string): Promise<{
    owner: string;
    sha256: string;
    size: number;
    mime: string;
  } | null>;
  get(key: string): Promise<Readable>;
  initiate(key: string, expected: AssetObject): Promise<string>;
  part(
    key: string,
    uploadId: string,
    number: number,
    body: Readable,
    size: number,
  ): Promise<string>;
  complete(
    key: string,
    uploadId: string,
    parts: Array<{ number: number; etag: string }>,
  ): Promise<void>;
  remove(key: string): Promise<void>;
  abort(key: string, uploadId: string): Promise<void>;
  check(): Promise<void>;
}
type Checkpoint = {
  version: 1;
  identity: string;
  key: string;
  sha256: string;
  size: number;
  uploadId: string;
  parts: Array<{ number: number; etag: string }>;
};
export type ManagedAssetStorage = AssetStorage & {
  check(): Promise<void>;
  removeOwned(key: string, expected: AssetObject): Promise<void>;
  abortOwnedUpload(
    key: string,
    expected: AssetObject,
    checkpoint: unknown,
  ): Promise<void>;
};
export function objectStorage(
  identity: string,
  prefix: string,
  publicUrl: string,
  driver: ObjectDriver,
): ManagedAssetStorage {
  const partSize = 5 * 1024 * 1024;
  const guardKey = (key: string) => {
    if (
      !key.startsWith(`${prefix}/`) ||
      key.split('/').some((s) => !s || s === '.' || s === '..') ||
      /[\\\x00-\x1f?#]/.test(key)
    )
      throw new AssetObjectMismatch('对象路径不属于此存储位置');
  };
  const storage: ManagedAssetStorage = {
    identity,
    prefix,
    publicUrl,
    async check() {
      try {
        await driver.check();
      } catch (e) {
        if (e instanceof AssetObjectMismatch) throw e;
        throw Error('存储读取或防覆盖检查未完成，请核对服务端权限');
      }
    },
    async inspect(key, expected) {
      guardKey(key);
      let head;
      try {
        head = await driver.head(key);
      } catch {
        throw Error('素材状态暂时无法核对');
      }
      if (!head) return false;
      if (
        head.owner !== expected.owner ||
        head.sha256 !== expected.sha256 ||
        head.size !== expected.size ||
        head.mime.split(';')[0] !== expected.mime
      )
        throw new AssetObjectMismatch(
          '远端素材归属、大小或类型不一致，不能覆盖',
        );
      let stream: Readable | undefined;
      try {
        stream = await driver.get(key);
        const hash = createHash('sha256');
        let size = 0;
        for await (const data of stream) {
          size += data.length;
          if (size > expected.size)
            throw new AssetObjectMismatch('远端素材大小不一致');
          hash.update(data);
        }
        if (size !== expected.size || hash.digest('hex') !== expected.sha256)
          throw new AssetObjectMismatch('远端素材摘要不一致');
      } catch (e) {
        stream?.destroy();
        if (e instanceof AssetObjectMismatch) throw e;
        throw Error('素材内容暂时无法核对');
      }
      return true;
    },
    async write(key, path, expected, raw, onCheckpoint) {
      guardKey(key);
      let checkpoint = raw as Checkpoint | undefined;
      if (
        checkpoint &&
        (checkpoint.version !== 1 ||
          checkpoint.identity !== identity ||
          checkpoint.key !== key ||
          checkpoint.sha256 !== expected.sha256 ||
          checkpoint.size !== expected.size ||
          typeof checkpoint.uploadId !== 'string' ||
          !Array.isArray(checkpoint.parts) ||
          checkpoint.parts.some(
            (p, i) => p.number !== i + 1 || typeof p.etag !== 'string',
          ) ||
          checkpoint.parts.length > Math.ceil(expected.size / partSize))
      )
        throw new AssetObjectMismatch('续传记录与素材绑定不一致');
      try {
        await driver.check();
        if (!checkpoint) {
          const uploadId = await driver.initiate(key, expected);
          checkpoint = {
            version: 1,
            identity,
            key,
            sha256: expected.sha256,
            size: expected.size,
            uploadId,
            parts: [],
          };
          await onCheckpoint(checkpoint);
        }
        for (
          let index = checkpoint.parts.length;
          index < Math.ceil(expected.size / partSize);
          index++
        ) {
          const start = index * partSize,
            end = Math.min(expected.size, start + partSize) - 1,
            body = createReadStream(path, { start, end });
          let etag: string;
          try {
            etag = await driver.part(
              key,
              checkpoint.uploadId,
              index + 1,
              body,
              end - start + 1,
            );
          } finally {
            body.destroy();
          }
          if (!etag) throw Error('分片回执缺失');
          checkpoint = {
            ...checkpoint,
            parts: [...checkpoint.parts, { number: index + 1, etag }],
          };
          await onCheckpoint(checkpoint);
        }
        await driver.complete(key, checkpoint.uploadId, checkpoint.parts);
      } catch (e) {
        if (e instanceof AssetObjectMismatch) throw e;
        throw Error('素材传输未完成，请核对后重试');
      }
    },
    async abortOwnedUpload(key, expected, raw) {
      guardKey(key);
      const c = raw as Checkpoint | undefined;
      if (!c) return;
      if (
        c.version !== 1 ||
        c.identity !== identity ||
        c.key !== key ||
        c.sha256 !== expected.sha256 ||
        c.size !== expected.size ||
        typeof c.uploadId !== 'string'
      )
        throw new AssetObjectMismatch('待清理分片绑定不一致');
      try {
        await driver.abort(key, c.uploadId);
      } catch {
        throw Error('探针分片清理未完成');
      }
    },
    async removeOwned(key, expected) {
      if (await storage.inspect(key, expected)) {
        try {
          await driver.remove(key);
        } catch {
          throw Error('探针清理未完成，请稍后核对');
        }
      }
    },
    async verifyDelivery(url, expected, download) {
      if (!url.startsWith(`${publicUrl}/`))
        throw new AssetDeliveryError('素材地址不属于当前存储位置');
      try {
        const response = await deliveryRequest(url, 'HEAD'),
          h = response.headers;
        if (
          response.status !== 200 ||
          String(h['content-type'] || '').split(';')[0] !== expected.mime ||
          Number(h['content-length']) !== expected.size ||
          String(h['x-content-type-options']).toLowerCase() !== 'nosniff' ||
          (download &&
            !/^attachment(?:;|$)/i.test(String(h['content-disposition'] || '')))
        )
          throw Error();
        if (/^(audio|video)\//.test(expected.mime)) {
          const range = await deliveryRequest(url, 'GET', {
            Range: 'bytes=0-0',
          });
          if (
            range.status !== 206 ||
            range.bytes !== 1 ||
            range.headers['content-range'] !== `bytes 0-0/${expected.size}`
          )
            throw Error();
        }
      } catch {
        throw new AssetDeliveryError(
          '媒体来源的类型、下载或分段响应未通过检查，请管理员核对交付设置',
        );
      }
    },
  };
  return storage;
}

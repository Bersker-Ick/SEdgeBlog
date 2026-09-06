import OSS from 'ali-oss';
import COS from 'cos-nodejs-sdk-v5';
import {
  S3Client,
  AbortMultipartUploadCommand,
  HeadObjectCommand,
  GetObjectCommand,
  CreateMultipartUploadCommand,
  UploadPartCommand,
  CompleteMultipartUploadCommand,
  DeleteObjectCommand,
  HeadBucketCommand,
} from '@aws-sdk/client-s3';
import { NodeHttpHandler } from '@smithy/node-http-handler';
import { PassThrough, type Readable } from 'node:stream';
import type {
  StorageConfig,
  StorageCredentials,
  StorageDriver,
} from '@sedge/contracts';
import { AssetObjectMismatch, AssetWriteConflict } from './asset-storage.ts';
import { storageAgent, validateStorageUrl } from './storage-network.ts';
import type { ObjectDriver } from './storage-object-driver.ts';
const absent = (e: any) =>
  ['NoSuchKey', 'NotFound', 'NoSuchObject', 'NoSuchUpload'].includes(
    e?.code || e?.name,
  ) ||
  e?.$metadata?.httpStatusCode === 404 ||
  e?.statusCode === 404 ||
  e?.status === 404;
const headers = (h: any, prefix: string) => ({
  owner: String(h[`${prefix}sedgeblog`] || ''),
  sha256: String(h[`${prefix}sha256`] || ''),
  size: Number(h['content-length']),
  mime: String(h['content-type'] || ''),
});
export function cloudDriver(
  driver: Exclude<StorageDriver, 'local-bundle'>,
  config: StorageConfig,
  credentials: StorageCredentials,
): ObjectDriver {
  const endpoint =
    driver === 'oss' && !config.endpoint.includes('://')
      ? `https://${config.endpoint}`
      : config.endpoint;
  validateStorageUrl(endpoint, driver === 's3');
  const agent = storageAgent(driver === 's3');
  if (driver === 'oss') {
    const client = new OSS({
      accessKeyId: credentials.accessKeyId,
      accessKeySecret: credentials.secretAccessKey,
      stsToken: credentials.sessionToken,
      bucket: config.bucket,
      region: config.region || undefined,
      endpoint,
      secure: true,
      timeout: 30000,
      httpsAgent: agent,
      retryMax: 0,
    } as any);
    const forbid = { 'x-oss-forbid-overwrite': 'true' };
    return {
      async head(key) {
        try {
          return headers((await client.head(key)).res.headers, 'x-oss-meta-');
        } catch (e) {
          if (absent(e)) return null;
          throw e;
        }
      },
      async get(key) {
        return (await client.getStream(key)).stream;
      },
      async check() {
        const result = await (client as any).getBucketVersioning(config.bucket);
        if (result.versionStatus && result.versionStatus !== 'Disabled')
          throw new AssetObjectMismatch(
            '此 OSS 存储桶已开启或暂停版本控制，不能保证防覆盖，请选择未启用版本控制的存储桶',
          );
      },
      async initiate(key, e) {
        const result = await client.initMultipartUpload(key, {
          mime: e.mime,
          headers: {
            ...forbid,
            'Cache-Control': 'public, max-age=31536000, immutable',
            'Content-Type': e.mime,
            'X-Content-Type-Options': 'nosniff',
            ...(e.mime === 'application/pdf'
              ? { 'Content-Disposition': 'attachment; filename="document.pdf"' }
              : {}),
            'x-oss-meta-sedgeblog': e.owner,
            'x-oss-meta-sha256': e.sha256,
          },
        });
        return result.uploadId;
      },
      async part(key, id, number, body, size) {
        const result = await client.uploadPart(key, id, number, body, 0, size);
        return result.etag;
      },
      async complete(key, id, parts) {
        await client.completeMultipartUpload(
          key,
          id,
          parts.map((p) => ({ number: p.number, etag: p.etag })),
          { headers: forbid },
        );
      },
      async remove(key) {
        await client.delete(key);
      },
      async abort(key, id) {
        try {
          await client.abortMultipartUpload(key, id);
        } catch (e) {
          if (!absent(e)) throw e;
        }
      },
    };
  }
  if (driver === 'cos') {
    const client = new COS({
      SecretId: credentials.accessKeyId,
      SecretKey: credentials.secretAccessKey,
      SecurityToken: credentials.sessionToken,
      Domain: new URL(endpoint).host,
      Protocol: 'https:',
      ForcePathStyle: config.forcePathStyle,
      FollowRedirect: false,
      AutoSwitchHost: false,
      Timeout: 30000,
      StrictSsl: true,
    });
    client.on('before-send', (options: any) => {
      validateStorageUrl(options.url, false, true);
      options.agent = agent;
      options.proxy = null;
      options.followRedirect = false;
      options.followAllRedirects = false;
    });
    const base = { Bucket: config.bucket, Region: config.region },
      forbid = { 'x-cos-forbid-overwrite': 'true' };
    return {
      async head(key) {
        try {
          return headers(
            (await client.headObject({ ...base, Key: key })).headers,
            'x-cos-meta-',
          );
        } catch (e) {
          if (absent(e)) return null;
          throw e;
        }
      },
      async get(key) {
        const stream = new PassThrough();
        void client
          .getObject({ ...base, Key: key, Output: stream })
          .catch(() => stream.destroy(new Error('素材读取未完成')));
        return stream;
      },
      async check() {
        const result = await client.getBucketVersioning(base);
        if (result.VersioningConfiguration?.Status)
          throw new AssetObjectMismatch(
            '此 COS 存储桶已开启或暂停版本控制，不能保证防覆盖，请选择未启用版本控制的存储桶',
          );
      },
      async initiate(key, e) {
        return (
          await client.multipartInit({
            ...base,
            Key: key,
            ContentType: e.mime,
            CacheControl: 'public, max-age=31536000, immutable',
            ...(e.mime === 'application/pdf'
              ? { ContentDisposition: 'attachment; filename="document.pdf"' }
              : {}),
            Headers: {
              ...forbid,
              'x-content-type-options': 'nosniff',
              'x-cos-meta-sedgeblog': e.owner,
              'x-cos-meta-sha256': e.sha256,
            },
          })
        ).UploadId;
      },
      async part(key, id, number, body, size) {
        return (
          await client.multipartUpload({
            ...base,
            Key: key,
            UploadId: id,
            PartNumber: number,
            Body: body,
            ContentLength: size,
          })
        ).ETag;
      },
      async complete(key, id, parts) {
        await client.multipartComplete({
          ...base,
          Key: key,
          UploadId: id,
          Parts: parts.map((p) => ({ PartNumber: p.number, ETag: p.etag })),
          Headers: forbid,
        });
      },
      async remove(key) {
        await client.deleteObject({ ...base, Key: key });
      },
      async abort(key, id) {
        try {
          await client.multipartAbort({ ...base, Key: key, UploadId: id });
        } catch (e) {
          if (!absent(e)) throw e;
        }
      },
    };
  }
  const client = new S3Client({
    region: config.region || 'us-east-1',
    endpoint,
    forcePathStyle: config.forcePathStyle,
    credentials,
    followRegionRedirects: false,
    maxAttempts: 1,
    requestHandler: new NodeHttpHandler({
      httpsAgent: agent,
      connectionTimeout: 10000,
      requestTimeout: 30000,
    }),
    requestChecksumCalculation: 'WHEN_REQUIRED',
    responseChecksumValidation: 'WHEN_REQUIRED',
  });
  const base = { Bucket: config.bucket };
  return {
    async head(key) {
      try {
        const h = await client.send(
          new HeadObjectCommand({ ...base, Key: key }),
        );
        return {
          owner: h.Metadata?.sedgeblog || '',
          sha256: h.Metadata?.sha256 || '',
          size: h.ContentLength || 0,
          mime: h.ContentType || '',
        };
      } catch (e) {
        if (absent(e)) return null;
        throw e;
      }
    },
    async get(key) {
      return (await client.send(new GetObjectCommand({ ...base, Key: key })))
        .Body as Readable;
    },
    async check() {
      await client.send(new HeadBucketCommand(base));
    },
    async initiate(key, e) {
      const result = await client.send(
        new CreateMultipartUploadCommand({
          ...base,
          Key: key,
          ContentType: e.mime,
          CacheControl: 'public, max-age=31536000, immutable',
          ...(e.mime === 'application/pdf'
            ? { ContentDisposition: 'attachment; filename="document.pdf"' }
            : {}),
          Metadata: { sedgeblog: e.owner, sha256: e.sha256 },
        }),
      );
      if (!result.UploadId) throw Error();
      return result.UploadId;
    },
    async part(key, id, number, body, size) {
      const result = await client.send(
        new UploadPartCommand({
          ...base,
          Key: key,
          UploadId: id,
          PartNumber: number,
          Body: body,
          ContentLength: size,
        }),
      );
      return result.ETag || '';
    },
    async complete(key, id, parts) {
      try {
        await client.send(
          new CompleteMultipartUploadCommand({
            ...base,
            Key: key,
            UploadId: id,
            MultipartUpload: {
              Parts: parts.map((p) => ({ PartNumber: p.number, ETag: p.etag })),
            },
            IfNoneMatch: '*',
          }),
        );
      } catch (e: any) {
        if (
          e?.$metadata?.httpStatusCode === 412 ||
          e?.name === 'PreconditionFailed'
        )
          throw new AssetWriteConflict(
            '远端已存在同名对象，条件写入已拒绝覆盖',
          );
        throw e;
      }
    },
    async remove(key) {
      await client.send(new DeleteObjectCommand({ ...base, Key: key }));
    },
    async abort(key, id) {
      try {
        await client.send(
          new AbortMultipartUploadCommand({ ...base, Key: key, UploadId: id }),
        );
      } catch (e) {
        if (!absent(e)) throw e;
      }
    },
  };
}

import OSS from 'ali-oss';
import { type Db, uid, now, audit } from './db.ts';
import { hash } from './auth.ts';
import { createHash } from 'node:crypto';
import { fail } from './errors.ts';
export function ossClient() {
  const accessKeyId = process.env.OSS_ACCESS_KEY_ID;
  const accessKeySecret = process.env.OSS_ACCESS_KEY_SECRET;
  if (!accessKeyId || !accessKeySecret)
    fail(503, 'MEDIA_UNAVAILABLE', '图片上传尚未配置，请联系站点管理员');
  return new OSS({
    accessKeyId,
    accessKeySecret,
    bucket: process.env.OSS_BUCKET || 'kai-p',
    endpoint: process.env.OSS_ENDPOINT || 'https://oss-accelerate.aliyuncs.com',
    secure: true,
    timeout: 30000,
  });
}
function imageType(data: Buffer): { ext: string; mime: string } | null {
  if (
    data.length > 8 &&
    data.subarray(0, 8).equals(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]))
  )
    return { ext: 'png', mime: 'image/png' };
  if (data.length > 3 && data[0] === 255 && data[1] === 216 && data[2] === 255)
    return { ext: 'jpg', mime: 'image/jpeg' };
  if (data.length > 6 && /^GIF8[79]a$/.test(data.subarray(0, 6).toString()))
    return { ext: 'gif', mime: 'image/gif' };
  if (
    data.length > 12 &&
    data.subarray(0, 4).toString() === 'RIFF' &&
    data.subarray(8, 12).toString() === 'WEBP'
  )
    return { ext: 'webp', mime: 'image/webp' };
  return null;
}
export async function uploadMedia(db: Db, file: File) {
  if (file.size > 15 * 1024 * 1024)
    fail(413, 'FILE_TOO_LARGE', '图片不能超过 15 MB');
  const bytes = Buffer.from(await file.arrayBuffer());
  const type = imageType(bytes);
  if (!type) fail(400, 'INVALID_IMAGE', '请选择 PNG、JPEG、GIF 或 WebP 图片');
  const client = ossClient();
  const id = uid();
  const prefix = (process.env.OSS_PREFIX || 'sorkai').replace(/^\/+|\/+$/g, '');
  if (!/^[-\w/]+$/.test(prefix)) fail(503, 'MEDIA_CONFIG', '图片目录配置无效');
  const key = `${prefix}/${new Date().toISOString().slice(0, 7)}/${id}.${type.ext}`;
  const origin = (
    process.env.OSS_PUBLIC_URL || 'https://img.kai233.top'
  ).replace(/\/$/, '');
  const originalUrl = `${origin}/${key}`;
  const url =
    originalUrl + (['jpg', 'png', 'gif'].includes(type.ext) ? '!webp' : '');
  const digest = createHash('sha256').update(bytes).digest('hex');
  try {
    await client.put(key, bytes, {
      mime: type.mime,
      headers: {
        'x-oss-forbid-overwrite': 'true',
        'Cache-Control': 'public, max-age=31536000, immutable',
        'x-oss-meta-sedgeblog': id,
        'x-oss-meta-sha256': digest,
      },
    });
    const result = await client.get(key);
    if (createHash('sha256').update(result.content).digest('hex') !== digest)
      fail(502, 'UPLOAD_VERIFY', '图片校验未通过，请重试');
  } catch {
    fail(502, 'UPLOAD_FAILED', '图片尚未完成上传，请稍后重试');
  }
  const stamp = now();
  const name = file.name.slice(0, 240);
  db.prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)').run(
    id,
    key,
    url,
    originalUrl,
    name,
    type.mime,
    file.size,
    digest,
    stamp,
  );
  audit(db, 'media.upload', id);
  return {
    id,
    url,
    originalUrl,
    name,
    mime: type.mime,
    size: file.size,
    createdAt: stamp,
  };
}

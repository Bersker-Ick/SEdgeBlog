import OSS from 'ali-oss';
import { execFileSync } from 'node:child_process';
import { randomUUID, createHash } from 'node:crypto';
import { deflateSync } from 'node:zlib';
import { mkdir, writeFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

const root = fileURLToPath(new URL('../../', import.meta.url));
const reportDir = path.join(root, '.local/preflight');
const report = { checkedAt: new Date().toISOString(), sdk: 'ali-oss@6.23.0', checks: [], cleanup: 'not-needed' };
let client, key, probeId;
let attemptedWrite = false;

// Deliberately exclude messages/stacks/headers: SDK errors can contain credentials.
function safeError(error) {
  const code = /^[A-Za-z][A-Za-z0-9_]{0,70}$/.test(error?.code ?? '') ? error.code : 'OperationFailed';
  return { code, status: Number.isInteger(error?.status) ? error.status : null };
}

function configFromRtf() {
  const configFile = process.env.SEDGEBLOG_OSS_CONFIG_RTF || path.join(root, '资料/补充/图片对象存储配置.rtf');
  // macOS preparation helper only; the application will use server-owned env config.
  const text = execFileSync('/usr/bin/textutil', ['-convert', 'txt', '-stdout', configFile], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  const lines = text.split(/\r?\n/).map(line => line.trim()).filter(Boolean);
  const value = (pattern) => {
    const index = lines.findIndex(line => pattern.test(line));
    if (index < 0 || !lines[index + 1]) throw new Error('Missing configuration field');
    return lines[index + 1];
  };
  const config = {
    bucket: value(/^Bucket\b/i),
    endpoint: value(/^Endpoint\s*\*?$/i),
    accessKeyId: value(/^Access\s*Key\s*ID\b/i),
    accessKeySecret: value(/^(?:Secret\s*Access\s*Key|Access\s*Key\s*Secret)\b/i),
    prefix: value(/^上传目录$/).replace(/^\/+|\/+$/g, ''),
    publicHost: value(/^绑定域名[（(]/),
    imageSuffix: value(/^网址后缀\s*\*$/),
  };
  if (value(/^Endpoint 访问协议/) !== 'HTTPS' || value(/^绑定域名协议/) !== 'HTTPS') throw new Error('HTTPS required');
  if (!/^[a-z0-9.-]+\.aliyuncs\.com$/.test(config.endpoint) || !/^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/.test(config.bucket)) throw new Error('Invalid OSS endpoint');
  if (!/^[a-z0-9.-]+$/.test(config.publicHost) || !/^[a-zA-Z0-9/_-]+$/.test(config.prefix) || config.prefix.includes('..')) throw new Error('Invalid media path');
  if (!/^![a-zA-Z0-9_-]+$/.test(config.imageSuffix)) throw new Error('Invalid image suffix');
  return config;
}

function crc32(bytes) {
  let crc = 0xffffffff;
  for (const byte of bytes) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit++) crc = (crc >>> 1) ^ (0xedb88320 & -(crc & 1));
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function pngChunk(type, content) {
  const data = Buffer.concat([Buffer.from(type), content]);
  const header = Buffer.alloc(4), checksum = Buffer.alloc(4);
  header.writeUInt32BE(content.length); checksum.writeUInt32BE(crc32(data));
  return Buffer.concat([header, data, checksum]);
}

function probeImage() {
  const header = Buffer.alloc(13);
  header.writeUInt32BE(2, 0); header.writeUInt32BE(2, 4); header[8] = 8; header[9] = 2;
  const scanlines = Buffer.from([0, 255, 0, 0, 0, 255, 0, 0, 0, 0, 255, 255, 255, 255]);
  return Buffer.concat([Buffer.from('89504e470d0a1a0a', 'hex'), pngChunk('IHDR', header), pngChunk('IDAT', deflateSync(scanlines)), pngChunk('IEND', Buffer.alloc(0))]);
}

async function publicRead(label, url, source) {
  try {
    const response = await fetch(url, { redirect: 'error', signal: AbortSignal.timeout(20000) });
    const bytes = Buffer.from(await response.arrayBuffer());
    const type = response.headers.get('content-type');
    const format = bytes.subarray(0, 8).equals(Buffer.from('89504e470d0a1a0a', 'hex')) ? 'png'
      : bytes.toString('ascii', 0, 4) === 'RIFF' && bytes.toString('ascii', 8, 12) === 'WEBP' ? 'webp' : 'other';
    const ok = response.ok && (source ? bytes.equals(source) : format === 'webp');
    report.checks.push({ name: label, ok, status: response.status, type, bytes: bytes.length, format });
  } catch (error) {
    report.checks.push({ name: label, ok: false, ...safeError(error) });
  }
}

try {
  if (!process.argv.includes('--write-test')) throw new Error('Explicit write-test argument required');
  const config = configFromRtf();
  report.configuration = { bucket: config.bucket, endpoint: config.endpoint, prefix: config.prefix, publicHost: config.publicHost, imageSuffix: config.imageSuffix };
  client = new OSS({ bucket: config.bucket, endpoint: config.endpoint, secure: true, accessKeyId: config.accessKeyId, accessKeySecret: config.accessKeySecret, timeout: 20000, retryMax: 0 });
  probeId = randomUUID();
  key = `${config.prefix}/_sedgeblog_probe/${probeId}.png`;
  report.objectKey = key;
  const bytes = probeImage();
  report.sourceBytes = bytes.length;
  report.sourceSha256 = createHash('sha256').update(bytes).digest('hex');
  attemptedWrite = true;
  const put = await client.put(key, bytes, {
    mime: 'image/png',
    meta: { 'sedgeblog-probe': probeId },
    headers: { 'x-oss-forbid-overwrite': 'true', 'Cache-Control': 'no-store' },
  });
  report.checks.push({ name: 'oss-upload', ok: put.res.status === 200, status: put.res.status });
  const read = await client.get(key);
  report.checks.push({ name: 'oss-authenticated-read-hash', ok: Buffer.from(read.content).equals(bytes), status: read.res.status });
  const url = `https://${config.publicHost}/${key}`;
  await publicRead('cdn-original-anonymous', url, bytes);
  await publicRead('cdn-webp-anonymous', url + config.imageSuffix, null);
} catch (error) {
  report.checks.push({ name: 'probe', ok: false, ...safeError(error) });
} finally {
  if (attemptedWrite) {
    try {
      // Reconcile even a timed-out PUT. Delete only this run's unique marked object.
      const head = await client.head(key);
      if (head.res.headers['x-oss-meta-sedgeblog-probe'] !== probeId) {
        report.cleanup = 'ownership-not-confirmed';
      } else {
        await client.delete(key);
        try {
          await client.head(key);
          report.cleanup = 'object-still-present';
        } catch (error) {
          report.cleanup = error?.status === 404 ? 'origin-deletion-verified' : 'deletion-check-unknown';
        }
      }
    } catch (error) {
      report.cleanup = error?.status === 404 ? 'origin-absent-verified' : 'cleanup-unknown';
      if (error?.status !== 404) report.cleanupError = safeError(error);
    }
  }
  report.passed = report.checks.length === 4 && report.checks.every(check => check.ok) && report.cleanup === 'origin-deletion-verified';
  await mkdir(reportDir, { recursive: true, mode: 0o700 });
  await writeFile(path.join(reportDir, `oss-smoke-${probeId || 'configuration-error'}.json`), JSON.stringify(report, null, 2) + '\n', { mode: 0o600 });
  console.log(JSON.stringify(report, null, 2));
  process.exitCode = report.passed ? 0 : 1;
}

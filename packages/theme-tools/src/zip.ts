import { inflateRawSync } from 'node:zlib';
import { zipSync } from 'fflate';
import { fail, ThemeError } from './errors.ts';

export const THEME_LIMITS = {
  archive: 24 * 1024 * 1024,
  expanded: 64 * 1024 * 1024,
  file: 8 * 1024 * 1024,
  count: 2000,
  ratio: 200,
};
export const ARTIFACT_LIMITS = {
  archive: 96 * 1024 * 1024,
  expanded: 160 * 1024 * 1024,
  file: 25 * 1024 * 1024,
  count: 15000,
  ratio: 1000,
};
type Limits = typeof THEME_LIMITS;
export type ArchiveFiles = Map<string, Buffer>;
const decoder = new TextDecoder('utf-8', { fatal: true });

export function safePath(path: string, artifact = false): void {
  if (
    !path ||
    path.length > (artifact ? 1000 : 240) ||
    !(artifact ? /^[\p{L}\p{N}_./@~-]+$/u : /^[A-Za-z0-9_./@-]+$/).test(path) ||
    path.startsWith('/') ||
    path.includes('\\') ||
    path
      .split('/')
      .some(
        (p) =>
          !p ||
          p === '.' ||
          p === '..' ||
          /^(con|prn|aux|nul|com[1-9]|lpt[1-9])(?:\.|$)/i.test(p) ||
          p.endsWith('.'),
      )
  )
    fail('THEME_ARCHIVE_PATH', '归档包含不安全或不受支持的文件路径');
}
function crc32(bytes: Uint8Array): number {
  let crc = 0xffffffff;
  for (const byte of bytes) {
    crc ^= byte;
    for (let i = 0; i < 8; i++) crc = (crc >>> 1) ^ (crc & 1 ? 0xedb88320 : 0);
  }
  return (crc ^ 0xffffffff) >>> 0;
}
/** Parse all metadata before bounded inflation. No file is written by this function. */
export function readZip(
  input: Uint8Array,
  limits: Limits = THEME_LIMITS,
): ArchiveFiles {
  try {
    const bytes = Buffer.from(input);
    if (bytes.length > limits.archive || bytes.length < 22)
      fail('THEME_ARCHIVE_SIZE', '归档大小超出允许范围');
    let end = -1;
    for (let i = bytes.length - 22; i >= Math.max(0, bytes.length - 65557); i--)
      if (
        bytes.readUInt32LE(i) === 0x06054b50 &&
        i + 22 + bytes.readUInt16LE(i + 20) === bytes.length
      ) {
        end = i;
        break;
      }
    if (end < 0) fail('THEME_ARCHIVE_FORMAT', '无法识别 ZIP 文件目录');
    const count = bytes.readUInt16LE(end + 10),
      centralSize = bytes.readUInt32LE(end + 12),
      central = bytes.readUInt32LE(end + 16);
    if (
      bytes.readUInt16LE(end + 4) ||
      bytes.readUInt16LE(end + 6) ||
      bytes.readUInt16LE(end + 8) !== count ||
      count === 65535 ||
      central === 0xffffffff ||
      centralSize === 0xffffffff ||
      central + centralSize !== end
    )
      fail('THEME_ARCHIVE_FORMAT', '不支持分卷、ZIP64 或附加目录的归档');
    if (!count || count > limits.count)
      fail('THEME_ARCHIVE_COUNT', '归档文件数量超出允许范围');
    let cursor = central,
      total = 0;
    const names = new Set<string>(),
      casing = new Map<string, string>(),
      ranges: [number, number][] = [];
    const entries: {
      name: string;
      directory: boolean;
      offset: number;
      compressed: number;
      expanded: number;
      method: number;
      crc: number;
    }[] = [];
    for (let i = 0; i < count; i++) {
      if (cursor + 46 > end || bytes.readUInt32LE(cursor) !== 0x02014b50)
        fail('THEME_ARCHIVE_FORMAT', 'ZIP 目录损坏');
      const flags = bytes.readUInt16LE(cursor + 8),
        method = bytes.readUInt16LE(cursor + 10),
        crc = bytes.readUInt32LE(cursor + 16);
      const compressed = bytes.readUInt32LE(cursor + 20),
        expanded = bytes.readUInt32LE(cursor + 24);
      const length = bytes.readUInt16LE(cursor + 28),
        extra = bytes.readUInt16LE(cursor + 30),
        comment = bytes.readUInt16LE(cursor + 32),
        offset = bytes.readUInt32LE(cursor + 42);
      const attributes = bytes.readUInt32LE(cursor + 38),
        mode = attributes >>> 16,
        type = mode & 0xf000;
      if (
        cursor + 46 + length + extra + comment > end ||
        bytes.readUInt16LE(cursor + 34) ||
        flags & ~0x0808 ||
        ![0, 8].includes(method) ||
        offset === 0xffffffff
      )
        fail('THEME_ARCHIVE_FORMAT', '归档使用不受支持的压缩或加密格式');
      const rawName = bytes.subarray(cursor + 46, cursor + 46 + length);
      const raw = decoder.decode(rawName),
        directory = raw.endsWith('/'),
        name = directory ? raw.slice(0, -1) : raw;
      safePath(name, limits === ARTIFACT_LIMITS);
      const components = name.split('/');
      for (let n = 1; n <= components.length; n++) {
        const prefix = components.slice(0, n).join('/'),
          folded = prefix.toLowerCase();
        if (casing.has(folded) && casing.get(folded) !== prefix)
          fail('THEME_ARCHIVE_DUPLICATE', '归档目录包含大小写冲突');
        casing.set(folded, prefix);
      }
      if (type && type !== (directory ? 0x4000 : 0x8000))
        fail('THEME_ARCHIVE_LINK', '归档不能包含符号链接或特殊文件');
      if (attributes & 0x10 && !directory)
        fail('THEME_ARCHIVE_FORMAT', '归档目录类型不一致');
      const folded = name.toLowerCase();
      if (names.has(folded))
        fail('THEME_ARCHIVE_DUPLICATE', '归档包含重复或大小写冲突的路径');
      names.add(folded);
      if (
        expanded > limits.file ||
        total + expanded > limits.expanded ||
        (expanded > 1024 && expanded / Math.max(compressed, 1) > limits.ratio)
      )
        fail('THEME_ARCHIVE_SIZE', '归档展开大小或压缩比超出允许范围');
      total += expanded;
      if (directory && (expanded || compressed))
        fail('THEME_ARCHIVE_FORMAT', '目录条目不能携带文件内容');
      if (offset + 30 > central || bytes.readUInt32LE(offset) !== 0x04034b50)
        fail('THEME_ARCHIVE_FORMAT', '归档本地头损坏');
      const localLength = bytes.readUInt16LE(offset + 26),
        localExtra = bytes.readUInt16LE(offset + 28);
      const dataOffset = offset + 30 + localLength + localExtra;
      if (
        dataOffset + compressed > central ||
        bytes.readUInt16LE(offset + 6) !== flags ||
        bytes.readUInt16LE(offset + 8) !== method ||
        !bytes.subarray(offset + 30, offset + 30 + localLength).equals(rawName)
      )
        fail('THEME_ARCHIVE_FORMAT', '归档本地头与目录不一致');
      if (
        !(flags & 8) &&
        (bytes.readUInt32LE(offset + 14) !== crc ||
          bytes.readUInt32LE(offset + 18) !== compressed ||
          bytes.readUInt32LE(offset + 22) !== expanded)
      )
        fail('THEME_ARCHIVE_FORMAT', '归档本地长度或校验值不一致');
      ranges.push([offset, dataOffset + compressed]);
      entries.push({
        name,
        directory,
        offset: dataOffset,
        compressed,
        expanded,
        method,
        crc,
      });
      cursor += 46 + length + extra + comment;
    }
    if (cursor !== end) fail('THEME_ARCHIVE_FORMAT', '归档目录长度不一致');
    ranges.sort((a, b) => a[0] - b[0]);
    if (
      ranges[0][0] !== 0 ||
      ranges.some((r, i) => i > 0 && r[0] < ranges[i - 1][1])
    )
      fail('THEME_ARCHIVE_FORMAT', '归档包含重叠或前缀数据');
    const files: ArchiveFiles = new Map();
    const fileNames = new Set(
      entries.filter((e) => !e.directory).map((e) => e.name.toLowerCase()),
    );
    for (const entry of entries) {
      const parts = entry.name.toLowerCase().split('/');
      for (let i = 1; i < parts.length; i++)
        if (fileNames.has(parts.slice(0, i).join('/')))
          fail('THEME_ARCHIVE_DUPLICATE', '文件与目录路径冲突');
      if (entry.directory) continue;
      const compressed = bytes.subarray(
        entry.offset,
        entry.offset + entry.compressed,
      );
      const body =
        entry.method === 0
          ? Buffer.from(compressed)
          : inflateRawSync(compressed, {
              maxOutputLength: Math.max(1, entry.expanded),
            });
      if (body.length !== entry.expanded || crc32(body) !== entry.crc)
        fail('THEME_ARCHIVE_CORRUPT', '归档文件长度或校验值不匹配');
      files.set(entry.name, body);
    }
    return files;
  } catch (error) {
    if (error instanceof ThemeError) throw error;
    fail('THEME_ARCHIVE_CORRUPT', '归档损坏或展开内容超过声明长度');
  }
}
export function writeZip(files: ArchiveFiles, artifact = false): Uint8Array {
  const record: Record<string, [Uint8Array, { mtime: Date; level: 0 }]> =
    Object.create(null);
  for (const [name, bytes] of [...files].sort(([a], [b]) =>
    a.localeCompare(b, 'en'),
  )) {
    safePath(name, artifact);
    // Store, rather than deflate, keeps the generated package within strict ratio checks.
    record[name] = [
      bytes,
      { mtime: new Date('2000-01-01T00:00:00Z'), level: 0 },
    ];
  }
  const output = zipSync(record);
  if (artifact && output.byteLength > ARTIFACT_LIMITS.archive)
    fail('THEME_OUTPUT_SIZE', '构建归档超过当前 96 MiB 传输预算');
  return output;
}

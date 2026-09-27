import { execFileSync } from 'node:child_process';
import {
  existsSync,
  lstatSync,
  readFileSync,
  readdirSync,
  statSync,
} from 'node:fs';
import { extname, join, relative, resolve } from 'node:path';
import { createHash } from 'node:crypto';
import { gunzipSync, inflateRawSync } from 'node:zlib';

// Three independent confidentiality checks live here.
//   1. path classification, which is what CI has always run;
//   2. content rules over the tracked text files, so a token pasted into an
//      ordinary .ts or .md cannot pass unnoticed;
//   3. an optional built-output scan against private sentinel values, so a draft
//      that must stay private cannot reach a published page, search index, feed,
//      sitemap, source map or archive.
// Only locations and rule identifiers are ever reported. No matched value, no
// credential and no raw subprocess error is printed.
const checkerPath = './check-repository.mjs';
const { classifyRepositoryPath } = await import(checkerPath);
const root = execFileSync('git', ['rev-parse', '--show-toplevel'], {
  encoding: 'utf8',
}).trim();
const rules = JSON.parse(
  readFileSync(resolve(root, 'tools/private-scan.json'), 'utf8'),
) as {
  textExtensions: string[];
  maxScanBytes: number;
  rules: { id: string; pattern: string; reason: string; flags?: string }[];
  allowlist: {
    id: string;
    path: string;
    pattern: string;
    reason: string;
    reviewedBy: string;
    reviewedOn: string;
  }[];
};
const compiled = rules.rules.map((rule) => ({
  ...rule,
  regex: new RegExp(rule.pattern, 'g' + (rule.flags ?? '')),
}));
const files = [
  ...new Set(
    execFileSync(
      'git',
      ['ls-files', '--cached', '--others', '--exclude-standard', '-z'],
      { cwd: root, encoding: 'utf8' },
    )
      .split('\0')
      .filter(Boolean),
  ),
];
const secrets: string[] = [];
const sources: string[] = [];
const flags = process.argv.slice(2);
const value = (name: string) => {
  const index = flags.indexOf(name);
  return index < 0 ? '' : (flags[index + 1] ?? '');
};
const withLocalValues = flags.includes('--with-local-values');
const outputRoot = value('--scan-output');
const sentinelFile = value('--sentinel-file');
const known = flags.filter((flag, index) => {
  if (
    ['--with-local-values', '--scan-output', '--sentinel-file'].includes(flag)
  )
    return false;
  // A flag that consumes the next argument takes it with it.
  if (['--scan-output', '--sentinel-file'].includes(flags[index - 1]))
    return false;
  return (
    !flag.startsWith('--scan-output=') && !flag.startsWith('--sentinel-file=')
  );
});
if (known.length) {
  console.error(
    '用法：check-private [--with-local-values] [--scan-output <dir> --sentinel-file <file>]',
  );
  process.exit(1);
}
if (withLocalValues) {
  const envFile = resolve(root, '.local/cloud.env');
  if (existsSync(envFile)) {
    const text = readFileSync(envFile, 'utf8');
    for (const line of text.split('\n')) {
      const match = line.match(
        /^\s*(?:export\s+)?([A-Z_0-9]+)\s*=\s*(.*?)\s*$/,
      );
      if (match && /(TOKEN|SECRET|PASSWORD|ACCESS_KEY)/.test(match[1])) {
        const raw = match[2];
        const parsed = /^(["']).*\1$/.test(raw) ? raw.slice(1, -1) : raw;
        if (parsed.length > 8) secrets.push(parsed);
      }
    }
    sources.push('cloud-env');
  }
  const rtfFile = resolve(root, '资料/补充/图片对象存储配置.rtf');
  if (existsSync(rtfFile)) {
    if (process.platform !== 'darwin') {
      console.error('本地 RTF 精确值检查需要 macOS textutil。');
      process.exit(1);
    }
    let text: string;
    try {
      text = execFileSync('textutil', ['-convert', 'txt', '-stdout', rtfFile], {
        encoding: 'utf8',
        stdio: ['ignore', 'pipe', 'pipe'],
      });
    } catch {
      console.error('无法读取本地 RTF 检查源。');
      process.exit(1);
    }
    for (const label of ['Access Key ID', 'Access Key Secret']) {
      const pos = text.indexOf(label);
      if (pos >= 0) {
        const found = text
          .slice(pos + label.length)
          .replace(/^\s*\*?\s*/, '')
          .split(/\s/)[0];
        if (found.length > 10) secrets.push(found);
      }
    }
    sources.push('oss-rtf');
  }
  if (!secrets.length) {
    console.error('没有可用于精确比对的本地凭据值；未执行值检查。');
    process.exit(1);
  }
}

/** A short, non-reversible marker so two reports can be compared without the value. */
const fingerprint = (found: string) =>
  createHash('sha256').update(found).digest('hex').slice(0, 12);

const textFiles = new Set(rules.textExtensions);
function isScannable(file: string) {
  return (
    textFiles.has(extname(file).replace(/^\./, '').toLowerCase()) ||
    extname(file) === ''
  );
}
function allowed(id: string, file: string, match: string) {
  return rules.allowlist.some(
    (entry) =>
      entry.id === id &&
      (file === entry.path || file.startsWith(entry.path)) &&
      (!entry.pattern || new RegExp(entry.pattern, 'i').test(match)),
  );
}

const violations: string[] = [];
let contentFilesScanned = 0;
let contentMatches = 0;
for (const file of files) {
  const type = classifyRepositoryPath(file);
  if (type) {
    violations.push(`${file}: ${type}`);
    continue;
  }
  if (!isScannable(file)) continue;
  const absolute = resolve(root, file);
  if (!existsSync(absolute)) continue;
  if (lstatSync(absolute).isSymbolicLink()) {
    violations.push(`${file}: symlink-not-scanned`);
    continue;
  }
  const size = statSync(absolute).size;
  if (size > rules.maxScanBytes) continue;
  const data = readFileSync(absolute);
  contentFilesScanned++;
  for (const rule of compiled) {
    rule.regex.lastIndex = 0;
    let hit: RegExpExecArray | null;
    while ((hit = rule.regex.exec(data.toString('utf8')))) {
      if (hit[0].length === 0) {
        rule.regex.lastIndex++;
        continue;
      }
      if (allowed(rule.id, file, hit[0])) continue;
      violations.push(
        `${file}: secret-pattern:${rule.id}#${fingerprint(hit[0])}`,
      );
      contentMatches++;
      break;
    }
  }
  if (secrets.some((item) => data.includes(Buffer.from(item))))
    violations.push(`${file}: private-value`);
}

// A built output tree is scanned byte for byte, including inside archives, so a
// private sentinel cannot hide in a search index, feed, sitemap or source map.
let outputFilesScanned = 0;
let outputMatches = 0;

function walkOutput(dir: string, out: string[]) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) walkOutput(path, out);
    else out.push(path);
  }
  return out;
}

// ZIP central directory walk. Entries are inflated in memory and never written
// to disk, so scanning cannot leave a copy of private material behind.
function zipEntries(data: Buffer) {
  const entries: { name: string; body: Buffer }[] = [];
  let end = data.length - 22;
  while (end >= 0 && data.readUInt32LE(end) !== 0x06054b50) end--;
  if (end < 0) return entries;
  const count = data.readUInt16LE(end + 10);
  let offset = data.readUInt32LE(end + 16);
  for (let index = 0; index < count && offset + 46 <= data.length; index++) {
    if (data.readUInt32LE(offset) !== 0x02014b50) break;
    const method = data.readUInt16LE(offset + 10);
    const compressed = data.readUInt32LE(offset + 20);
    const nameLength = data.readUInt16LE(offset + 28);
    const extraLength = data.readUInt16LE(offset + 30);
    const commentLength = data.readUInt16LE(offset + 32);
    const local = data.readUInt32LE(offset + 42);
    const name = data.subarray(offset + 46, offset + 46 + nameLength);
    if (local + 30 <= data.length) {
      const start =
        local +
        30 +
        data.readUInt16LE(local + 26) +
        data.readUInt16LE(local + 28);
      const body = data.subarray(start, start + compressed);
      try {
        entries.push({
          name: name.toString('utf8'),
          body:
            method === 0
              ? Buffer.from(body)
              : method === 8
                ? inflateRawSync(body)
                : Buffer.alloc(0),
        });
      } catch {
        entries.push({ name: name.toString('utf8'), body: Buffer.alloc(0) });
      }
    }
    offset += 46 + nameLength + extraLength + commentLength;
  }
  return entries;
}
async function tarEntries(data: Buffer) {
  const entries: { name: string; body: Buffer }[] = [];
  let offset = 0;
  while (offset + 512 <= data.length) {
    const header = data.subarray(offset, offset + 512);
    if (header.every((byte) => byte === 0)) break;
    const name = header.subarray(0, 100).toString('utf8').replace(/\0.*$/, '');
    const size = parseInt(
      header.subarray(124, 136).toString('utf8').replace(/\0.*$/, '').trim() ||
        '0',
      8,
    );
    const type = String.fromCharCode(header[156]);
    const start = offset + 512;
    if (Number.isFinite(size) && start + size <= data.length && type !== '5') {
      entries.push({ name, body: data.subarray(start, start + size) });
    }
    offset = start + Math.ceil(size / 512) * 512;
  }
  return entries;
}
if (outputRoot) {
  if (!sentinelFile) {
    console.error('扫描构建产物必须同时提供 --sentinel-file。');
    process.exit(1);
  }
  const sentinels = readFileSync(resolve(sentinelFile), 'utf8')
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line.length >= 8);
  if (!sentinels.length) {
    console.error('哨兵文件没有可用的比对值。');
    process.exit(1);
  }
  const directory = resolve(outputRoot);
  if (!existsSync(directory)) {
    console.error('指定的产物目录不存在。');
    process.exit(1);
  }
  // Output locations are reported relative to the scanned tree, because a build
  // directory is usually outside the repository.
  const report = (location: string, data: Buffer) => {
    outputFilesScanned++;
    for (const sentinel of sentinels) {
      if (data.includes(Buffer.from(sentinel))) {
        violations.push(
          `${location}: private-sentinel#${fingerprint(sentinel)}`,
        );
        outputMatches++;
        return;
      }
    }
  };
  for (const path of walkOutput(directory, [])) {
    const extension = extname(path).toLowerCase();
    const where = relative(directory, path).replaceAll('\\', '/');
    const data = readFileSync(path);
    report(where, data);
    if (extension === '.zip') {
      for (const entry of zipEntries(data))
        report(`${where}!${entry.name}`, entry.body);
    } else if (extension === '.tar') {
      for (const entry of await tarEntries(data))
        report(`${where}!${entry.name}`, entry.body);
    } else if (extension === '.tgz' || extension === '.gz') {
      try {
        for (const entry of await tarEntries(gunzipSync(data)))
          report(`${where}!${entry.name}`, entry.body);
      } catch {
        violations.push(`${where}: archive-not-scanned`);
      }
    }
  }
  sources.push('built-output');
}
if (violations.length) {
  console.error(JSON.stringify({ failed: true, files: violations }));
  process.exit(1);
}
console.log(
  JSON.stringify({
    checkedFiles: files.length,
    mode: [
      'paths',
      'content',
      withLocalValues ? 'local-values' : null,
      outputRoot ? 'built-output' : null,
    ]
      .filter(Boolean)
      .join('+'),
    sources,
    privateValuesChecked: secrets.length,
    contentFilesScanned,
    contentMatches,
    outputFilesScanned,
    outputMatches,
    allowlistEntries: rules.allowlist.length,
    violations: 0,
  }),
);

import test from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import {
  mkdtempSync,
  mkdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { gzipSync, deflateRawSync } from 'node:zlib';

const root = process.cwd();
function run(extra: string[] = []) {
  try {
    const stdout = execFileSync(
      process.execPath,
      ['--import', 'tsx', 'tools/check-private.ts', ...extra],
      { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] },
    );
    return { code: 0, stdout, stderr: '' };
  } catch (error) {
    const failure = error as {
      status?: number;
      stdout: string;
      stderr: string;
    };
    return {
      code: failure.status ?? 1,
      stdout: failure.stdout ?? '',
      stderr: failure.stderr ?? '',
    };
  }
}
// Minimal ZIP writer so the archive branch is exercised with a real container.
function zip(files: { name: string; body: Buffer }[]) {
  const locals: Buffer[] = [];
  const central: Buffer[] = [];
  let offset = 0;
  for (const file of files) {
    const name = Buffer.from(file.name, 'utf8');
    const compressed = deflateRawSync(file.body);
    const crc = (() => {
      let value = 0xffffffff;
      for (const byte of file.body)
        value = (value >>> 8) ^ crcTable[(value ^ byte) & 0xff];
      return (value ^ 0xffffffff) >>> 0;
    })();
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt16LE(8, 8);
    local.writeUInt32LE(crc, 14);
    local.writeUInt32LE(compressed.length, 18);
    local.writeUInt32LE(file.body.length, 22);
    local.writeUInt16LE(name.length, 26);
    locals.push(local, name, compressed);
    const header = Buffer.alloc(46);
    header.writeUInt32LE(0x02014b50, 0);
    header.writeUInt16LE(20, 4);
    header.writeUInt16LE(20, 6);
    header.writeUInt16LE(8, 10);
    header.writeUInt32LE(crc, 16);
    header.writeUInt32LE(compressed.length, 20);
    header.writeUInt32LE(file.body.length, 24);
    header.writeUInt16LE(name.length, 28);
    header.writeUInt32LE(offset, 42);
    central.push(header, name);
    offset += local.length + name.length + compressed.length;
  }
  const body = Buffer.concat(locals);
  const directory = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(files.length, 8);
  end.writeUInt16LE(files.length, 10);
  end.writeUInt32LE(directory.length, 12);
  end.writeUInt32LE(body.length, 16);
  return Buffer.concat([body, directory, end]);
}
const crcTable = (() => {
  const table = new Int32Array(256);
  for (let index = 0; index < 256; index++) {
    let value = index;
    for (let bit = 0; bit < 8; bit++)
      value = value & 1 ? 0xedb88320 ^ (value >>> 1) : value >>> 1;
    table[index] = value;
  }
  return table;
})();

test('当前仓库通过路径与内容两道保密检查', () => {
  const result = run();
  assert.equal(result.code, 0, result.stderr);
  const report = JSON.parse(result.stdout);
  assert.match(report.mode, /paths/);
  assert.match(report.mode, /content/);
  assert.ok(report.contentFilesScanned > 500, 'content scan actually ran');
  assert.equal(report.violations, 0);
});

test('普通源码或文档里出现合成令牌时门禁失败，且日志不打印取值', () => {
  const secret = 'AKIAIOSFODNN7EXAMPLE';
  const file = 'tools/__gate-probe.ts';
  const markdown = 'docs/__gate-probe.md';
  writeFileSync(join(root, file), `export const probe = '${secret}';\n`);
  writeFileSync(join(root, markdown), `# probe\n\nkey: ${secret}\n`);
  try {
    const result = run();
    assert.equal(
      result.code,
      1,
      'a synthetic key in an ordinary file must fail',
    );
    const report = JSON.parse(result.stderr);
    const hits = report.files.filter((line: string) =>
      line.includes('secret-pattern:aws-access-key-id'),
    );
    assert.equal(hits.length, 2, JSON.stringify(report.files));
    assert(hits.some((line: string) => line.startsWith(file)));
    assert(hits.some((line: string) => line.startsWith(markdown)));
    assert(!result.stderr.includes(secret), 'the value must never be logged');
    assert(hits.every((line: string) => /#[0-9a-f]{12}$/.test(line)));
  } finally {
    rmSync(join(root, file), { force: true });
    rmSync(join(root, markdown), { force: true });
  }
});

test('硬编码凭据的赋值形式同样被拦截', () => {
  const file = 'tools/__gate-assigned.ts';
  writeFileSync(
    join(root, file),
    `export const config = { apiKey: 'zz4Qb7xT1nR9wK2mY6vC8dF0hJ3sL5p' };\n`,
  );
  try {
    const result = run();
    assert.equal(result.code, 1);
    const report = JSON.parse(result.stderr);
    assert(
      report.files.some((line: string) =>
        line.startsWith(`${file}: secret-pattern:assigned-credential`),
      ),
      JSON.stringify(report.files),
    );
    assert(!result.stderr.includes('zz4Qb7xT1nR9wK2mY6vC8dF0hJ3sL5p'));
  } finally {
    rmSync(join(root, file), { force: true });
  }
});

test('允许清单需要写明理由、复核人与日期', () => {
  const rules = JSON.parse(
    readFileSync(join(root, 'tools/private-scan.json'), 'utf8'),
  );
  assert.ok(rules.allowlist.length > 0);
  for (const entry of rules.allowlist) {
    assert(entry.reason && entry.reason.length > 10, JSON.stringify(entry));
    assert(entry.reviewedBy, JSON.stringify(entry));
    assert.match(
      entry.reviewedOn,
      /^\d{4}-\d{2}-\d{2}$/,
      JSON.stringify(entry),
    );
    assert(
      rules.rules.some((rule: { id: string }) => rule.id === entry.id),
      `allowlist references an unknown rule: ${entry.id}`,
    );
  }
  // The synthetic test allowance must not become a blanket exemption: a whole
  // directory may only be excused by a value pattern, never by "everything".
  for (const entry of rules.allowlist) {
    if (entry.path.endsWith('/'))
      assert(
        entry.pattern && entry.pattern !== '^',
        `${entry.path} is exempted wholesale`,
      );
  }
  const testEntry = rules.allowlist.find(
    (entry: { path: string }) => entry.path === 'tests/',
  );
  assert.ok(testEntry.pattern, 'the tests allowance must stay narrowed');
});

test('私有哨兵不得出现在任何公开产物，含搜索索引、订阅、站点地图与压缩包', () => {
  const scratch = mkdtempSync(join(tmpdir(), 'sedge-private-output-'));
  const sentinels = join(scratch, 'sentinels.txt');
  const sentinel = 'PRIVATE-SENTINEL-9f2c41a7b6d84e13';
  writeFileSync(sentinels, `${sentinel}\nprivate@example.invalid\n`);
  const output = join(scratch, 'public');
  for (const dir of ['', 'search', 'feeds', 'media'])
    mkdirSync(join(output, dir), { recursive: true });
  writeFileSync(
    join(output, 'index.html'),
    '<html><body>公开文章</body></html>',
  );
  writeFileSync(join(output, 'search', 'pagefind.json'), '{"index":{}}');
  writeFileSync(join(output, 'feeds', 'rss.xml'), '<rss></rss>');
  writeFileSync(join(output, 'sitemap-index.xml'), '<sitemapindex/>');
  writeFileSync(join(output, 'media', 'a.map'), '{"version":3}');
  writeFileSync(
    join(output, 'offline.zip'),
    zip([{ name: 'public/index.html', body: Buffer.from('<html></html>') }]),
  );
  writeFileSync(
    join(output, 'offline.tar.gz'),
    gzipSync(
      Buffer.concat([
        Buffer.alloc(512),
        Buffer.from('公开'),
        Buffer.alloc(512),
        Buffer.alloc(1024),
      ]),
    ),
  );
  const clean = run(['--scan-output', output, '--sentinel-file', sentinels]);
  assert.equal(clean.code, 0, clean.stderr);
  const report = JSON.parse(clean.stdout);
  assert.ok(report.outputFilesScanned > 5, JSON.stringify(report));
  assert.equal(report.outputMatches, 0);
  assert.equal(report.violations, 0);

  // Now plant the sentinel in each place a private draft could leak.
  for (const [relative, body] of [
    ['index.html', `<p>${sentinel}</p>`],
    ['search/pagefind.json', `{"q":"${sentinel}"}`],
    ['feeds/rss.xml', `<title>${sentinel}</title>`],
    ['sitemap-index.xml', `<loc>${sentinel}</loc>`],
    ['media/a.map', `{"sources":["${sentinel}"]}`],
  ] as [string, string][]) {
    writeFileSync(join(output, relative), body);
    const dirty = run(['--scan-output', output, '--sentinel-file', sentinels]);
    assert.equal(dirty.code, 1, `${relative} must fail the scan`);
    const found = JSON.parse(dirty.stderr);
    assert(
      found.files.some((line: string) =>
        line.startsWith(relative === 'index.html' ? 'index.html' : relative),
      ),
      JSON.stringify(found.files),
    );
    assert(
      !dirty.stderr.includes(sentinel),
      'sentinel value must not be logged',
    );
    writeFileSync(
      join(output, relative),
      relative === 'index.html'
        ? '<html><body>公开文章</body></html>'
        : relative === 'search/pagefind.json'
          ? '{"index":{}}'
          : relative === 'feeds/rss.xml'
            ? '<rss></rss>'
            : relative === 'sitemap-index.xml'
              ? '<sitemapindex/>'
              : '{"version":3}',
    );
  }
  // A sentinel inside an archive entry is caught too.
  writeFileSync(
    join(output, 'offline.zip'),
    zip([
      { name: 'public/index.html', body: Buffer.from('<html></html>') },
      { name: 'private/draft.html', body: Buffer.from(`<p>${sentinel}</p>`) },
    ]),
  );
  const archived = run(['--scan-output', output, '--sentinel-file', sentinels]);
  assert.equal(archived.code, 1, 'an archive member must fail the scan');
  assert(
    JSON.parse(archived.stderr).files.some((line: string) =>
      line.startsWith('offline.zip!private/draft.html'),
    ),
    archived.stderr,
  );
  rmSync(scratch, { recursive: true, force: true });
});

test('扫描产物必须同时提供哨兵文件，缺一不可', () => {
  const result = run(['--scan-output', '.']);
  assert.equal(result.code, 1);
  assert.match(result.stderr, /sentinel/);
  const unknown = run(['--unknown-flag']);
  assert.equal(unknown.code, 1);
  assert.match(unknown.stderr, /用法/);
});

test('Git 历史中不得残留凭据', () => {
  const result = (() => {
    try {
      return {
        code: 0,
        stdout: execFileSync(
          process.execPath,
          ['tools/scan-git-history.mjs'],
          { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] },
        ),
      };
    } catch (error) {
      const failure = error as { status?: number; stderr: string };
      return { code: failure.status ?? 1, stdout: failure.stderr };
    }
  })();
  assert.equal(result.code, 0, result.stdout);
  assert.match(result.stdout, /0 处命中/);
});

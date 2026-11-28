#!/usr/bin/env node
// Per-route bundle budget gate for apps/admin. Runs after `vite build` and
// fails the build when an emitted chunk outgrows the budget committed in
// apps/admin/bundle-budget.json.
import { readFile, readdir, stat } from 'node:fs/promises';
import { gzipSync } from 'node:zlib';
import { join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const repo = resolve(fileURLToPath(new URL('..', import.meta.url)));
const CHUNK_EXTENSIONS = new Set(['.js', '.css']);

const argument = (name, fallback) => {
  const index = process.argv.indexOf(name);
  return index > -1 && process.argv[index + 1]
    ? resolve(process.argv[index + 1])
    : fallback;
};

const dist = argument('--dist', resolve(repo, 'apps/admin/dist'));
const configPath = argument(
  '--budget',
  resolve(repo, 'apps/admin/bundle-budget.json'),
);

const kib = (bytes) => `${(bytes / 1024).toFixed(1)} KiB`;
const globToRegExp = (glob) =>
  new RegExp(
    `^${glob
      .split('')
      .map((character) =>
        character === '*'
          ? '.*'
          : character === '?'
            ? '.'
            : character.replace(/[.*+?^${}()|[\]\\]/, '\\$&'),
      )
      .join('')}$`,
  );

async function readFail(path, hint) {
  try {
    return JSON.parse(await readFile(path, 'utf8'));
  } catch (error) {
    if (error?.code === 'ENOENT')
      throw new Error(`${relative(repo, path)} 不存在。${hint}`);
    throw new Error(
      `${relative(repo, path)} 解析失败：${error?.message || error}`,
    );
  }
}

async function main() {
  const config = await readFail(configPath, '预算配置缺失，无法检查。');
  const manifest = await readFail(
    join(dist, '.vite/manifest.json'),
    '请先运行 npm run build -w @sedge/admin，并在 apps/admin/vite.config.ts 中开启 build.manifest。',
  );

  for (const key of ['chunks', 'default', 'total'])
    if (!config[key] || typeof config[key] !== 'object')
      throw new Error(`bundle-budget.json 缺少 ${key} 预算段。`);
  for (const [pattern, budget] of [
    ...Object.entries(config.chunks),
    ['(default)', config.default],
    ['(total)', config.total],
  ])
    for (const limit of ['raw', 'gzip'])
      if (!Number.isFinite(budget?.[limit]) || budget[limit] <= 0)
        throw new Error(
          `bundle-budget.json 中 ${pattern} 缺少有效的 ${limit} 字节上限。`,
        );

  const byFile = new Map();
  // The manifest also lists copied static assets (KaTeX fonts); only the JS and
  // CSS it emits are budgeted here.
  const isChunk = (file) =>
    CHUNK_EXTENSIONS.has(file.slice(file.lastIndexOf('.')));
  const record = (file) => {
    const key = file.split('\\').join('/');
    if (!isChunk(key) || byFile.has(key)) return byFile.get(key);
    byFile.set(key, { file: key, sources: [], entry: false, dynamic: false });
    return byFile.get(key);
  };

  for (const [source, value] of Object.entries(manifest)) {
    if (!value?.file) continue;
    const chunk = record(value.file);
    if (!chunk) continue;
    if (!chunk.sources.includes(source)) chunk.sources.push(source);
    if (value.isEntry) chunk.entry = true;
    if (value.isDynamicEntry) chunk.dynamic = true;
    for (const asset of value.css || []) record(asset);
  }

  // Vite 8.4 起把 worker 及其子 chunk 也写进 manifest，键带 `_worker_assets/`
  // 前缀且不带 isEntry，所以它们不会进首屏计算，但会带上 sources。8.3 及更早
  // 完全不写，因此仍要扫目录兜底：产物里存在而 manifest 未登记的分包按未归属
  // 处理，而不是忽略。record() 按文件名去重，两种来源不会重复计数。
  const assets = join(dist, 'assets');
  let emitted = [];
  try {
    emitted = await readdir(assets);
  } catch (error) {
    if (error?.code !== 'ENOENT') throw error;
  }
  for (const name of emitted) {
    if (!isChunk(name)) continue;
    record(join('assets', name));
  }

  for (const chunk of byFile.values()) {
    const path = join(dist, chunk.file);
    const info = await stat(path).catch(() => null);
    if (!info) throw new Error(`清单引用了不存在的产物：${chunk.file}`);
    const body = await readFile(path);
    chunk.bytes = info.size;
    chunk.gzip = gzipSync(body, { level: 9 }).length;
  }

  // Eager cost of an entry: the chunk itself, its static imports and their CSS.
  function eagerClosure(source, seen = new Set(), files = new Set()) {
    if (seen.has(source)) return files;
    seen.add(source);
    const value = manifest[source];
    if (!value) return files;
    for (const imported of value.imports || [])
      eagerClosure(imported, seen, files);
    if (value.file) files.add(record(value.file).file);
    for (const asset of value.css || []) files.add(record(asset).file);
    return files;
  }

  const eager = new Set();
  for (const [source, value] of Object.entries(manifest))
    if (value?.isEntry)
      for (const file of eagerClosure(source)) eager.add(file);

  const patterns = Object.entries(config.chunks).map(([pattern, budget]) => ({
    pattern,
    budget,
    test: globToRegExp(pattern),
  }));

  const identifiersOf = (chunk) => [
    chunk.file,
    chunk.file.split('/').pop(),
    ...chunk.sources,
  ];

  function budgetFor(chunk) {
    const identifiers = identifiersOf(chunk);
    for (const { pattern, budget, test } of patterns)
      if (identifiers.some((identifier) => identifier && test.test(identifier)))
        return { pattern, budget };
    return { pattern: '(default)', budget: config.default };
  }

  const rows = [...byFile.values()]
    .map((chunk) => ({ chunk, ...budgetFor(chunk) }))
    .sort((a, b) => b.chunk.bytes - a.chunk.bytes);

  const failures = [];
  const check = (label, bytes, limit) => {
    if (bytes > limit) failures.push(`${label}: ${kib(bytes)} > ${kib(limit)}`);
    return bytes > limit;
  };
  // Every chunk is measured, including the ones kept out of the printed table.
  const verdicts = new Map(
    rows.map((row) => [
      row.chunk.file,
      {
        raw: check(
          `${row.pattern} / ${row.chunk.file} raw`,
          row.chunk.bytes,
          row.budget.raw,
        ),
        gzip: check(
          `${row.pattern} / ${row.chunk.file} gzip`,
          row.chunk.gzip,
          row.budget.gzip,
        ),
      },
    ]),
  );

  const pad = (value, width) => String(value).padEnd(width);
  const DEFAULT_ROWS = 20;
  const named = rows.filter((row) => row.pattern !== '(default)');
  const rest = rows.filter((row) => row.pattern === '(default)');
  const printed = [...named, ...rest.slice(0, DEFAULT_ROWS)];
  console.log('apps/admin 分包预算检查（apps/admin/bundle-budget.json）\n');
  console.log(
    `${pad('预算', 18)}${pad('产物', 44)}${pad('raw', 11)}${pad('上限', 11)}${pad('gzip', 11)}${pad('上限', 11)}状态`,
  );
  for (const row of printed) {
    const base = row.chunk.file.split('/').pop();
    const source = row.chunk.sources.find((name) => name !== base);
    const name = `${base}${source ? ` <- ${source.split('/').pop()}` : ''}`;
    console.log(
      `${pad(row.pattern, 18)}${pad(name, 44)}${pad(kib(row.chunk.bytes), 11)}${pad(
        kib(row.budget.raw),
        11,
      )}${pad(kib(row.chunk.gzip), 11)}${pad(kib(row.budget.gzip), 11)}${
        verdicts.get(row.chunk.file).raw || verdicts.get(row.chunk.file).gzip
          ? '超出'
          : 'ok'
      }`,
    );
  }
  if (rest.length > DEFAULT_ROWS)
    console.log(
      `（另有 ${rest.length - DEFAULT_ROWS} 个默认预算分包未列出，超限仍会列在末尾）\n`,
    );

  let eagerRaw = 0,
    eagerGzip = 0;
  for (const file of eager) {
    const chunk = byFile.get(file);
    eagerRaw += chunk.bytes;
    eagerGzip += chunk.gzip;
  }
  const totalOverRaw = check('首屏总量 raw', eagerRaw, config.total.raw);
  const totalOverGzip = check('首屏总量 gzip', eagerGzip, config.total.gzip);
  console.log(
    `\n首屏（entry + 静态 import + CSS，${eager.size} 项）：raw ${kib(
      eagerRaw,
    )} / ${kib(config.total.raw)}，gzip ${kib(eagerGzip)} / ${kib(
      config.total.gzip,
    )} -> ${totalOverRaw || totalOverGzip ? '超出' : 'ok'}`,
  );
  console.log(
    `产物合计：${rows.length} 个 JS/CSS 分包，raw ${kib(
      rows.reduce((sum, row) => sum + row.chunk.bytes, 0),
    )}，gzip ${kib(rows.reduce((sum, row) => sum + row.chunk.gzip, 0))}`,
  );

  const unused = patterns.filter(
    ({ test }) =>
      !rows.some((row) =>
        identifiersOf(row.chunk).some((id) => id && test.test(id)),
      ),
  );
  if (unused.length) {
    console.log(
      `\n警告：以下预算没有匹配到任何产物，规则可能已失效：${unused
        .map(({ pattern }) => pattern)
        .join('、')}`,
    );
  }

  console.log('');
  for (const [pattern, budget] of [
    ...Object.entries(config.chunks),
    ['(default)', config.default],
    ['(total)', config.total],
  ])
    if (budget.note) console.log(`  ${pattern}: ${budget.note}`);

  if (failures.length) {
    console.error('\n分包预算超限：');
    for (const failure of failures) console.error(`  - ${failure}`);
    console.error(
      '\n请拆分该依赖或调整 apps/admin/bundle-budget.json，不要直接抬高 chunkSizeWarningLimit。',
    );
    process.exitCode = 1;
  } else console.log('\n分包预算检查通过。');
}

main().catch((error) => {
  console.error(`分包预算检查无法完成：${error?.message || error}`);
  process.exitCode = 1;
});

// Read-only recheck of the legacy media referenced by the export.
//
// It answers one question per URL: is it still reachable, and what should the
// operator do about it? It never uploads, never rewrites the site and never
// stores the fetched bytes. The historical audit (2026-09-05) used the same
// shape: no Referer, six in flight, Range first and a plain GET for failures.
import { readFile, writeFile, mkdir } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

const root = fileURLToPath(new URL('../../', import.meta.url));
const out = path.join(root, '.local/preflight');
const READ_LIMIT = 64 * 1024;
const TIMEOUT_MS = 15000;
const CONCURRENCY = 6;

const args = process.argv.slice(2);
const flag = name => {
  const index = args.indexOf(name);
  return index < 0 ? undefined : args[index + 1];
};

// The suggestion is deliberately coarse: the operator decides, this only sorts
// the list into "nothing to do", "find the original" and "try again later".
function suggest(status, error) {
  if (error) return 'retry-later';
  if (status >= 200 && status < 300) return 'keep';
  if (status === 403 || status === 451) return 'restore-or-replace';
  if (status === 404 || status === 410 || status === 424) return 'replace';
  if (status === 429) return 'retry-later';
  if (status >= 300 && status < 400) return 'update-url';
  if (status >= 500) return 'retry-later';
  return 'inspect';
}

function hostOf(url) {
  try {
    return new URL(url).hostname;
  } catch {
    return 'invalid';
  }
}

async function readSmall(response) {
  let bytes = 0;
  if (!response.body) return 0;
  for await (const chunk of response.body) {
    bytes += chunk.length;
    if (bytes >= READ_LIMIT) break;
  }
  await response.body.cancel().catch(() => {});
  return bytes;
}

async function attempt(url, range) {
  const response = await fetch(url, {
    headers: range ? { Range: 'bytes=0-65535' } : {},
    redirect: 'manual',
    signal: AbortSignal.timeout(TIMEOUT_MS),
  });
  const bytes = await readSmall(response);
  return {
    status: response.status,
    contentType: response.headers.get('content-type') || '',
    location: response.headers.get('location') || '',
    bytesRead: bytes,
  };
}

async function probe(url) {
  try {
    const ranged = await attempt(url, true);
    if (ranged.status < 400) return { ...ranged, mode: 'range' };
    // A failed range request says nothing about the object: retry the way a
    // browser would before calling the link dead.
    const plain = await attempt(url, false);
    return { ...plain, mode: 'plain' };
  } catch (error) {
    return {
      status: 0,
      contentType: '',
      location: '',
      bytesRead: 0,
      mode: 'none',
      error: error?.name || 'fetch-failed',
    };
  }
}

async function pool(items, worker) {
  const results = new Array(items.length);
  let cursor = 0;
  const runners = Array.from({ length: Math.min(CONCURRENCY, items.length) }, async () => {
    while (cursor < items.length) {
      const index = cursor++;
      results[index] = await worker(items[index]);
    }
  });
  await Promise.all(runners);
  return results;
}

const inventoryPath = path.resolve(
  root,
  flag('--inventory') || '.local/preflight/import-inventory.json',
);
let urls;
if (flag('--urls')) {
  const raw = await readFile(path.resolve(root, flag('--urls')), 'utf8');
  urls = raw.trim().startsWith('[') ? JSON.parse(raw) : raw.split(/\r?\n/);
} else {
  const inventory = JSON.parse(await readFile(inventoryPath, 'utf8'));
  urls = inventory.records.flatMap(record => record.mediaUrls || []);
}
const unique = [...new Set(urls.map(String).filter(Boolean))].sort();
if (unique.length === 0) {
  console.error('没有可核查的媒体地址；先运行 npm run inventory');
  process.exit(1);
}

const startedAt = new Date().toISOString();
const entries = await pool(unique, async url => {
  const result = await probe(url);
  return {
    url,
    host: hostOf(url),
    status: result.status,
    mode: result.mode,
    contentType: result.contentType,
    location: result.location,
    bytesRead: result.bytesRead,
    error: result.error || '',
    suggestion: suggest(result.status, result.error),
  };
});

const bySuggestion = {};
const byHost = {};
for (const entry of entries) {
  bySuggestion[entry.suggestion] = (bySuggestion[entry.suggestion] || 0) + 1;
  const host = (byHost[entry.host] ||= { urls: 0, keep: 0, bad: 0 });
  host.urls++;
  if (entry.suggestion === 'keep') host.keep++;
  else host.bad++;
}

await mkdir(out, { recursive: true, mode: 0o700 });
const reportPath = path.join(
  out,
  `media-recheck-${startedAt.slice(0, 10)}.json`,
);
await writeFile(
  reportPath,
  JSON.stringify({ startedAt, inventory: inventoryPath, total: entries.length, bySuggestion, byHost, entries }, null, 2) + '\n',
  { mode: 0o600 },
);

const rows = entries
  .map(e => `| ${e.url} | ${e.status || e.error} | ${e.mode} | ${e.suggestion} |`)
  .join('\n');
console.log(
  [
    `# 旧媒体复核 ${startedAt.slice(0, 10)}`,
    '',
    `共 ${entries.length} 个去重地址。`,
    '',
    '| 建议 | 数量 |',
    '| --- | ---: |',
    ...Object.entries(bySuggestion)
      .sort((a, b) => b[1] - a[1])
      .map(([k, v]) => `| ${k} | ${v} |`),
    '',
    '| 宿主 | 地址数 | 可用 | 需处理 |',
    '| --- | ---: | ---: | ---: |',
    ...Object.entries(byHost)
      .sort((a, b) => b[1].urls - a[1].urls)
      .map(([k, v]) => `| ${k} | ${v.urls} | ${v.keep} | ${v.bad} |`),
    '',
    '| 地址 | 状态 | 探测方式 | 建议 |',
    '| --- | ---: | --- | --- |',
    rows,
    '',
    `明细：${path.relative(root, reportPath)}`,
  ].join('\n'),
);

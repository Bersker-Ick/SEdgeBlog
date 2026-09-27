import { readdir, stat, writeFile } from 'node:fs/promises';
import { join } from 'node:path';

const PRIVATE_PATH = /^\/(api|admin|preview|_preview)(\/|$)/;
const MEDIA_EXTENSIONS = [
  '.woff',
  '.woff2',
  '.ttf',
  '.otf',
  '.eot',
  '.png',
  '.jpg',
  '.jpeg',
  '.gif',
  '.webp',
  '.avif',
  '.ico',
  '.svg',
  '.mp3',
  '.m4a',
  '.ogg',
  '.wav',
  '.flac',
  '.mp4',
  '.m4v',
  '.webm',
  '.pdf',
  '.zip',
  '.gz',
];

const budgetNumber = (name, fallback) => {
  const raw = process.env[name];
  if (!raw) return fallback;
  const value = Number.parseInt(raw, 10);
  return Number.isSafeInteger(value) && value > 0 ? value : fallback;
};

// The precache shell is what every offline visit pays for. Defaults are
// conservative for a text-first blog: 2 MiB total and 512 KiB per file, both
// overridable so a deliberate growth is recorded rather than hidden.
export const PRECACHE_BUDGET = Object.freeze({
  maxFileBytes: budgetNumber('SEDGE_PWA_PRECACHE_MAX_FILE_BYTES', 512 * 1024),
  maxTotalBytes: budgetNumber(
    'SEDGE_PWA_PRECACHE_MAX_TOTAL_BYTES',
    2 * 1024 * 1024,
  ),
  onDemandMaxFileBytes: budgetNumber(
    'SEDGE_PWA_ON_DEMAND_MAX_FILE_BYTES',
    4 * 1024 * 1024,
  ),
  runtimeMaxEntries: budgetNumber('SEDGE_PWA_RUNTIME_MAX_ENTRIES', 120),
  runtimeMaxBytes: budgetNumber(
    'SEDGE_PWA_RUNTIME_MAX_BYTES',
    24 * 1024 * 1024,
  ),
});

// Ordered, explicit rules. The first match wins, so the private and error-page
// exclusions stay ahead of anything that could be pulled into the shell.
export const PRECACHE_RULES = Object.freeze([
  {
    id: 'private',
    class: 'excluded',
    reason: 'private-path',
    paths: PRIVATE_PATH,
  },
  {
    id: 'release-probe',
    class: 'excluded',
    reason: 'release-probe',
    paths: /^\/release-version\.json$/,
  },
  {
    id: 'error-page',
    class: 'excluded',
    reason: 'error-page',
    paths: /^\/(404\.html|404\/)/,
  },
  {
    id: 'worker-artifact',
    class: 'excluded',
    reason: 'worker-artifact',
    paths: /^\/(sw\.js|pwa-precache\.json)$/,
  },
  {
    id: 'search-index',
    class: 'on-demand',
    reason: 'search-index',
    paths: /^\/pagefind(\/|$)/,
  },
  {
    id: 'app-entry',
    class: 'shell',
    critical: true,
    reason: 'app-entry',
    paths: /^\/(index\.html)?$/,
  },
  {
    id: 'webmanifest',
    class: 'shell',
    critical: true,
    reason: 'webmanifest',
    paths: /^\/manifest\.webmanifest$/,
  },
  {
    id: 'icon',
    class: 'shell',
    critical: true,
    reason: 'icon',
    paths: /^\/favicon\.[a-z0-9]+$/i,
  },
  {
    id: 'oversize',
    class: 'on-demand',
    reason: 'oversize',
    minBytes: (budget) => budget.onDemandMaxFileBytes,
  },
  {
    id: 'stylesheet',
    class: 'shell',
    critical: true,
    reason: 'stylesheet',
    extensions: ['.css'],
  },
  {
    id: 'script-entry',
    class: 'shell',
    // Scripts enhance an already rendered page, so a missing optional chunk
    // must not fail the offline shell.
    critical: false,
    reason: 'script-entry',
    extensions: ['.js'],
  },
  {
    id: 'content-page',
    class: 'on-demand',
    reason: 'content-page',
    extensions: ['.html'],
  },
  {
    id: 'media',
    class: 'on-demand',
    reason: 'media',
    extensions: MEDIA_EXTENSIONS,
  },
  {
    id: 'feed-or-index',
    class: 'on-demand',
    reason: 'feed-or-index',
    extensions: ['.xml', '.json', '.txt', '.atom', '.rss', '.webmanifest'],
  },
  { id: 'unclassified', class: 'on-demand', reason: 'unclassified' },
]);

const extensionOf = (path) => {
  const name = path.slice(path.lastIndexOf('/') + 1).toLowerCase();
  const dot = name.lastIndexOf('.');
  return dot > 0 ? name.slice(dot) : '';
};

export function classify(path, bytes, budget = PRECACHE_BUDGET) {
  const extension = extensionOf(path);
  for (const rule of PRECACHE_RULES) {
    if (rule.paths && !rule.paths.test(path)) continue;
    if (rule.extensions && !rule.extensions.includes(extension)) continue;
    if (rule.minBytes && bytes < rule.minBytes(budget)) continue;
    return {
      id: rule.id,
      class: rule.class,
      reason: rule.reason,
      critical: rule.critical === true,
    };
  }
  return {
    id: 'unclassified',
    class: 'on-demand',
    reason: 'unclassified',
    critical: false,
  };
}

const canonicalUrl = (path) =>
  path.endsWith('/index.html') ? path.slice(0, -10) : path;

const format = (bytes) =>
  bytes >= 1024 * 1024
    ? `${(bytes / 1024 / 1024).toFixed(2)} MiB`
    : bytes >= 1024
      ? `${(bytes / 1024).toFixed(1)} KiB`
      : `${bytes} B`;

const listFiles = (entries) =>
  entries.map((entry) => `${entry.file} (${format(entry.bytes)})`).join('、');

export async function writePwa(outDir, bundle, options = {}) {
  if (!bundle || bundle.preview || !bundle.settings.enhancements?.pwa) return;
  const budget = { ...PRECACHE_BUDGET, ...(options.budget || {}) };
  const manifest = JSON.stringify({
    id: '/',
    name: bundle.settings.title,
    short_name: bundle.settings.title.slice(0, 20),
    start_url: '/',
    scope: '/',
    display: 'standalone',
    background_color: '#faf9f6',
    theme_color: bundle.settings.accent,
    icons: [
      {
        src: '/favicon.svg',
        sizes: 'any',
        type: 'image/svg+xml',
        purpose: 'any',
      },
    ],
  });
  // Written before the walk so the webmanifest is measured as a real shell entry
  // instead of an assumed one, and so a repeated build stays deterministic.
  await writeFile(join(outDir, 'manifest.webmanifest'), manifest);
  const files = [];
  async function walk(dir, prefix = '') {
    for (const entry of await readdir(dir, { withFileTypes: true })) {
      const path = prefix + '/' + entry.name;
      if (entry.isDirectory()) await walk(join(dir, entry.name), path);
      else
        files.push({
          path,
          bytes: (await stat(join(dir, entry.name))).size,
        });
    }
  }
  await walk(outDir);
  files.sort((a, b) => a.path.localeCompare(b.path));
  const shell = [];
  const onDemand = [];
  const excluded = [];
  for (const file of files) {
    const verdict = classify(file.path, file.bytes, budget);
    const entry = {
      url: canonicalUrl(file.path),
      file: file.path,
      bytes: file.bytes,
      rule: verdict.id,
      reason: verdict.reason,
      ...(verdict.critical ? { critical: true } : {}),
    };
    if (verdict.class === 'shell') shell.push(entry);
    else if (verdict.class === 'excluded') excluded.push(entry);
    else onDemand.push(entry);
  }
  const totalBytes = shell.reduce((sum, entry) => sum + entry.bytes, 0);
  const oversized = shell
    .filter((entry) => entry.bytes > budget.maxFileBytes)
    .sort((a, b) => b.bytes - a.bytes);
  if (oversized.length)
    throw new Error(
      `PWA 预缓存单文件预算超限（${format(oversized[0].bytes)} > ${format(budget.maxFileBytes)}）：` +
        `${listFiles(oversized.slice(0, 5))}` +
        '。请拆分该资源，或显式设置 SEDGE_PWA_PRECACHE_MAX_FILE_BYTES。',
    );
  if (totalBytes > budget.maxTotalBytes)
    throw new Error(
      `PWA 预缓存总量超限（${format(totalBytes)} > ${format(budget.maxTotalBytes)}，共 ${shell.length} 项）：` +
        `${listFiles(
          [...shell].sort((a, b) => b.bytes - a.bytes).slice(0, 5),
        )}` +
        '。请将文章页、媒体或搜索索引改为按需缓存，或显式设置 SEDGE_PWA_PRECACHE_MAX_TOTAL_BYTES。',
    );
  const shellUrls = shell.map((entry) => entry.url);
  const criticalUrls = shell
    .filter((entry) => entry.critical)
    .map((entry) => entry.url);
  const reasons = {};
  for (const entry of onDemand)
    reasons[entry.reason] = (reasons[entry.reason] || 0) + 1;
  await writeFile(
    join(outDir, 'pwa-precache.json'),
    `${JSON.stringify(
      {
        releaseId: bundle.releaseId,
        budget,
        shell: { totalBytes, count: shell.length, urls: shellUrls },
        critical: criticalUrls,
        onDemand: {
          count: onDemand.length,
          bytes: onDemand.reduce((sum, entry) => sum + entry.bytes, 0),
          reasons,
          sample: onDemand.slice(0, 50),
        },
        excluded: {
          count: excluded.length,
          reasons: excluded.reduce((acc, entry) => {
            acc[entry.reason] = (acc[entry.reason] || 0) + 1;
            return acc;
          }, {}),
        },
        rules: PRECACHE_RULES.map((rule) => ({
          id: rule.id,
          class: rule.class,
          reason: rule.reason,
          critical: rule.critical === true,
        })),
      },
      null,
      2,
    )}\n`,
  );
  // Every emitted path stays in the routing table so on-demand pages and media
  // are cached opportunistically; only SHELL is fetched during install.
  const urls = [...shell, ...onDemand].map((entry) => entry.url).sort();
  await writeFile(
    join(outDir, 'sw.js'),
    `const RELEASE=${JSON.stringify(bundle.releaseId)};const CACHE='sedge-public-'+RELEASE;const BUDGET=${JSON.stringify(budget)};const URLS=${JSON.stringify(urls)};const SHELL=${JSON.stringify(shellUrls)};const CRITICAL=${JSON.stringify(criticalUrls)};const CACHE_URLS=new Map();const PINNED=new Set();for(const path of URLS){const url=new URL(path,self.location.origin);CACHE_URLS.set(url.pathname,url.href);if(url.pathname.endsWith('/')){CACHE_URLS.set(url.pathname.slice(0,-1)||'/',url.href);CACHE_URLS.set(url.pathname+'index.html',url.href);}}for(const path of SHELL){const url=CACHE_URLS.get(path);if(url)PINNED.add(new URL(url).pathname);}
 const RUNTIME_BYTES=new Map();
 const absolute=(target,base)=>typeof target==='string'?new URL(target,base).href:target.href;
 const trim=async cache=>{
  try{
   const keys=await cache.keys();
   let bytes=0;for(const size of RUNTIME_BYTES.values())bytes+=size;
   let excessEntries=keys.length-BUDGET.runtimeMaxEntries,excessBytes=bytes-BUDGET.runtimeMaxBytes;
   if(excessEntries<=0&&excessBytes<=0)return;
   // The Cache API lists entries in insertion order, so dropping the oldest
   // unpinned entries approximates LRU without a separate index.
   for(const entry of keys){
    if(excessEntries<=0&&excessBytes<=0)break;
    const path=new URL(entry.url).pathname;
    if(PINNED.has(path))continue;
    await cache.delete(entry);
    excessBytes-=RUNTIME_BYTES.get(path)||0;RUNTIME_BYTES.delete(path);excessEntries--;
   }
  }catch{}
 };
 const store=async(cache,cacheUrl,response)=>{
  await cache.put(cacheUrl,response);
  const header=response.headers.get('content-length'),declared=header?Number(header):0;
  RUNTIME_BYTES.set(new URL(cacheUrl).pathname,Number.isFinite(declared)&&declared>0?declared:0);
  await trim(cache);
 };
 const lookup=async(cache,request,cacheUrl)=>{
  const direct=await cache.match(request,{ignoreSearch:false});
  return direct||cache.match(cacheUrl,{ignoreSearch:false});
 };
 self.addEventListener('install',event=>{event.waitUntil((async()=>{
  const cache=await caches.open(CACHE);
  await Promise.all(SHELL.map(async path=>{
   const target=CACHE_URLS.get(path)||absolute(path,self.location.origin);
   try{
    // addAll is all-or-nothing, so entries are fetched one by one and only a
    // critical shell entry is allowed to fail the install.
    const response=await fetch(target,{cache:'reload'});
    if(!response.ok)throw new Error('HTTP '+response.status);
    await cache.put(target,response);
   }catch(error){
    if(CRITICAL.includes(path))throw error;
    if(typeof console!=='undefined')console.warn('[sedge-sw] optional precache skipped',path,String(error&&error.message||error));
   }
  }));
  await self.skipWaiting();
 })());});
 self.addEventListener('activate',event=>{event.waitUntil(caches.keys().then(keys=>Promise.all(keys.filter(k=>k.startsWith('sedge-public-')&&k!==CACHE).map(k=>caches.delete(k)))).then(()=>self.clients.claim()));});
 self.addEventListener('fetch',event=>{
  const request=event.request,url=new URL(request.url),path=url.pathname,cacheUrl=CACHE_URLS.get(path);
  if(request.method!=='GET'||url.origin!==self.location.origin||/^\\/(api|admin|preview|_preview)(\\/|$)/.test(path)||url.search||!cacheUrl)return;
  event.respondWith((async()=>{
   if(request.mode==='navigate') {
     try {
       const version=await fetch('/release-version.json',{cache:'no-store'});
       if(version.ok) {const current=await version.json();if(current.preview||current.releaseId!==RELEASE){await caches.delete(CACHE);return fetch(request,{cache:'no-store'});}}
     }catch{}
    }
   let response;
   try {response=await fetch(request,{cache:'no-store'});}
   catch {try {const cache=await caches.open(CACHE);const cached=await lookup(cache,request,cacheUrl);if(cached)return cached;}catch{}return new Response('离线时还无法打开此页。请恢复网络后重试。',{status:503,headers:{'Content-Type':'text/plain;charset=utf-8'}});}
   // A quota or storage-access error must never turn a successful network read
   // into stale content or an offline error.
   try {const cache=await caches.open(CACHE);if(response.ok&&(!response.redirected||response.url===cacheUrl))await store(cache,cacheUrl,response.clone());else await cache.delete(cacheUrl);}catch{}
   return response;
  })());
 });\n`,
  );
}

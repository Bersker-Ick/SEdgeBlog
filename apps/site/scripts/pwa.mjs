import { readdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
export async function writePwa(outDir, bundle) {
  if (!bundle || bundle.preview || !bundle.settings.enhancements?.pwa) return;
  const files = [];
  async function walk(dir, prefix = '') {
    for (const entry of await readdir(dir, { withFileTypes: true })) {
      const path = prefix + '/' + entry.name;
      if (entry.isDirectory()) await walk(join(dir, entry.name), path);
      else if (
        !/^\/(api|admin|preview|_preview)(\/|$)/.test(path) &&
        path !== '/release-version.json' &&
        path !== '/404.html' &&
        !path.startsWith('/404/')
      )
        files.push(path);
    }
  }
  await walk(outDir);
  const urls = files.map((p) =>
    p.endsWith('/index.html') ? p.slice(0, -10) : p,
  );
  await writeFile(
    join(outDir, 'manifest.webmanifest'),
    JSON.stringify({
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
    }),
  );
  await writeFile(
    join(outDir, 'sw.js'),
    `const RELEASE=${JSON.stringify(bundle.releaseId)};const CACHE='sedge-public-'+RELEASE;const URLS=${JSON.stringify(urls)};const CACHE_URLS=new Map();for(const path of URLS){const url=new URL(path,self.location.origin);CACHE_URLS.set(url.pathname,url.href);if(url.pathname.endsWith('/')){CACHE_URLS.set(url.pathname.slice(0,-1)||'/',url.href);CACHE_URLS.set(url.pathname+'index.html',url.href);}}
self.addEventListener('install',event=>{event.waitUntil(caches.open(CACHE).then(cache=>cache.addAll(URLS)).then(()=>self.skipWaiting()));});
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
   catch {try {const cache=await caches.open(CACHE);const cached=await cache.match(cacheUrl,{ignoreSearch:false});if(cached)return cached;}catch{}return new Response('离线时还无法打开此页。请恢复网络后重试。',{status:503,headers:{'Content-Type':'text/plain;charset=utf-8'}});}
   // A quota or storage-access error must never turn a successful network read
   // into stale content or an offline error.
   try {const cache=await caches.open(CACHE);if(response.ok&&(!response.redirected||response.url===cacheUrl))await cache.put(cacheUrl,response.clone());else await cache.delete(cacheUrl);}catch{}
   return response;
 })());
});\n`,
  );
}

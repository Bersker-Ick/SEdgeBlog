import { mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { runtimeRoot } from './paths.ts';
import { serveDirectory, type StaticServer } from './static-server.ts';

// apps/site/scripts/pwa.mjs is plain build-time JavaScript. It is imported the
// same indirect way tests/pwa-budget.test.ts imports it, so the checked-in
// tsconfig stays untouched and the generator under test is the shipped one.
const pwaModule = '../../../apps/site/scripts/pwa.mjs';
const {
  writePwa,
}: {
  writePwa: (
    outDir: string,
    bundle: unknown,
    options?: { budget?: Record<string, number> },
  ) => Promise<void>;
} = await import(pwaModule);

export interface PwaFixture {
  origin: string;
  releaseId: string;
  directory: string;
  shellUrls: string[];
  criticalUrls: string[];
  cacheName: string;
  server: StaticServer;
  dispose: () => Promise<void>;
}

const shellPage = `<!doctype html>
<html lang="zh-CN">
  <head>
    <meta charset="utf-8" />
    <title>离线外壳</title>
    <link rel="stylesheet" href="/_astro/shell.css" />
    <link rel="manifest" href="/manifest.webmanifest" />
  </head>
  <body>
    <h1 id="shell-title">离线外壳可用</h1>
    <p id="optional-state">optional-pending</p>
    <script type="module" src="/_astro/optional-extra.js"></script>
    <script>
      navigator.serviceWorker
        .register('/sw.js')
        .then(() => navigator.serviceWorker.ready)
        .then(() => caches.keys())
        .then(async (names) => {
          const name = names.find((entry) => entry.startsWith('sedge-public-'));
          if (!name) throw new Error('precache was not created');
          const cache = await caches.open(name);
          window.__e2eCacheName = name;
          window.__e2eCached = (await cache.keys()).map((request) =>
            new URL(request.url).pathname,
          );
          window.__e2eShellReady = true;
        })
        .catch((error) => {
          window.__e2eShellError = String(error);
        });
    </script>
  </body>
</html>
`;

/**
 * Build a synthetic site output, run the shipped generator over it, and serve it
 * over loopback.
 *
 * `optional-extra.js` is referenced by the page but deliberately never written,
 * so the install step meets a genuine 404 for an optional script entry. The
 * remaining files are the shell the offline journey must still render, and
 * `/article/hello/` is an on-demand page that must not survive offline.
 */
export async function createPwaFixture(port: number): Promise<PwaFixture> {
  const releaseId = 'e2e-pwa-release';
  const directory = join(runtimeRoot, 'pwa-site');
  await rm(directory, { recursive: true, force: true });
  await mkdir(join(directory, 'article', 'hello'), { recursive: true });
  await mkdir(join(directory, '_astro'), { recursive: true });
  await writeFile(join(directory, 'index.html'), shellPage);
  await writeFile(join(directory, '_astro', 'shell.css'), 'h1{color:#123456}');
  await writeFile(
    join(directory, 'favicon.svg'),
    '<svg xmlns="http://www.w3.org/2000/svg"/>',
  );
  await writeFile(
    join(directory, 'article', 'hello', 'index.html'),
    '<!doctype html><title>文章页</title><h1>按需文章页</h1>',
  );
  await writeFile(
    join(directory, 'release-version.json'),
    JSON.stringify({ releaseId, preview: false }),
  );
  await writePwa(directory, {
    releaseId,
    settings: {
      title: '离线外壳测试',
      accent: '#123456',
      // The gate the real build uses before it emits a service worker at all.
      enhancements: { pwa: true },
    },
  });
  const report = JSON.parse(
    await readFile(join(directory, 'pwa-precache.json'), 'utf8'),
  ) as { shell: { urls: string[] }; critical: string[] };
  const server = await serveDirectory(directory, port);
  return {
    origin: server.origin,
    releaseId,
    directory,
    shellUrls: report.shell.urls,
    criticalUrls: report.critical,
    cacheName: `sedge-public-${releaseId}`,
    server,
    dispose: async () => {
      await server.close();
      await rm(directory, { recursive: true, force: true });
    },
  };
}

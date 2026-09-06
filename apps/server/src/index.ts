import { serve } from '@hono/node-server';
import { openDb } from './db.ts';
import { createApp } from './app.ts';
import { startWorker } from './worker.ts';
import { loadLocalEnv } from './config.ts';
import { startThemePreviewServer } from './theme-preview-server.ts';
loadLocalEnv();
const db = openDb();
const app = createApp(db);
const port = Number(process.env.PORT || 3000);
const server = serve({
  fetch: app.fetch,
  hostname: process.env.HOST || '127.0.0.1',
  port,
});
const previewServer = startThemePreviewServer(db);
console.log(JSON.stringify({ event: 'server_listening', port }));
const stop =
  process.env.SEDGE_DISABLE_WORKER === '1' ? async () => {} : startWorker(db);
for (const signal of ['SIGTERM', 'SIGINT'] as const)
  process.on(signal, () => {
    previewServer?.close();
    server.close(async () => {
      await stop();
      db.close();
      process.exit(0);
    });
  });

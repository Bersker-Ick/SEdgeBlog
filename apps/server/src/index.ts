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
const shutdownTimeout = Number(process.env.SEDGE_SHUTDOWN_TIMEOUT_MS || 20000);
// A request still in flight keeps server.close() from settling, so the drain is
// bounded: wait for the grace period, then drop the remaining sockets.
const closeHttpServer = (
  target: {
    close: (callback?: (error?: Error) => void) => unknown;
    closeAllConnections?: () => void;
  },
  grace: number,
) =>
  new Promise<void>((settled) => {
    const timer = setTimeout(() => {
      target.closeAllConnections?.();
      settled();
    }, grace);
    target.close(() => {
      clearTimeout(timer);
      settled();
    });
  });
let stopping = false;
const shutdown = async (reason: string, code: number) => {
  if (stopping) return;
  stopping = true;
  // Backstop: the container stop must never hang on a stuck connection.
  const forced = setTimeout(() => {
    console.error(JSON.stringify({ event: 'shutdown_timeout', reason, port }));
    process.exit(1);
  }, shutdownTimeout);
  try {
    if (previewServer)
      await closeHttpServer(
        previewServer,
        Math.min(5000, Math.floor(shutdownTimeout / 2)),
      );
    await closeHttpServer(
      server,
      Math.min(10000, Math.floor(shutdownTimeout / 2)),
    );
    await stop();
    db.close();
    clearTimeout(forced);
    process.exit(code);
  } catch (error) {
    console.error(
      JSON.stringify({
        event: 'shutdown_error',
        reason,
        kind: error instanceof Error ? error.name : 'Unknown',
      }),
    );
    process.exit(1);
  }
};
for (const signal of ['SIGTERM', 'SIGINT'] as const)
  process.on(signal, () => void shutdown(signal, 0));
// Record the failure and keep the process exit contract instead of continuing
// with a corrupted runtime.
process.on('unhandledRejection', (reason) => {
  console.error(
    JSON.stringify({
      event: 'unhandled_rejection',
      kind: reason instanceof Error ? reason.name : 'Unknown',
      message: reason instanceof Error ? reason.message : String(reason),
    }),
  );
  void shutdown('unhandledRejection', 1);
});
process.on('uncaughtException', (error) => {
  console.error(
    JSON.stringify({
      event: 'uncaught_exception',
      kind: error.name,
      message: error.message,
    }),
  );
  void shutdown('uncaughtException', 1);
});

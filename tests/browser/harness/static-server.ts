import { createServer, type IncomingMessage, type Server } from 'node:http';
import { createReadStream } from 'node:fs';
import { stat } from 'node:fs/promises';
import { join, normalize, resolve } from 'node:path';

const TYPES: Record<string, string> = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.xml': 'application/xml; charset=utf-8',
};

export interface StaticServer {
  origin: string;
  close: () => Promise<void>;
  closed: () => boolean;
  requests: { method: string; path: string; status: number }[];
}

/**
 * Serve one directory over loopback with real 404s for anything absent, so the
 * generated service worker meets a missing optional asset the same way a real
 * deployment would.
 */
export async function serveDirectory(
  directory: string,
  port: number,
): Promise<StaticServer> {
  const root = resolve(directory);
  const requests: { method: string; path: string; status: number }[] = [];
  const server: Server = createServer((request: IncomingMessage, response) => {
    void (async () => {
      const path = decodeURIComponent((request.url || '/').split('?')[0]!);
      const record = (status: number) =>
        requests.push({ method: request.method || 'GET', path, status });
      if (request.method !== 'GET' && request.method !== 'HEAD') {
        record(405);
        response.writeHead(405, { Allow: 'GET, HEAD' }).end();
        return;
      }
      const relative = normalize(path).replace(/^(\.\.[/\\])+/, '');
      let file = join(root, relative);
      if (!file.startsWith(root)) {
        record(403);
        response.writeHead(403).end('forbidden');
        return;
      }
      try {
        // A directory request is served by its index.html, exactly like the
        // static hosts the real site output is deployed to.
        if ((await stat(file)).isDirectory()) file = join(file, 'index.html');
        const info = await stat(file);
        if (!info.isFile()) throw new Error('not a file');
        const type =
          TYPES[file.slice(file.lastIndexOf('.'))] ||
          'application/octet-stream';
        record(200);
        response.writeHead(200, {
          'Content-Type': type,
          'Content-Length': String(info.size),
          'Cache-Control': 'no-store',
        });
        if (request.method === 'HEAD') response.end();
        else createReadStream(file).pipe(response);
      } catch {
        record(404);
        response
          .writeHead(404, { 'Content-Type': 'text/plain; charset=utf-8' })
          .end('not found');
      }
    })();
  });
  await new Promise<void>((done, fail) => {
    server.once('error', fail);
    server.listen(port, '127.0.0.1', done);
  });
  let closed = false;
  return {
    origin: `http://127.0.0.1:${port}`,
    requests,
    closed: () => closed,
    close: async () => {
      if (closed) return;
      closed = true;
      await new Promise<void>((done) => {
        server.closeAllConnections?.();
        server.close(() => done());
      });
    },
  };
}

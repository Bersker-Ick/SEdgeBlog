/** Fixed controller bridge; neither arguments nor arbitrary endpoints allowed. */
import { request } from 'node:http';
import { once } from 'node:events';
async function main() {
  if (process.argv.length > 2) throw new Error('WARM_BRIDGE_ARGUMENTS');
  const iterator = process.stdin[Symbol.asyncIterator](); let header = Buffer.alloc(0), rest = Buffer.alloc(0);
  while (true) {
    const next = await iterator.next(); if (next.done) throw new Error('WARM_BRIDGE_HEADER');
    const chunk = Buffer.from(next.value), boundary = chunk.indexOf(10);
    header = Buffer.concat([header, boundary < 0 ? chunk : chunk.subarray(0, boundary)]);
    if (header.length > 4096) throw new Error('WARM_BRIDGE_HEADER');
    if (boundary >= 0) { rest = chunk.subarray(boundary + 1); break; }
  }
  const value = JSON.parse(header.toString());
  if (!['execute', 'output', 'acknowledge', 'health'].includes(value.action) || (value.action !== 'health' && (!/^[a-f0-9]{64}$/.test(value.executionKey) || !/^[a-f0-9]{64}$/.test(value.inputDigest)))) throw new Error('WARM_BRIDGE_INPUT');
  const path = value.action === 'health' ? '/health' : `/jobs/${value.executionKey}${value.action === 'acknowledge' ? '/acknowledge' : ''}`;
  const responsePromise = new Promise<void>((resolve, reject) => {
    const req = request({ socketPath: '/tmp/sedge-render.sock', path, method: ['execute', 'acknowledge'].includes(value.action) ? 'POST' : 'GET', headers: { 'X-Input-Digest': value.inputDigest || '' } }, async response => {
      try {
        if (response.statusCode !== 200) {
          let bytes = 0; const parts: Buffer[] = [];
          for await (const chunk of response) { bytes += chunk.length; if (bytes > 4096) throw new Error('WARM_BRIDGE_REJECTED'); parts.push(Buffer.from(chunk)); }
          const parsed = JSON.parse(Buffer.concat(parts).toString());
          reject(new Error(/^WARM_[A-Z_]+$/.test(parsed?.error?.code) ? parsed.error.code : 'WARM_BRIDGE_REJECTED')); return;
        }
        for await (const chunk of response) if (!process.stdout.write(chunk)) await once(process.stdout, 'drain');
        resolve();
      } catch (error) { reject(error); }
    });
    req.on('error', reject);
    req.setTimeout(60000, () => req.destroy(new Error('WARM_BRIDGE_TIMEOUT')));
    void (async () => {
      if (value.action === 'execute') {
        if (rest.length && !req.write(rest)) await once(req, 'drain');
        for await (const chunk of { [Symbol.asyncIterator]: () => iterator }) if (!req.write(chunk)) await once(req, 'drain');
      } else if (rest.length || !(await iterator.next()).done) throw new Error('WARM_BRIDGE_TRAILING');
      req.end();
    })().catch(error => { req.destroy(); reject(error); });
  });
  await responsePromise;
}
main().catch((error: unknown) => { const code = error instanceof Error && /^WARM_[A-Z_]+$/.test(error.message) ? error.message : 'WARM_BRIDGE_FAILED'; process.stderr.write(JSON.stringify({ error: { code } }) + '\n'); process.exitCode = 1; });

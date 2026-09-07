import { bodyMediaReferences } from '../packages/render/src/media-references.ts';
/** Trusted render-only process reuse. Theme code never enters this process. */
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import { mkdir, open, readFile, rename, rm, lstat } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { Transform } from 'node:stream';
import { join } from 'node:path';
import { renderContent } from '../packages/render/src/index.ts';
import { receiveExecutorInput, sendExecutorOutput } from './executor-io.ts';

type Receipt = { inputDigest: string; state: 'running' | 'succeeded' | 'failed' | 'acknowledged' };
const jobs = '/work/jobs';
const socket = '/tmp/sedge-render.sock';
async function durableJSON(path: string, value: Receipt) {
  const temporary = path + '.next';
  const file = await open(temporary, 'w', 0o600);
  try { await file.writeFile(JSON.stringify(value)); await file.sync(); } finally { await file.close(); }
  await rename(temporary, path);
}
function fail(response: ServerResponse, status: number, code: string) {
  response.writeHead(status, { 'Content-Type': 'application/json' });
  response.end(JSON.stringify({ error: { code } }));
}
export async function runWarmRenderer() {
  await mkdir(jobs, { recursive: true, mode: 0o700 });
  try { const info = await lstat(socket); if (!info.isSocket()) throw new Error('WARM_SOCKET_INVALID'); await rm(socket); }
  catch (error: any) { if (error.code !== 'ENOENT') throw error; }
  let active = false;
  const serve = async (request: IncomingMessage, response: ServerResponse) => {
    if (request.method === 'GET' && request.url === '/health') {
      response.writeHead(200, { 'Content-Type': 'application/json' }); response.end(JSON.stringify({ schemaVersion: 2, kind: 'render', busy: active })); return;
    }
    const match = /^\/jobs\/([a-f0-9]{64})(?:\/(acknowledge))?$/.exec(request.url || '');
    const digest = String(request.headers['x-input-digest'] || '');
    if (!match || !/^[a-f0-9]{64}$/.test(digest)) { request.resume(); fail(response, 400, 'WARM_INPUT_INVALID'); return; }
    const directory = join(jobs, match[1]), receiptPath = join(directory, 'receipt.json');
    let receipt: Receipt | undefined;
    try { receipt = JSON.parse(await readFile(receiptPath, 'utf8')); }
    catch (error: any) { if (error.code !== 'ENOENT') { request.resume(); fail(response, 409, 'WARM_RESULT_UNKNOWN'); return; } }
    if (receipt && receipt.inputDigest !== digest) { request.resume(); fail(response, 409, 'WARM_INPUT_CONFLICT'); return; }
    if (match[2] === 'acknowledge' && request.method === 'POST') {
      request.resume();
      if (!receipt || !['succeeded', 'failed', 'acknowledged'].includes(receipt.state)) { fail(response, 409, 'WARM_NOT_TERMINAL'); return; }
      // Persist the tombstone before removing bytes. Replays cannot rerun work.
      await durableJSON(receiptPath, { inputDigest: digest, state: 'acknowledged' });
      await rm(join(directory, 'input'), { recursive: true, force: true });
      await rm(join(directory, 'output'), { force: true });
      response.writeHead(200, { 'Content-Type': 'application/json' }); response.end(JSON.stringify({ acknowledged: true })); return;
    }
    if (request.method === 'GET' || receipt) {
      request.resume();
      if (receipt?.state === 'succeeded') { response.setHeader('Content-Type', 'application/octet-stream'); await sendExecutorOutput(join(directory, 'output'), response); response.end(); return; }
      fail(response, receipt ? 409 : 404, receipt?.state === 'acknowledged' ? 'WARM_OUTPUT_RELEASED' : receipt?.state === 'failed' ? 'WARM_RENDER_FAILED' : receipt ? 'WARM_RESULT_UNKNOWN' : 'WARM_NOT_FOUND'); return;
    }
    if (request.method !== 'POST') { request.resume(); fail(response, 405, 'WARM_METHOD'); return; }
    if (active) { request.resume(); fail(response, 429, 'WARM_BUSY'); return; }
    active = true;
    try {
      await mkdir(directory, { mode: 0o700 });
      await durableJSON(receiptPath, { inputDigest: digest, state: 'running' });
      const hash = createHash('sha256'); let bytes = 0;
      const hashing = new Transform({ transform(chunk: Buffer, _encoding, callback) { bytes += chunk.length; if (bytes > 8 * 1024 * 1024 + 65537) { callback(new Error('WARM_INPUT_LIMIT')); return; } hash.update(chunk); callback(null, chunk); } });
      request.on('error', error => hashing.destroy(error)); request.pipe(hashing);
      const manifest = await receiveExecutorInput(hashing, join(directory, 'input'));
      if (manifest.kind !== 'render' || hash.digest('hex') !== digest) throw new Error('WARM_INPUT_DIGEST');
      const input = JSON.parse(await readFile(join(directory, 'input/render.json'), 'utf8'));
      if (!['markdown', 'html'].includes(input.format) || typeof input.body !== 'string' || Array.from(input.body).length > 2_000_000) throw new Error('WARM_RENDER_INPUT');
      const result = input.operation === 'media-references' ? { urls: [...bodyMediaReferences(input.format, input.body)] } : await renderContent(input.format, input.body, { siteUrl: input.siteUrl, mediaManifest: input.mediaManifest });
      const output = await open(join(directory, 'output'), 'wx', 0o600);
      try { await output.writeFile(JSON.stringify(result)); await output.sync(); } finally { await output.close(); }
      await durableJSON(receiptPath, { inputDigest: digest, state: 'succeeded' });
      response.setHeader('Content-Type', 'application/octet-stream'); await sendExecutorOutput(join(directory, 'output'), response); response.end();
    } catch {
      // A completed file remains queryable even if the client disappeared.
      try { const current = JSON.parse(await readFile(receiptPath, 'utf8')); if (current.state === 'running') await durableJSON(receiptPath, { inputDigest: digest, state: 'failed' }); } catch { /* recovery reports unknown */ }
      if (!response.headersSent) fail(response, 500, 'WARM_RENDER_FAILED'); else response.destroy();
    } finally { active = false; }
  };
  const server = createServer((request, response) => { void serve(request, response).catch(() => { if (!response.headersSent) fail(response, 500, 'WARM_IO_FAILED'); else response.destroy(); }); });
  server.headersTimeout = 10000; server.requestTimeout = 60000;
  server.listen(socket);
  for (const signal of ['SIGTERM', 'SIGINT'] as const) process.on(signal, () => server.close(() => process.exit(0)));
}

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { Readable, PassThrough } from 'node:stream';
import { mkdtemp, readFile, rm, readdir, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createHash } from 'node:crypto';
import { receiveExecutorInput, sendExecutorOutput } from '../tools/executor-io.ts';
const sha = (b: Buffer) => createHash('sha256').update(b).digest('hex');
const frame = (b: Buffer, extra = {}) => Buffer.concat([Buffer.from(JSON.stringify({ schemaVersion: 2, kind: 'render', files: [{ name: 'render.json', size: b.length, sha256: sha(b), ...extra }] }) + '\n'), b]);
test('executor transport preserves every byte across fragmented input and framed output', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-executor-'));
  try {
    const bytes = Buffer.from(Array.from({ length: 32768 }, (_, i) => i % 256));
    const input = frame(bytes);
    await receiveExecutorInput(Readable.from(Array.from(input, b => Buffer.from([b]))), dir);
    assert.deepEqual(await readFile(join(dir, 'render.json')), bytes);
    const output = new PassThrough(); const chunks: Buffer[] = [];
    output.on('data', b => chunks.push(Buffer.from(b)));
    await sendExecutorOutput(join(dir, 'render.json'), output);
    const result = Buffer.concat(chunks), boundary = result.indexOf(10);
    assert.deepEqual(JSON.parse(result.subarray(0, boundary).toString()), { schemaVersion: 2, size: bytes.length, sha256: sha(bytes) });
    assert.deepEqual(result.subarray(boundary + 1), bytes);
  } finally { await rm(dir, { recursive: true, force: true }); }
});
test('executor rejects traversal, duplicate roles, truncation, digest mismatch and trailing bytes atomically', async () => {
  const bytes = Buffer.from('test');
  for (const input of [frame(bytes, { name: '../escape' }), frame(bytes, { sha256: '0'.repeat(64) }), frame(bytes).subarray(0, -1), Buffer.concat([frame(bytes), Buffer.from('x')]), Buffer.from(JSON.stringify({ schemaVersion: 2, kind: 'render', files: [{name:'render.json'}, {name:'render.json'}] }) + '\n')]) {
    const dir = await mkdtemp(join(tmpdir(), 'sedge-executor-'));
    try { await assert.rejects(receiveExecutorInput(Readable.from([input]), dir)); assert.deepEqual(await readdir(dir), []); }
    finally { await rm(dir, { recursive: true, force: true }); }
  }
});
test('executor does not overwrite a preexisting role file', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-executor-'));
  try {
    await writeFile(join(dir, 'render.json'), 'retained');
    await assert.rejects(receiveExecutorInput(Readable.from([frame(Buffer.from('replacement'))]), dir));
    assert.equal(await readFile(join(dir, 'render.json'), 'utf8'), 'retained');
  } finally { await rm(dir, { recursive: true, force: true }); }
});

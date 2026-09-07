import { test } from 'node:test';
import assert from 'node:assert/strict';
import { Readable } from 'node:stream';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createHash } from 'node:crypto';
import { receiveExecutorInput } from '../tools/executor-io.ts';

test('legacy image protocol requires explicit image permission and fixed roles', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-legacy-io-'));
  const request = Buffer.from('{"schemaVersion":1,"recipe":{}}'), source = Buffer.from('synthetic bytes');
  const files = [['image.json', request], ['source.bin', source]] as const;
  const manifest = {schemaVersion: 2, kind: 'image', files: files.map(([name, body]) => ({name, size: body.length, sha256: createHash('sha256').update(body).digest('hex')}))};
  const input = Buffer.concat([Buffer.from(JSON.stringify(manifest) + '\n'), request, source]);
  try {
    await assert.rejects(receiveExecutorInput(Readable.from([input]), join(root, 'default')));
    const result = await receiveExecutorInput(Readable.from([input]), join(root, 'explicit'), ['image']);
    assert.equal(result.kind, 'image');
    assert.deepEqual(await readFile(join(root, 'explicit/source.bin')), source);
    manifest.files[1].size = 15 * 1024 * 1024 + 1;
    await assert.rejects(receiveExecutorInput(Readable.from([Buffer.from(JSON.stringify(manifest) + '\n')]), join(root, 'oversized'), ['image']));
  } finally { await rm(root, {recursive: true, force: true}); }
});

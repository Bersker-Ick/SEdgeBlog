import { open, mkdir, rm } from 'node:fs/promises';
import { createReadStream } from 'node:fs';
import { createHash } from 'node:crypto';
import { join } from 'node:path';
import { once } from 'node:events';
import type { Readable, Writable } from 'node:stream';
import type { ExecutorInputManifest, ExecutorOutputHeader } from '../packages/contracts/src/execution.ts';

const roles = {
  image: { 'image.json': 64 * 1024, 'source.bin': 15 * 1024 * 1024 },
  'theme-inspect': { 'theme.zip': 24 * 1024 * 1024 },
  build: { 'bundle.json': 16 * 1024 * 1024, 'theme.zip': 24 * 1024 * 1024 },
  render: { 'render.json': 8 * 1024 * 1024 },
} as const;
/** A bounded cursor retains at most one incoming stream chunk. */
class Cursor {
  private iterator: AsyncIterator<Buffer | string>;
  private pending = Buffer.alloc(0);
  constructor(input: Readable) { this.iterator = input[Symbol.asyncIterator](); }
  async take(max: number): Promise<Buffer | null> {
    if (!this.pending.length) {
      const next = await this.iterator.next();
      if (next.done) return null;
      this.pending = Buffer.from(next.value);
    }
    const result = this.pending.subarray(0, max);
    this.pending = this.pending.subarray(result.length);
    return result;
  }
  async line(limit: number): Promise<Buffer> {
    const parts: Buffer[] = []; let length = 0;
    while (true) {
      const chunk = await this.take(64 * 1024);
      if (!chunk) throw new Error('EXECUTOR_INPUT_TRUNCATED');
      const newline = chunk.indexOf(10);
      const line = newline < 0 ? chunk : chunk.subarray(0, newline);
      length += line.length;
      if (length > limit) throw new Error('EXECUTOR_HEADER_LIMIT');
      parts.push(line);
      if (newline >= 0) {
        this.pending = Buffer.concat([chunk.subarray(newline + 1), this.pending]);
        return Buffer.concat(parts);
      }
    }
  }
}
export async function receiveExecutorInput(input: Readable, directory: string, allowedKinds: readonly (keyof typeof roles)[] = ['build', 'render', 'theme-inspect']): Promise<ExecutorInputManifest> {
  const cursor = new Cursor(input);
  const manifest = JSON.parse((await cursor.line(65536)).toString('utf8')) as ExecutorInputManifest;
  if (!manifest || manifest.schemaVersion !== 2 || !Object.hasOwn(roles, manifest.kind) || !allowedKinds.includes(manifest.kind as keyof typeof roles) || !Array.isArray(manifest.files))
    throw new Error('EXECUTOR_INPUT_MANIFEST');
  const limits: Record<string, number> = roles[manifest.kind as keyof typeof roles];
  if (manifest.files.length !== Object.keys(limits).length) throw new Error('EXECUTOR_INPUT_ROLES');
  const seen = new Set<string>();
  for (const file of manifest.files) {
    if (!file || !Object.hasOwn(limits, file.name) || seen.has(file.name) || !Number.isSafeInteger(file.size) || file.size < 0 || file.size > limits[file.name] || !/^[a-f0-9]{64}$/.test(file.sha256))
      throw new Error('EXECUTOR_INPUT_FILE');
    seen.add(file.name);
  }
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const created: string[] = [];
  try {
    for (const file of manifest.files) {
      const path = join(directory, file.name);
      const output = await open(path, 'wx', 0o600); created.push(path);
      const hash = createHash('sha256'); let remaining = file.size;
      try {
        while (remaining > 0) {
          const chunk = await cursor.take(Math.min(65536, remaining));
          if (!chunk) throw new Error('EXECUTOR_INPUT_TRUNCATED');
          hash.update(chunk);
          let offset = 0;
          while (offset < chunk.length) {
            const { bytesWritten } = await output.write(chunk, offset, chunk.length - offset);
            if (!bytesWritten) throw new Error('EXECUTOR_INPUT_WRITE');
            offset += bytesWritten;
          }
          remaining -= chunk.length;
        }
        if (hash.digest('hex') !== file.sha256) throw new Error('EXECUTOR_INPUT_DIGEST');
        await output.sync();
      } finally { await output.close(); }
    }
    if (await cursor.take(1)) throw new Error('EXECUTOR_INPUT_TRAILING');
    return manifest;
  } catch (error) {
    await Promise.all(created.map(path => rm(path, { force: true })));
    throw error;
  }
}
export async function sendExecutorOutput(path: string, output: Writable): Promise<void> {
  const file = await open(path, 'r');
  try {
    const stat = await file.stat();
    if (!stat.isFile() || stat.size > 96 * 1024 * 1024) throw new Error('EXECUTOR_OUTPUT_LIMIT');
    const hash = createHash('sha256');
    for await (const chunk of createReadStream(path)) hash.update(chunk);
    const header: ExecutorOutputHeader = { schemaVersion: 2, size: stat.size, sha256: hash.digest('hex') };
    if (!output.write(JSON.stringify(header) + '\n')) await once(output, 'drain');
    for await (const chunk of createReadStream(path)) if (!output.write(chunk)) await once(output, 'drain');
  } finally { await file.close(); }
}

import { readFile, writeFile, lstat } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { join } from 'node:path';
import { receiveExecutorInput, sendExecutorOutput } from './executor-io.ts';
import { assetProcessorVersion, processAssetImage } from '../apps/server/src/asset-process.ts';
import { ImageRecipeSchema, ASSET_LIMITS } from '../packages/contracts/src/assets.ts';
import { writeZip } from '../packages/theme-tools/src/zip.ts';

async function main() {
  if (process.getuid?.() !== 1000 || process.versions.node !== '24.20.0')
    throw Error('LEGACY_RUNTIME_INVALID');
  if (process.argv.length === 3 && process.argv[2] === '--version') {
    process.stdout.write(assetProcessorVersion() + '\n');
    return;
  }
  if (process.argv.length !== 2) throw Error('LEGACY_RUNTIME_INVALID');
  const manifest = await receiveExecutorInput(process.stdin, '/work/input', ['image']);
  if (manifest.kind !== 'image') throw Error('LEGACY_IMAGE_KIND');
  const input = JSON.parse(await readFile('/work/input/image.json', 'utf8'));
  if (!input || input.schemaVersion !== 1 || input.processorVersion !== assetProcessorVersion() ||
      Object.keys(input).some(key => !['schemaVersion', 'processorVersion', 'recipe'].includes(key)))
    throw Error('LEGACY_PROCESSOR_MISMATCH');
  const recipe = ImageRecipeSchema.parse(input.recipe);
  const processed = await processAssetImage('/work/input/source.bin', '/work/files', recipe);
  if (processed.processorVersion !== input.processorVersion || !Array.isArray(processed.files) || processed.files.length > 7 || processed.peakRssKiB > 512 * 1024)
    throw Error('LEGACY_OUTPUT_INVALID');
  const result = {
    processorVersion: processed.processorVersion, width: processed.width, height: processed.height,
    animated: processed.animated, peakRssKiB: processed.peakRssKiB, files: processed.files,
  };
  const files = new Map<string, Buffer>([['result.json', Buffer.from(JSON.stringify(result))]]);
  let total = 0;
  const roles = new Set<string>();
  for (const file of processed.files) {
    if (!/^[A-Za-z0-9_.-]+$/.test(file.name) || file.name.includes('..') ||
        !/^(original|preview|responsive-\d+)$/.test(file.role) || roles.has(file.role))
      throw Error('LEGACY_OUTPUT_INVALID');
    roles.add(file.role);
    const path = join('/work/files', file.name), info = await lstat(path);
    if (!info.isFile() || info.isSymbolicLink() || info.size !== file.size || info.size > ASSET_LIMITS.outputBytes)
      throw Error('LEGACY_OUTPUT_INVALID');
    const bytes = await readFile(path);
    if (createHash('sha256').update(bytes).digest('hex') !== file.sha256)
      throw Error('LEGACY_OUTPUT_INVALID');
    total += bytes.length;
    if (total > ASSET_LIMITS.outputBytes) throw Error('LEGACY_OUTPUT_LIMIT');
    files.set('files/' + file.name, bytes);
  }
  if (!roles.has('original')) throw Error('LEGACY_OUTPUT_INVALID');
  await writeFile('/work/result.zip', writeZip(files, true), { flag: 'wx', mode: 0o600 });
  await sendExecutorOutput('/work/result.zip', process.stdout);
}
main().catch(() => {
  process.stderr.write('LEGACY_IMAGE_EXECUTOR_FAILED\n');
  process.exitCode = 1;
});

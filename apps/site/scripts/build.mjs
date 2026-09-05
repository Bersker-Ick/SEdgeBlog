import { build } from 'astro';
import * as pagefind from 'pagefind';
import { fileURLToPath } from 'node:url';
import { resolve } from 'node:path';
const root = fileURLToPath(new URL('../', import.meta.url));
const outDir = process.env.SEDGE_OUTPUT_DIR
  ? resolve(process.env.SEDGE_OUTPUT_DIR)
  : resolve(root, 'dist');
await build({ root });
const { index, errors } = await pagefind.createIndex({});
if (errors.length || !index)
  throw new Error(`Pagefind 初始化失败：${errors.join('; ')}`);
try {
  const added = await index.addDirectory({ path: outDir });
  if (added.errors.length) throw new Error(added.errors.join('; '));
  const written = await index.writeFiles({
    outputPath: resolve(outDir, 'pagefind'),
  });
  if (written.errors.length) throw new Error(written.errors.join('; '));
} finally {
  await pagefind.close();
}

import { build } from 'astro';
import { writePwa } from './pwa.mjs';
import * as pagefind from 'pagefind';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { resolve, join } from 'node:path';
import { tmpdir } from 'node:os';
import {
  readFile,
  mkdtemp,
  mkdir,
  symlink,
  writeFile,
  rm,
  cp,
  realpath,
} from 'node:fs/promises';
const root = fileURLToPath(new URL('../', import.meta.url));
const outDir = process.env.SEDGE_OUTPUT_DIR
  ? resolve(process.env.SEDGE_OUTPUT_DIR)
  : resolve(root, 'dist');
const workBase = process.env.SEDGE_THEME_WORK_DIR || tmpdir();
await mkdir(workBase, { recursive: true });
const workRoot = await realpath(await mkdtemp(join(workBase, 'sedge-astro-')));
// Astro 7 stages prerender output relative to cwd and keeps component metadata
// relative to root. Copy the small host runtime into a per-build writable tree.
const originalCwd = process.cwd();
try {
  const runtimeRoot = resolve(root, '../..');
  await writeFile(join(workRoot, 'package.json'), '{"type":"module"}\n');
  await symlink(
    resolve(runtimeRoot, 'node_modules'),
    join(workRoot, 'node_modules'),
    'dir',
  );
  const siteRoot = join(workRoot, 'apps/site');
  await mkdir(siteRoot, { recursive: true });
  for (const file of [
    'src',
    'public',
    'astro.config.mjs',
    'package.json',
    'tsconfig.json',
  ])
    await cp(resolve(root, file), join(siteRoot, file), { recursive: true });
  for (const packageName of ['theme-sdk', 'contracts', 'render'])
    await cp(
      resolve(runtimeRoot, 'packages', packageName),
      join(workRoot, 'packages', packageName),
      { recursive: true },
    );
  if (!process.env.SEDGE_THEME_DIR)
    await cp(
      resolve(runtimeRoot, 'themes/paper'),
      join(workRoot, 'themes/paper'),
      { recursive: true },
    );
  process.chdir(siteRoot);
  // Load the mjs config natively: Vite's config bundler otherwise writes .vite-temp next to node_modules.
  const { default: config } = await import(
    pathToFileURL(join(siteRoot, 'astro.config.mjs')).href
  );
  await build({
    ...config,
    root: siteRoot,
    configFile: false,
    outDir,
    cacheDir: join(workRoot, 'cache'),
    vite: { ...config.vite, cacheDir: join(workRoot, 'vite-cache') },
  });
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
  const bundle = process.env.SEDGE_BUNDLE_PATH
    ? JSON.parse(await readFile(process.env.SEDGE_BUNDLE_PATH, 'utf8'))
    : null;
  await writePwa(outDir, bundle);
} finally {
  process.chdir(originalCwd);
  await rm(workRoot, { recursive: true, force: true });
}

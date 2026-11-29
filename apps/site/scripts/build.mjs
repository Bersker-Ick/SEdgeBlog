import { build } from 'astro';
import { writePwa } from './pwa.mjs';
import * as pagefind from 'pagefind';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { resolve, join } from 'node:path';
import { tmpdir } from 'node:os';
import {
  readFile,
  readdir,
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
const originalThemeDirectory = process.env.SEDGE_THEME_DIR;
try {
  const runtimeRoot = resolve(root, '../..');
  await writeFile(join(workRoot, 'package.json'), '{"type":"module"}\n');
  const hostModules = resolve(runtimeRoot, 'node_modules');
  try {
    await symlink(hostModules, join(workRoot, 'node_modules'), 'dir');
  } catch (error) {
    // Windows without Developer Mode cannot create symlinks. A directory
    // junction needs no privilege and is indistinguishable to Astro.
    if (process.platform !== 'win32' || error?.code !== 'EPERM') throw error;
    await symlink(hostModules, join(workRoot, 'node_modules'), 'junction');
  }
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
  // Astro's client-script metadata is keyed relative to its root. Stage the
  // immutable theme inside that root so external packages with <script> blocks
  // compile identically to builtins, including when TMPDIR is outside the repo.
  const stagedTheme = join(siteRoot, 'theme');
  const themeSource = resolve(
    originalThemeDirectory || resolve(runtimeRoot, 'themes/paper'),
  );
  const ignoredThemeEntries = new Set([
    'node_modules',
    '.git',
    '.sedge',
    '.sedge-toolchain',
    'dist',
    '.astro',
  ]);
  await mkdir(stagedTheme, { recursive: true });
  // The CLI keeps its work directory in theme/.sedge. Copy children separately:
  // fs.cp rejects a root-to-descendant copy before evaluating its filter.
  for (const entry of await readdir(themeSource)) {
    if (ignoredThemeEntries.has(entry)) continue;
    await cp(join(themeSource, entry), join(stagedTheme, entry), {
      recursive: true,
      filter: (source) =>
        !ignoredThemeEntries.has(source.split(/[\\/]/).at(-1)),
    });
  }
  process.env.SEDGE_THEME_DIR = stagedTheme;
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
  if (originalThemeDirectory === undefined) delete process.env.SEDGE_THEME_DIR;
  else process.env.SEDGE_THEME_DIR = originalThemeDirectory;
  process.chdir(originalCwd);
  await removeWorkTree(workRoot);
}

// Windows can still hold a handle inside the work tree right after a build
// (pagefind and vite release asynchronously). The output is already written, so
// a failed cleanup must not turn a successful build into a failure.
async function removeWorkTree(path) {
  for (let attempt = 0; attempt < 5; attempt++) {
    try {
      await rm(path, { recursive: true, force: true });
      return;
    } catch (error) {
      if (attempt === 4) {
        console.warn(
          `临时目录清理失败（已忽略）：${path}（${error?.code || error?.message}）`,
        );
        return;
      }
      await new Promise((resolve) => setTimeout(resolve, 200 * (attempt + 1)));
    }
  }
}

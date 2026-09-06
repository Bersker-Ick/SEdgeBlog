import { defineConfig } from 'astro/config';
import { readFileSync, existsSync, cpSync, mkdirSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
const root = fileURLToPath(new URL('../../', import.meta.url));
const bundlePath = process.env.SEDGE_BUNDLE_PATH;
const bundle = bundlePath ? JSON.parse(readFileSync(bundlePath, 'utf8')) : null;
if (bundle?.schemaVersion === 2 && !process.env.SEDGE_THEME_DIR)
  throw new Error('v2 内容包必须指定已验证主题目录');
const themeDir = resolve(
  process.env.SEDGE_THEME_DIR || resolve(root, 'themes/paper'),
);
const manifest = JSON.parse(
  readFileSync(resolve(themeDir, 'theme.json'), 'utf8'),
);
if (
  bundle?.theme &&
  (manifest.id !== bundle.theme.id || manifest.version !== bundle.theme.version)
)
  throw new Error('主题目录与冻结快照不匹配');
const assetBase = `/_themes/${bundle?.theme?.packageDigest ?? 'builtin-paper'}/`;
const publicDir = resolve(themeDir, 'public');
const outDir = process.env.SEDGE_OUTPUT_DIR
  ? resolve(process.env.SEDGE_OUTPUT_DIR)
  : fileURLToPath(new URL('./dist', import.meta.url));
export default defineConfig({
  ...(process.env.SEDGE_THEME_WORK_DIR
    ? { cacheDir: resolve(process.env.SEDGE_THEME_WORK_DIR, 'astro') }
    : {}),
  output: 'static',
  site: bundle?.settings?.siteUrl || 'http://localhost:4321',
  outDir,
  build: { format: 'directory' },
  trailingSlash: 'ignore',
  integrations: [
    {
      name: 'sedge-theme-assets',
      hooks: {
        'astro:build:done': ({ dir }) => {
          if (existsSync(publicDir)) {
            const destination = resolve(fileURLToPath(dir), assetBase.slice(1));
            mkdirSync(destination, { recursive: true });
            cpSync(publicDir, destination, { recursive: true });
          }
        },
      },
    },
  ],
  vite: {
    ...(process.env.SEDGE_THEME_WORK_DIR
      ? { cacheDir: resolve(process.env.SEDGE_THEME_WORK_DIR, 'vite') }
      : {}),
    resolve: {
      alias: [
        {
          find: 'virtual:sedge-theme',
          replacement: resolve(themeDir, manifest.entry),
        },
        {
          find: '@sedge/theme-sdk/styles.css',
          replacement: resolve(
            root,
            'packages/theme-sdk/src/styles/shared.css',
          ),
        },
        {
          find: /^@sedge\/theme-sdk(?:\/components)?$/,
          replacement: resolve(root, 'packages/theme-sdk/src/index.ts'),
        },
      ],
    },
    server: { fs: { allow: [root, themeDir] } },
    plugins: [
      {
        name: 'sedge-theme-public',
        configureServer(server) {
          // Vite's filesystem middleware keeps dev resources inside its allowed roots.
          server.middlewares.use((req, _res, next) => {
            if (req.url?.startsWith(assetBase)) {
              const suffix = decodeURIComponent(
                req.url.slice(assetBase.length).split('?')[0],
              );
              const target = resolve(publicDir, suffix);
              if (target.startsWith(publicDir + '/') && existsSync(target))
                req.url = '/@fs' + target;
            }
            next();
          });
        },
      },
    ],
  },
});

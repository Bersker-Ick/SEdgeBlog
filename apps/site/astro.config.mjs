import { defineConfig } from 'astro/config';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
const bundlePath = process.env.SEDGE_BUNDLE_PATH;
const bundle = bundlePath ? JSON.parse(readFileSync(bundlePath, 'utf8')) : null;
export default defineConfig({
  output: 'static',
  site: bundle?.settings?.siteUrl || 'http://localhost:4321',
  outDir: process.env.SEDGE_OUTPUT_DIR
    ? resolve(process.env.SEDGE_OUTPUT_DIR)
    : './dist',
  build: { format: 'directory' },
  trailingSlash: 'ignore',
  vite: { server: { fs: { allow: ['../..'] } } },
});

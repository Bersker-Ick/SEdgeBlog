import { createHash } from 'node:crypto';
import { readFileSync, readdirSync, lstatSync, existsSync } from 'node:fs';
import { resolve, join, dirname, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { fail } from './errors.ts';
export const runtimeRoot = resolve(
  dirname(fileURLToPath(import.meta.url)),
  '../../..',
);
export const RUNTIME_NODE_VERSION = '24.20.0';
export function runtimeDigest(): string {
  const files: { path: string; sha256: string }[] = [];
  const hash = (bytes: string | Uint8Array) =>
    createHash('sha256').update(bytes).digest('hex');
  function add(path: string) {
    if (!existsSync(path))
      fail('THEME_RUNTIME_MISSING', '主题构建环境文件缺失');
    const stat = lstatSync(path);
    if (stat.isSymbolicLink())
      fail('THEME_RUNTIME_INVALID', '构建环境源码不能是符号链接');
    if (stat.isDirectory()) {
      for (const entry of readdirSync(path, { withFileTypes: true })) {
        if (
          ['node_modules', 'dist', '.astro', '.sedge', '.local'].includes(
            entry.name,
          ) ||
          entry.name === 'README.md'
        )
          continue;
        add(join(path, entry.name));
      }
    } else if (stat.isFile())
      files.push({
        path: relative(runtimeRoot, path).split('\\').join('/'),
        sha256: hash(readFileSync(path)),
      });
  }
  for (const path of [
    'package-lock.json',
    'apps/site',
    'packages/contracts',
    'packages/render',
    'packages/theme-sdk',
    'packages/theme-tools',
    'tools/theme-runner-entry.ts',
  ])
    add(join(runtimeRoot, path));
  files.sort((a, b) => a.path.localeCompare(b.path, 'en'));
  const local = process.env.SEDGE_THEME_BUILD_MODE === 'trusted-local';
  return hash(
    JSON.stringify({
      profile: 'astro-static-v1',
      node: local ? process.versions.node : RUNTIME_NODE_VERSION,
      platform: local ? process.platform : 'linux',
      architecture: process.arch,
      files,
    }),
  );
}

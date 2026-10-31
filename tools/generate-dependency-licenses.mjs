#!/usr/bin/env node
// 生成 docs/dependency-licenses.json：npm 依赖的许可清单。
//
// 数据只取自 package-lock.json —— 未在当前平台安装的可选二进制（esbuild、
// sharp 各平台包等）也必须出现在清单里，所以不能读 node_modules。
//
// 用法：node tools/generate-dependency-licenses.mjs [--check]
//   --check 只比较，不写文件，发现过期以退出码 1 结束。
import { readFileSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const output = join(root, 'docs/dependency-licenses.json');

function packageName(location) {
  const marker = 'node_modules/';
  const index = location.lastIndexOf(marker);
  return index === -1 ? location : location.slice(index + marker.length);
}

function licenseOf(entry) {
  const value = entry.license;
  if (typeof value === 'string') return value;
  // 老式写法：{ license: { type: 'MIT' } } 或 { licenses: [...] }
  if (value && typeof value === 'object' && typeof value.type === 'string')
    return value.type;
  if (Array.isArray(entry.licenses)) {
    const types = entry.licenses
      .map((item) => (typeof item === 'string' ? item : item?.type))
      .filter(Boolean);
    if (types.length) return types.join(' OR ');
  }
  return null;
}

const lock = JSON.parse(readFileSync(join(root, 'package-lock.json'), 'utf8'));
const packages = Object.entries(lock.packages)
  .filter(([location, entry]) => {
    if (!location || entry.link || !entry.version) return false;
    return licenseOf(entry) !== null;
  })
  .map(([location, entry]) => ({
    name: entry.name || packageName(location),
    version: entry.version,
    license: licenseOf(entry),
    location,
  }))
  // 按 location 排序，使用与 JSON 输出一致的码位比较，保证结果稳定。
  .sort((a, b) =>
    a.location < b.location ? -1 : a.location > b.location ? 1 : 0,
  );

const document = { lockfile: 'package-lock.json', packages };
const text = `${JSON.stringify(document, null, 2)}\n`;

if (process.argv.includes('--check')) {
  const current = readFileSync(output, 'utf8');
  if (current !== text) {
    console.error(
      'docs/dependency-licenses.json 与 package-lock.json 不一致，请重跑本脚本。',
    );
    process.exit(1);
  }
  console.log(`依赖许可清单一致：${packages.length} 个包。`);
} else {
  writeFileSync(output, text);
  console.log(
    `已写入 docs/dependency-licenses.json：${packages.length} 个包。`,
  );
}

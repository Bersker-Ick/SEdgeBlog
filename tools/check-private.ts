import { execFileSync } from 'node:child_process';
import { existsSync, lstatSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';

// CI uses path checks only. Reading local credential sources is an explicit,
// optional comparison step; no secret values or raw subprocess errors are logged.
const checkerPath = './check-repository.mjs';
const { classifyRepositoryPath } = await import(checkerPath);
const root = execFileSync('git', ['rev-parse', '--show-toplevel'], {
  encoding: 'utf8',
}).trim();
const files = [
  ...new Set(
    execFileSync(
      'git',
      ['ls-files', '--cached', '--others', '--exclude-standard', '-z'],
      { cwd: root, encoding: 'utf8' },
    )
      .split('\0')
      .filter(Boolean),
  ),
];
const secrets: string[] = [];
const sources: string[] = [];
const withLocalValues = process.argv.includes('--with-local-values');
if (process.argv.slice(2).some((arg) => arg !== '--with-local-values')) {
  console.error('仅支持 --with-local-values。');
  process.exit(1);
}
if (withLocalValues) {
  const envFile = resolve(root, '.local/cloud.env');
  if (existsSync(envFile)) {
    const text = readFileSync(envFile, 'utf8');
    for (const line of text.split('\n')) {
      const match = line.match(
        /^\s*(?:export\s+)?([A-Z_0-9]+)\s*=\s*(.*?)\s*$/,
      );
      if (match && /(TOKEN|SECRET|PASSWORD|ACCESS_KEY)/.test(match[1])) {
        const raw = match[2];
        const value = /^(["']).*\1$/.test(raw) ? raw.slice(1, -1) : raw;
        if (value.length > 8) secrets.push(value);
      }
    }
    sources.push('cloud-env');
  }
  const rtfFile = resolve(root, '资料/补充/图片对象存储配置.rtf');
  if (existsSync(rtfFile)) {
    if (process.platform !== 'darwin') {
      console.error('本地 RTF 精确值检查需要 macOS textutil。');
      process.exit(1);
    }
    let text: string;
    try {
      text = execFileSync('textutil', ['-convert', 'txt', '-stdout', rtfFile], {
        encoding: 'utf8',
        stdio: ['ignore', 'pipe', 'pipe'],
      });
    } catch {
      console.error('无法读取本地 RTF 检查源。');
      process.exit(1);
    }
    for (const label of ['Access Key ID', 'Access Key Secret']) {
      const pos = text.indexOf(label);
      if (pos >= 0) {
        const value = text
          .slice(pos + label.length)
          .replace(/^\s*\*?\s*/, '')
          .split(/\s/)[0];
        if (value.length > 10) secrets.push(value);
      }
    }
    sources.push('oss-rtf');
  }
  if (!secrets.length) {
    console.error('没有可用于精确比对的本地凭据值；未执行值检查。');
    process.exit(1);
  }
}
const violations: string[] = [];
for (const file of files) {
  const type = classifyRepositoryPath(file);
  if (type) {
    violations.push(`${file}: ${type}`);
    continue;
  }
  if (!withLocalValues) continue;
  const absolute = resolve(root, file);
  if (!existsSync(absolute)) continue;
  if (lstatSync(absolute).isSymbolicLink()) {
    violations.push(`${file}: symlink-not-scanned`);
    continue;
  }
  const data = readFileSync(absolute);
  if (secrets.some((value) => data.includes(Buffer.from(value))))
    violations.push(`${file}: private-value`);
}
if (violations.length) {
  console.error(JSON.stringify({ failed: true, files: violations }));
  process.exit(1);
}
console.log(
  JSON.stringify({
    checkedFiles: files.length,
    mode: withLocalValues ? 'paths-and-local-values' : 'paths-only',
    sources,
    privateValuesChecked: secrets.length,
    violations: 0,
  }),
);

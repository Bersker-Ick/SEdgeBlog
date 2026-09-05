import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
const files = execFileSync('git', ['ls-files', '--cached', '-z'], {
  encoding: 'utf8',
})
  .split('\0')
  .filter(Boolean);
const secrets: string[] = [];
try {
  const text = readFileSync('.local/cloud.env', 'utf8');
  for (const line of text.split('\n')) {
    const eq = line.indexOf('=');
    if (eq > 0 && /(TOKEN|SECRET|PASSWORD|ACCESS_KEY)/.test(line.slice(0, eq)))
      secrets.push(line.slice(eq + 1).trim());
  }
} catch {}
try {
  const text = execFileSync(
    'textutil',
    ['-convert', 'txt', '-stdout', '资料/补充/图片对象存储配置.rtf'],
    { encoding: 'utf8' },
  );
  for (const label of ['Access Key ID', 'Access Key Secret']) {
    const pos = text.indexOf(label);
    if (pos >= 0) {
      const part = text.slice(pos + label.length).replace(/^\s*\*?\s*/, '');
      const value = part.split(/\s/)[0];
      if (value.length > 10) secrets.push(value);
    }
  }
} catch {}
const violations: string[] = [];
for (const file of files) {
  if (
    /(^|\/)\.local\/|^资料\/补充\/|(^|\/)\.env(?:\.|$)/.test(file) &&
    !file.endsWith('.env.example')
  )
    violations.push(file + ': private path');
  const data = readFileSync(file);
  if (secrets.some((s) => s.length > 8 && data.includes(Buffer.from(s))))
    violations.push(file + ': private value');
}
if (violations.length) {
  console.error(JSON.stringify({ failed: true, files: violations }));
  process.exit(1);
}
console.log(
  JSON.stringify({
    checkedFiles: files.length,
    privateValuesChecked: secrets.length,
    violations: 0,
  }),
);

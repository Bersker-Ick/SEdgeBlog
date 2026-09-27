// One-off and repeatable scan of the whole Git history for credentials.
//
// check-private.ts covers the working tree. A secret that was committed once and
// deleted later survives there, so this walks every commit's added lines with
// the same rules from tools/private-scan.json. Only the rule id, the path and a
// short non-reversible fingerprint of the offending commit are printed; no
// matched value, no credential and no raw git output ever reaches the log.
//
//   node tools/scan-git-history.mjs            # report, exit 1 on findings
//   node tools/scan-git-history.mjs --summary  # counts only
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { extname, resolve } from 'node:path';

const root = execFileSync('git', ['rev-parse', '--show-toplevel'], {
  encoding: 'utf8',
}).trim();
const rules = JSON.parse(
  readFileSync(resolve(root, 'tools/private-scan.json'), 'utf8'),
);
const summaryOnly = process.argv.includes('--summary');
const compiled = rules.rules.map((rule) => ({
  ...rule,
  regex: new RegExp(rule.pattern, 'g' + (rule.flags ?? '')),
}));
const textExtensions = new Set(rules.textExtensions);
const scannable = (path) =>
  textExtensions.has(extname(path).replace(/^\./, '').toLowerCase()) ||
  extname(path) === '';

const patch = execFileSync(
  'git',
  ['log', '--all', '-p', '--no-color', '--unified=0', '--no-ext-diff'],
  { cwd: root, encoding: 'utf8', maxBuffer: 1024 * 1024 * 512 },
);

const findings = [];
let path = '';
const commit = (line) => (line.match(/^commit ([0-9a-f]{40})/) || [])[1];
let sha = '';
for (const line of patch.split('\n')) {
  if (line.startsWith('commit ')) {
    sha = commit(line);
    continue;
  }
  if (line.startsWith('+++ b/')) {
    path = line.slice(6);
    continue;
  }
  if (line.startsWith('+++ /dev/null') || !line.startsWith('+')) continue;
  if (!path || !scannable(path)) continue;
  const added = line.slice(1);
  for (const rule of compiled) {
    rule.regex.lastIndex = 0;
    if (!rule.regex.test(added)) continue;
    const allowed = rules.allowlist.some(
      (entry) =>
        entry.id === rule.id &&
        (path === entry.path || path.startsWith(entry.path)) &&
        (!entry.pattern || new RegExp(entry.pattern, 'i').test(added)),
    );
    if (allowed) continue;
    findings.push({
      rule: rule.id,
      reason: rule.reason,
      path,
      commit: sha,
      fingerprint: createHash('sha256')
        .update(added)
        .digest('hex')
        .slice(0, 12),
    });
    break;
  }
}

const unique = new Map(
  findings.map((f) => [`${f.rule}:${f.path}:${f.commit}`, f]),
);
if (!unique.size) {
  console.log(
    `Git 历史扫描：${patch.split('\n').length} 行补丁，0 处命中（规则 ${compiled.length} 条）。`,
  );
  process.exit(0);
}
console.error(
  `Git 历史扫描：发现 ${unique.size} 处历史凭据命中，必须轮换并清除历史。`,
);
if (!summaryOnly)
  for (const f of unique.values())
    console.error(
      `  ${f.rule} ${f.path} @${f.commit.slice(0, 12)} #${f.fingerprint} — ${f.reason}`,
    );
process.exit(1);

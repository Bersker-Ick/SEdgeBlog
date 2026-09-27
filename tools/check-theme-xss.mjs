#!/usr/bin/env node
// Visitor-supplied fields (comment name, website, body, reply context) are plain
// strings. Handing one to Astro's set:html turns a stored comment into script,
// so no theme template may bind such a field to raw HTML. Astro's default
// escaping makes that safe, but default escaping is a per-template convention;
// this scan is the code-level guarantee, and it applies to third-party themes
// exactly as it applies to the built-in ones.
//
// Usage: node tools/check-theme-xss.mjs [root ...]
// With no arguments it scans themes/ and packages/theme-sdk/. Each argument may
// be a theme directory, a single .astro file, or any parent directory.
// Exit code: 0 clean, 1 violations found, 2 the scan itself failed.
import { readdir, readFile, stat } from 'node:fs/promises';
import { join, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

const repo = resolve(fileURLToPath(new URL('..', import.meta.url)));
const DEFAULT_ROOTS = ['themes', 'packages/theme-sdk'];
const SKIPPED = new Set([
  '.astro',
  '.git',
  '.local',
  '.sedge',
  '.sedge-toolchain',
  'dist',
  'node_modules',
  'out',
]);
// A local name holding visitor text matches when it contains one of these, so
// commentBody, visitor_name, replyContext and 留言 are all covered.
const VISITOR_MARKERS = [
  'comment',
  'visitor',
  'reply',
  'replies',
  'guestbook',
  'message',
  '留言',
  '评论',
  '回复',
  '访客',
];
const IDENTIFIER = /[A-Za-z_$][A-Za-z0-9_$]*/g;
const MAX_PROPAGATION_ROUNDS = 8;
const SNIPPET_LIMIT = 120;

function skipString(source, start) {
  const quote = source[start];
  let index = start + 1;
  while (index < source.length) {
    const character = source[index];
    if (character === '\\') {
      index += 2;
      continue;
    }
    if (quote === '`' && character === '$' && source[index + 1] === '{') {
      let depth = 1;
      index += 2;
      while (index < source.length && depth) {
        const inner = source[index];
        if (inner === '"' || inner === "'" || inner === '`') {
          index = skipString(source, index);
          continue;
        }
        if (inner === '{') depth++;
        else if (inner === '}') depth--;
        index++;
      }
      continue;
    }
    if (character === quote) return index + 1;
    if (quote !== '`' && character === '\n') return index;
    index++;
  }
  return index;
}

function readSetHtmlValue(source, from) {
  let start = from;
  while (start < source.length && /\s/.test(source[start])) start++;
  if (source[start] === '=') start++;
  while (start < source.length && /\s/.test(source[start])) start++;
  if (source[start] === '{') {
    let depth = 0;
    let index = start;
    while (index < source.length) {
      const character = source[index];
      if (character === '"' || character === "'" || character === '`') {
        index = skipString(source, index);
        continue;
      }
      if (character === '/' && source[index + 1] === '/') {
        const newline = source.indexOf('\n', index);
        if (newline < 0) return null;
        index = newline + 1;
        continue;
      }
      if (character === '/' && source[index + 1] === '*') {
        const close = source.indexOf('*/', index + 2);
        if (close < 0) return null;
        index = close + 2;
        continue;
      }
      if (character === '{') depth++;
      else if (character === '}' && --depth === 0)
        return source.slice(start + 1, index);
      index++;
    }
    return null;
  }
  if (source[start] === '"' || source[start] === "'" || source[start] === '`')
    return source
      .slice(start + 1, Math.max(start + 1, skipString(source, start) - 1))
      .trim();
  return null;
}

const visitors = (text, names) =>
  (text.match(IDENTIFIER) || []).some(
    (identifier) =>
      names.has(identifier) ||
      VISITOR_MARKERS.some((marker) => identifier.includes(marker)),
  );

// Walk back from a method call to the expression it is called on, so
// `subject.snapshot.comments.map(` and `[...comments].map(` both resolve.
function receiverBefore(source, dotIndex) {
  let index = dotIndex;
  let depth = 0;
  while (index > 0) {
    index--;
    const character = source[index];
    if (character === ']' || character === ')') {
      depth++;
      continue;
    }
    if (character === '[' || character === '(') {
      if (--depth < 0) break;
      continue;
    }
    if (depth > 0) continue;
    if (/[A-Za-z0-9_$.]/.test(character)) continue;
    break;
  }
  return source.slice(index + 1, dotIndex);
}

// Propagate taint from a visitor field into the local names that carry it, so
// `const html = comment.body` and `comments.map((c) => c.body)` are both caught.
function taintedNames(source) {
  const names = new Set();
  const bindings =
    /(?<![=!<>])([A-Za-z_$][A-Za-z0-9_$]*)\s*[^\s=]{0,2}=(?![=>])([^;\n]*)/g;
  const destructured = /\b(?:const|let|var)\s*\{([^{}]*)\}\s*=\s*([^;\n]*)/g;
  const memberCalls =
    /(?<![A-Za-z0-9_$.])([A-Za-z_$][A-Za-z0-9_$]*)\s*\.\s*[A-Za-z_$][A-Za-z0-9_$]*\s*\(([^()]*)\)/g;
  const callbacks =
    /\.\s*(?:map|flatMap|filter|forEach|find|some|every)\s*\(\s*(?:async\s*)?\(\s*([A-Za-z_$][A-Za-z0-9_$]*)/g;
  const loops =
    /\bfor\s*\(\s*(?:const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)\s+of\s+([^)]*)\)/g;
  for (let round = 0; round < MAX_PROPAGATION_ROUNDS; round++) {
    let added = false;
    const learn = (name) => {
      if (name && !names.has(name)) {
        names.add(name);
        added = true;
      }
    };
    for (const match of source.matchAll(bindings))
      if (visitors(match[2], names)) learn(match[1]);
    for (const match of source.matchAll(memberCalls))
      if (visitors(match[2], names)) learn(match[1]);
    for (const match of source.matchAll(destructured))
      if (visitors(match[2], names))
        for (const part of match[1].split(',')) {
          const bound = part.includes(':')
            ? part.slice(part.indexOf(':') + 1)
            : part;
          learn(bound.trim().replace(/^\.\.\./, ''));
        }
    for (const match of source.matchAll(callbacks))
      if (visitors(receiverBefore(source, match.index), names)) learn(match[1]);
    for (const match of source.matchAll(loops))
      if (visitors(match[2], names)) learn(match[1]);
    if (!added) break;
  }
  return names;
}

function position(source, index) {
  const before = source.slice(0, index);
  const line = before.split('\n').length;
  return { line, column: index - (before.lastIndexOf('\n') + 1) + 1 };
}

export function inspectTemplate(name, source) {
  const names = taintedNames(source);
  const findings = [];
  for (const match of source.matchAll(/set:html/g)) {
    const text = readSetHtmlValue(source, match.index + 'set:html'.length);
    if (!text || !visitors(text, names)) continue;
    const at = position(source, match.index);
    findings.push({
      file: name,
      line: at.line,
      column: at.column,
      expression: `set:html={${text}}`
        .replace(/\s+/g, ' ')
        .slice(0, SNIPPET_LIMIT),
    });
  }
  return findings;
}

async function collect(target, files) {
  const info = await stat(target).catch(() => null);
  if (!info) throw new Error(`路径不存在：${target}`);
  if (info.isFile()) {
    if (target.endsWith('.astro')) files.push(target);
    return files;
  }
  for (const entry of await readdir(target, { withFileTypes: true })) {
    if (SKIPPED.has(entry.name)) continue;
    await collect(join(target, entry.name), files);
  }
  return files;
}

async function main() {
  const targets = process.argv.slice(2);
  const unknown = targets.filter((value) => value.startsWith('-'));
  if (unknown.length)
    throw new Error(
      `未知选项：${unknown.join('、')}。用法：check-theme-xss.mjs [路径...]`,
    );
  const roots = (targets.length ? targets : DEFAULT_ROOTS).map((value) =>
    resolve(repo, value),
  );
  const files = [];
  for (const root of roots) await collect(root, files);
  const findings = [];
  for (const file of files.sort())
    findings.push(
      ...inspectTemplate(
        relative(repo, file).split(sep).join('/'),
        await readFile(file, 'utf8'),
      ),
    );
  if (!findings.length) {
    console.log(
      `主题模板 XSS 检查通过：${files.length} 个 .astro 文件（${roots
        .map((root) => relative(repo, root) || '.')
        .join('、')}）。`,
    );
    return;
  }
  console.error('主题模板把访客留言交给 set:html，会形成存储型 XSS：');
  for (const finding of findings)
    console.error(
      `  ${finding.file}:${finding.line}:${finding.column}  ${finding.expression}`,
    );
  console.error(
    '\n留言与访客字段是纯文本，请改用默认转义（{comment.body}）。确实需要富文本时，' +
      '先用受控的 sanitizer 渲染出结果再 set:html，并在此处说明理由。',
  );
  process.exitCode = 1;
}

try {
  await main();
} catch (error) {
  console.error(`主题模板 XSS 检查无法完成：${error?.message || error}`);
  process.exitCode = 2;
}

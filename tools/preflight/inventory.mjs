import { readFile, readdir, mkdir, writeFile } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import matter from 'gray-matter';
// Untrusted exported metadata must never select gray-matter's eval engine.
const frontmatterOptions = {
  engines: {
    javascript: () => { throw new Error('Executable frontmatter is not supported'); },
  },
};
import { parseFragment, parse } from 'parse5';

const root = fileURLToPath(new URL('../../', import.meta.url));
const out = path.join(root, '.local/preflight');
await mkdir(out, { recursive: true, mode: 0o700 });
const exports = (await readdir(path.join(root, '资料/补充'))).filter(name => name.startsWith('export2doc_'));
if (exports.length !== 1) throw new Error('Select exactly one export directory before inventory');
const input = path.join(root, '资料/补充', exports[0]);
const files = (await readdir(input)).filter(name => /\.(md|html)$/.test(name)).sort();
const sha256 = content => createHash('sha256').update(content).digest('hex');
const normalizeTitle = title => String(title).normalize('NFKC').replace(/\s+/g, '').trim();
function walk(node, visitor) {
  visitor(node);
  for (const child of node.childNodes || []) walk(child, visitor);
  if (node.content) walk(node.content, visitor);
}

// Halo exports carry the content type either in frontmatter (`type`/`kind`) or
// as `data-content-type` markers in the body. Anything unrecognised is kept
// verbatim so the importer fails that record instead of importing it as a post.
const KIND_ALIASES = {
  post: 'post', posts: 'post', article: 'post',
  singlepage: 'page', 'single-page': 'page', page: 'page', pages: 'page',
  link: 'link', links: 'link',
  moment: 'moment', moments: 'moment', journal: 'moment',
};
const classify = raw => {
  const value = String(raw).trim().toLowerCase();
  return { kind: KIND_ALIASES[value] ?? value, known: Object.hasOwn(KIND_ALIASES, value) };
};

const records = [];
for (const filename of files) {
  const bytes = await readFile(path.join(input, filename));
  const text = bytes.toString('utf8');
  const record = { filename, bytes: bytes.length, sha256: sha256(bytes), format: filename.endsWith('.md') ? 'markdown' : 'html', warnings: [] };
  let content = text;
  if (record.format === 'markdown') {
    try {
      let parsed;
      try {
        parsed = matter(text, frontmatterOptions);
      } catch {
        // The observed exporter writes an unquoted title ending in `?:`.
        // Recover only that scalar in memory; preserve original bytes and record it.
        const header = /^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/.exec(text);
        const title = header && /^title:\s*(.+:\s*)$/m.exec(header[1]);
        if (!title || /^['"]/.test(title[1])) throw new Error('Unsupported malformed frontmatter');
        const repairedHeader = header[1].replace(title[0], `title: ${JSON.stringify(title[1].trim())}`);
        parsed = matter(text.replace(header[1], repairedHeader), frontmatterOptions);
        record.warnings.push('unquoted-colon-title-recovered-in-memory');
      }
      content = parsed.content;
      record.metadata = {
        title: parsed.data.title ?? null,
        legacyId: parsed.data.id ?? null,
        exportedDateRaw: /^date:\s*(.*)$/m.exec(parsed.matter)?.[1] ?? null,
        author: parsed.data.auther ?? parsed.data.author ?? null,
        permalink: parsed.data.permalink ?? null,
        categories: parsed.data.categories ?? null,
        tags: parsed.data.tags ?? null,
        publicationState: parsed.data.status ?? null,
        type: parsed.data.type ?? parsed.data.kind ?? null,
      };
      if (Object.hasOwn(parsed.data, 'auther')) record.warnings.push('export-field-auther');
    } catch {
      record.warnings.push('frontmatter-parse-error');
    }
  } else record.warnings.push('html-body-only-missing-metadata');
  record.bodySha256 = sha256(content);
  record.tags = {};
  record.contentTypes = {};
  record.legacyHeadingIds = [];
  const mediaUrls = new Set();
  walk(parseFragment(content), node => {
    if (!node.tagName) return;
    record.tags[node.tagName] = (record.tags[node.tagName] || 0) + 1;
    const attrs = Object.fromEntries((node.attrs || []).map(a => [a.name, a.value]));
    if (/^h[1-6]$/.test(node.tagName) && attrs.id) record.legacyHeadingIds.push(attrs.id);
    if (attrs['data-content-type']) record.contentTypes[attrs['data-content-type']] = (record.contentTypes[attrs['data-content-type']] || 0) + 1;
    if (['img', 'video', 'audio', 'source', 'iframe'].includes(node.tagName) && attrs.src) mediaUrls.add(attrs.src);
  });
  if (record.format === 'markdown') {
    for (const match of content.matchAll(/!\[[^\]]*\]\((https?:\/\/[^\s]+?)(?:\s+"[^"]*")?\)/g)) mediaUrls.add(match[1]);
  }
  record.mediaUrls = [...mediaUrls];
  record.kind = 'post';
  record.kindSource = 'default';
  const declared = record.metadata?.type;
  if (typeof declared === 'string' && declared.trim()) {
    const { kind, known } = classify(declared);
    record.kind = kind;
    record.kindSource = 'frontmatter';
    if (!known) record.warnings.push('unknown-content-kind');
  } else {
    const markers = Object.keys(record.contentTypes);
    if (markers.length === 1) {
      const { kind, known } = classify(markers[0]);
      record.kind = kind;
      record.kindSource = 'body';
      if (!known) record.warnings.push('unknown-content-kind');
    } else if (markers.length > 1) {
      record.warnings.push('ambiguous-content-kind');
    }
  }
  record.publicationState = 'unconfirmed';
  records.push(record);
}

let publicMetadata = [];
if (process.argv.includes('--public-metadata')) {
  const paths = JSON.parse(await readFile(path.join(out, 'discovered-public-paths.json'), 'utf8'));
  for (const route of paths) {
    if (!/^\/archives\/[A-Za-z0-9%._~-]+$/.test(route)) continue;
    const url = 'https://www.sorkai.com' + route;
    try {
      const res = await fetch(url, { signal: AbortSignal.timeout(15000), redirect: 'error' });
      if (!res.ok) { publicMetadata.push({ route, status: res.status }); continue; }
      const html = await res.text();
      const entry = { route, status: res.status, fetchedAt: new Date().toISOString() };
      walk(parse(html), node => {
        const attrs = Object.fromEntries((node.attrs || []).map(a => [a.name, a.value]));
        if (node.tagName === 'meta') {
          const field = { 'og:title': 'title', 'article:published_time': 'publishedAt', 'article:modified_time': 'modifiedAt' }[attrs.property];
          if (field) entry[field] = attrs.content;
        }
      });
      publicMetadata.push(entry);
    } catch { publicMetadata.push({ route, status: 'fetch-failed' }); }
  }
  await writeFile(path.join(out, 'public-article-metadata.json'), JSON.stringify(publicMetadata, null, 2) + '\n', { mode: 0o600 });
} else {
  try {
    publicMetadata = JSON.parse(await readFile(path.join(out, 'public-article-metadata.json'), 'utf8'));
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }
}

for (const record of records) {
  const candidates = record.metadata?.permalink
    ? publicMetadata.filter(p => p.route === record.metadata.permalink && p.title)
    : publicMetadata.filter(p => p.title && normalizeTitle(p.title) === normalizeTitle(path.parse(record.filename).name));
  if (candidates.length === 1) {
    record.publicMatch = candidates[0];
    record.publicationState = 'observed-public-not-import-approval';
    if (record.metadata?.exportedDateRaw && !record.metadata.exportedDateRaw.startsWith(candidates[0].publishedAt?.slice(0, 10) ?? 'unknown')) record.warnings.push('export-date-differs-from-public-date-review-timezone-and-semantics');
  } else record.warnings.push(candidates.length > 1 ? 'ambiguous-public-mapping' : 'no-public-mapping-do-not-publish');
}

const routes = records.map(r => r.metadata?.permalink).filter(Boolean);
const uniqueMedia = [...new Set(records.flatMap(r => r.mediaUrls))];
const hosts = {};
for (const url of uniqueMedia) {
  try { const host = new URL(url).hostname; hosts[host] = (hosts[host] || 0) + 1; } catch {}
}
const summary = {
  files: records.length,
  markdown: records.filter(r => r.format === 'markdown').length,
  html: records.filter(r => r.format === 'html').length,
  bytes: records.reduce((sum, r) => sum + r.bytes, 0),
  frontmatterParseErrors: records.filter(r => r.warnings.includes('frontmatter-parse-error')).length,
  recoveredUnquotedTitles: records.filter(r => r.warnings.includes('unquoted-colon-title-recovered-in-memory')).length,
  duplicateExportRoutes: routes.length - new Set(routes).size,
  publicMatched: records.filter(r => r.publicMatch).length,
  publicUnmatched: records.filter(r => !r.publicMatch).length,
  dateDifferences: records.filter(r => r.warnings.some(w => w.startsWith('export-date-differs'))).length,
  uniqueMediaReferences: uniqueMedia.length,
  mediaHosts: hosts,
  kinds: records.reduce((counts, r) => ((counts[r.kind] = (counts[r.kind] || 0) + 1), counts), {}),
  unknownContentKinds: records.filter(r => r.warnings.includes('unknown-content-kind')).length,
};
await writeFile(path.join(out, 'import-inventory.json'), JSON.stringify({ generatedAt: new Date().toISOString(), source: path.relative(root, input), summary, records }, null, 2) + '\n', { mode: 0o600 });
console.log(JSON.stringify(summary, null, 2));

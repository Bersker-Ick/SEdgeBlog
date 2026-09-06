import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync, lstatSync, realpathSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { unified } from 'unified';
import remarkParse from 'remark-parse';

const generatedDirectories = new Set([
  '.sedge',
  '.astro',
  'dist',
  'node_modules',
  'coverage',
  'playwright-report',
  'test-results',
  '.cache',
  '.npm',
  '.pnpm-store',
  '.yarn',
  '.turbo',
  '.vite',
]);

/** Classify repository-relative paths without opening their contents. */
export function classifyRepositoryPath(file) {
  const normalized = file.replaceAll('\\', '/').replace(/^\.\//, '');
  const parts = normalized.split('/');
  const basename = parts.at(-1);
  if (parts.includes('.local') || normalized.startsWith('资料/补充/'))
    return 'private-input';
  if (
    basename === '.env' ||
    (basename.startsWith('.env.') && basename !== '.env.example')
  )
    return 'environment-config';
  if (/\.(?:db|sqlite|sqlite3)(?:-.*)?$/i.test(basename)) return 'database';
  if (/\.(?:pem|key|p12|pfx)$/i.test(basename)) return 'credential-file';
  if (/\.sedge-theme\.zip$/i.test(basename)) return 'theme-package';
  if (parts.some((part) => generatedDirectories.has(part)))
    return 'generated-output';
  if (parts.some((part) => part === 'backups' || part === '.backups'))
    return 'backup';
  if (/\.(?:bak|backup)$/i.test(basename)) return 'backup';
  if (
    basename === '.DS_Store' ||
    basename === 'Thumbs.db' ||
    basename === 'Desktop.ini' ||
    basename.startsWith('._')
  )
    return 'os-metadata';
  if (/\.(?:log|tsbuildinfo)$/i.test(basename)) return 'generated-output';
  if (/\.(?:swp|swo)$|~$/i.test(basename)) return 'editor-temporary-file';
  return null;
}

/** Original source material and historical records do not define current documentation. */
export function isCurrentMarkdown(file) {
  return /\.md$/i.test(file) && !/^(?:资料|docs\/archive)\//.test(file);
}

/** Parse actual Markdown links/images, including reference links, without reading files. */
export function relativeMarkdownLinks(markdown) {
  const tree = unified().use(remarkParse).parse(markdown);
  const definitions = new Map();
  const references = [];
  const urls = [];
  function visit(node) {
    if (node.type === 'definition' && !definitions.has(node.identifier))
      definitions.set(node.identifier, node.url);
    if (node.type === 'link' || node.type === 'image') urls.push(node.url);
    if (node.type === 'linkReference' || node.type === 'imageReference')
      references.push(node.identifier);
    for (const child of node.children ?? []) visit(child);
  }
  visit(tree);
  for (const identifier of references) {
    if (definitions.has(identifier)) urls.push(definitions.get(identifier));
  }
  return [...new Set(urls)].filter(
    (url) => url && !/^(?:[a-z][a-z\d+.-]*:|\/|#|\?)/i.test(url),
  );
}

/** Resolve relative links against a repository-relative document path. Anchors are not checked. */
export function markdownLinkIssues(markdown, documentPath, targetExists) {
  const issues = [];
  for (const url of relativeMarkdownLinks(markdown)) {
    let target;
    try {
      target = decodeURIComponent(url.split(/[?#]/, 1)[0]);
    } catch {
      issues.push({ file: documentPath, type: 'invalid-link-encoding' });
      continue;
    }
    const resolved = path.posix.normalize(
      path.posix.join(path.posix.dirname(documentPath), target),
    );
    if (
      resolved === '..' ||
      resolved.startsWith('../') ||
      path.posix.isAbsolute(resolved) ||
      target.includes('\\') ||
      target.includes('\0')
    ) {
      issues.push({
        file: documentPath,
        target: resolved,
        type: 'link-outside-repository',
      });
    } else if (!targetExists(resolved)) {
      issues.push({
        file: documentPath,
        target: resolved,
        type: 'missing-link-target',
      });
    }
  }
  return issues;
}

function isInside(root, target) {
  const relative = path.relative(root, target);
  return (
    relative === '' ||
    (!relative.startsWith(`..${path.sep}`) &&
      relative !== '..' &&
      !path.isAbsolute(relative))
  );
}

/** Read-only inspection; private paths are rejected before any content reads. */
export function checkRepository(root) {
  const output = execFileSync(
    'git',
    ['ls-files', '--cached', '--others', '--exclude-standard', '-z'],
    { cwd: root, encoding: 'utf8' },
  );
  const files = [...new Set(output.split('\0').filter(Boolean))];
  const issues = [];
  let markdownCount = 0;
  for (const file of files) {
    const type = classifyRepositoryPath(file);
    if (type) {
      issues.push({ file, type });
      continue;
    }
    if (!isCurrentMarkdown(file)) continue;
    const absolute = path.join(root, file);
    // Do not follow a documentation symlink into local/private material.
    if (!existsSync(absolute)) continue;
    if (
      lstatSync(absolute).isSymbolicLink() ||
      !isInside(root, realpathSync(absolute))
    ) {
      issues.push({ file, type: 'documentation-symlink' });
      continue;
    }
    markdownCount += 1;
    issues.push(
      ...markdownLinkIssues(readFileSync(absolute, 'utf8'), file, (target) =>
        existsSync(path.join(root, target)),
      ),
    );
  }
  return { files: files.length, markdown: markdownCount, issues };
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  try {
    const root = execFileSync('git', ['rev-parse', '--show-toplevel'], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    const result = checkRepository(realpathSync(root));
    for (const issue of result.issues) {
      console.error(JSON.stringify(issue));
    }
    if (result.issues.length) {
      process.exitCode = 1;
    } else {
      console.log(
        `仓库检查通过：${result.files} 个路径，${result.markdown} 份当前 Markdown 文档。`,
      );
    }
  } catch {
    console.error(JSON.stringify({ type: 'repository-check-failed' }));
    process.exitCode = 1;
  }
}

import test from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const checkerPath = '../tools/check-repository.mjs';
const {
  classifyRepositoryPath,
  isCurrentMarkdown,
  relativeMarkdownLinks,
  markdownLinkIssues,
} = await import(checkerPath);

test('repository hygiene rejects private and generated paths without excluding source archives or lockfiles', () => {
  for (const file of [
    '资料/补充/原始资料.rtf',
    '.local/private.md',
    'apps/server/.env.production',
    'data/site.sqlite-wal',
    'site.sqlite3-shm',
    'site.db-journal',
    'site.db-recovery',
    'site.sqlite-recovery',
    'site.sqlite3-recovery',
    'tls/server.pem',
    'tls/client.p12',
    'tls/client.pfx',
    'tls/private.key',
    'dream.sedge-theme.zip',
    'apps/site/.astro/content.json',
    'apps/admin/dist/index.html',
    'backups/full.tar.gz',
    '.npm/_cacache/data',
    'apps/admin/test-results/run.json',
    '.DS_Store',
    'Desktop.ini',
    'docs/guide.md.swp',
    'docs/guide.md.swo',
    'docs/guide.md~',
  ])
    assert.ok(classifyRepositoryPath(file), file);
  for (const file of [
    '.env.example',
    'apps/server/.env.example',
    'package-lock.json',
    'tools/preflight/package-lock.json',
    'tests/fixtures/archive.zip',
    'docs/dependency-licenses.json',
    '资料/ARCHITECTURE.md',
    'tools/manage.ts',
    'apps/server/src/backup.ts',
    'docs/backup-operations.md',
  ])
    assert.equal(classifyRepositoryPath(file), null, file);
  assert.equal(
    classifyRepositoryPath('apps\\server\\.local\\source.txt'),
    'private-input',
  );
});

test('repository gitignore protects private and generated paths while preserving examples and distributable source', () => {
  const ignored = [
    '资料/补充/synthetic-input.rtf',
    '.local/synthetic.md',
    '.env',
    '.env.production',
    'apps/server/.env.test',
    'tls/synthetic.pem',
    'tls/synthetic.key',
    'tls/synthetic.p12',
    'tls/synthetic.pfx',
    'data/synthetic.db',
    'data/synthetic.db-wal',
    'data/synthetic.db-recovery',
    'data/synthetic.sqlite',
    'data/synthetic.sqlite-shm',
    'data/synthetic.sqlite-recovery',
    'data/synthetic.sqlite3',
    'data/synthetic.sqlite3-journal',
    'data/synthetic.sqlite3-recovery',
    'backups/synthetic.tar.gz',
    '.backups/synthetic.tar.gz',
    'synthetic.bak',
    'synthetic.backup',
    'synthetic.sedge-theme.zip',
    'node_modules/synthetic/index.js',
    'apps/site/dist/index.html',
    'apps/site/.astro/synthetic.json',
    '.sedge/synthetic.json',
    'synthetic.tsbuildinfo',
    '.cache/synthetic',
    '.npm/synthetic',
    '.pnpm-store/synthetic',
    '.yarn/synthetic',
    '.turbo/synthetic',
    '.vite/synthetic',
    'coverage/synthetic.json',
    'playwright-report/synthetic.html',
    'test-results/synthetic.json',
    'synthetic.log',
    '.DS_Store',
    '._synthetic',
    'Thumbs.db',
    'Desktop.ini',
    'synthetic.swp',
    'synthetic.swo',
    'synthetic~',
  ];
  const kept = [
    '.env.example',
    'apps/server/.env.example',
    'package-lock.json',
    'tools/preflight/package-lock.json',
    'tests/fixtures/synthetic.zip',
    'themes/dream/LICENSE',
    'themes/paper/LICENSE',
    'themes/column/LICENSE',
    'apps/server/src/backup.ts',
    'packages/contracts/src/index.ts',
    'docs/dependency-licenses.json',
    '资料/ARCHITECTURE.md',
    '.vscode/settings.json',
  ];
  const output = execFileSync(
    'git',
    ['-c', 'core.excludesFile=', 'check-ignore', '--no-index', '--stdin', '-z'],
    {
      cwd: fileURLToPath(new URL('../', import.meta.url)),
      encoding: 'utf8',
      input: [...ignored, ...kept].join('\0') + '\0',
    },
  );
  const actual = new Set(output.split('\0').filter(Boolean));
  for (const file of ignored) {
    assert.ok(actual.has(file), `Expected Git to ignore ${file}`);
    assert.ok(
      classifyRepositoryPath(file),
      `Expected checker to reject ${file}`,
    );
  }
  for (const file of kept) {
    assert.equal(actual.has(file), false, `Expected Git to preserve ${file}`);
    assert.equal(
      classifyRepositoryPath(file),
      null,
      `Expected checker to preserve ${file}`,
    );
  }
});

test('Markdown checks parse inline and reference links, skip code and external URLs, and decode local paths', () => {
  const markdown = [
    '[guide](../guide.md#安装)',
    '[space](<../some%20file.md?download=1#part>)',
    '![image][picture]',
    '[picture]: ./image.png',
    '[outside](https://example.com/absent.md)',
    '[mail](mailto:user@example.com)',
    '[anchor](#local)',
    '[route](/api/admin)',
    '`[inline code](missing.md)`',
    '```md',
    '[fenced code](missing.md)',
    '```',
    '    [indented code](missing.md)',
  ].join('\n\n');
  assert.deepEqual(relativeMarkdownLinks(markdown), [
    '../guide.md#安装',
    '../some%20file.md?download=1#part',
    './image.png',
  ]);
  const targets = new Set(['guide.md', 'some file.md', 'docs/image.png']);
  assert.deepEqual(
    markdownLinkIssues(markdown, 'docs/guide.md', (target: string) =>
      targets.has(target),
    ),
    [],
  );
  assert.deepEqual(
    markdownLinkIssues('[missing](gone.md)', 'docs/guide.md', () => false),
    [
      {
        file: 'docs/guide.md',
        target: 'docs/gone.md',
        type: 'missing-link-target',
      },
    ],
  );
});

test('Markdown checks reject invalid encoding and paths escaping the repository and exclude historical sources', () => {
  const issues = markdownLinkIssues(
    '[bad](%zz.md) [escape](../../outside.md)',
    'docs/guide.md',
    () => true,
  );
  assert.deepEqual(
    issues.map((issue: { type: string }) => issue.type),
    ['invalid-link-encoding', 'link-outside-repository'],
  );
  assert.equal(isCurrentMarkdown('资料/ARCHITECTURE.md'), false);
  assert.equal(isCurrentMarkdown('docs/archive/old-plan.md'), false);
  assert.equal(isCurrentMarkdown('docs/operations.md'), true);
});

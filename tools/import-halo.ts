import { readFile, writeFile, mkdir, stat } from 'node:fs/promises';
import { resolve, join, basename, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createHash } from 'node:crypto';
import Database from 'better-sqlite3';
import matter from 'gray-matter';
import { ContentInputSchema, type ContentInput } from '@sedge/contracts';
import { openDb, now, type Db } from '../apps/server/src/db.ts';
import {
  saveContent,
  revisionOf,
  type ContentRow,
} from '../apps/server/src/content.ts';
import { ensureExtensions } from '../apps/server/src/extensions.ts';

// Exported articles are data, including during a dry run. gray-matter's default
// JavaScript engine evaluates frontmatter with the importing process's access.
const frontmatterOptions = {
  engines: {
    javascript: () => {
      throw new Error('Executable frontmatter is not supported');
    },
  },
};

interface ImportOptions {
  inventoryPath: string;
  apply?: boolean;
  dbPath?: string;
  reportPath?: string;
}
interface ImportRecord {
  filename: string;
  id?: string;
  status: string;
  observedPublic?: boolean;
  path?: string;
  reason?: string;
}
export interface ImportReport {
  at: string;
  mode: 'draft-import' | 'dry-run';
  records: ImportRecord[];
  blocked?: boolean;
}
interface InventoryRecord {
  filename: string;
  sha256: string;
  format: 'markdown' | 'html';
  // Normalised by tools/preflight/inventory.mjs; missing means "post".
  kind?: string;
  metadata?: { legacyId?: string; title?: string; permalink?: string };
  publicMatch?: { title?: string; route?: string; publishedAt?: string } | null;
}

// Kept in step with apps/core-go/internal/operations/import_halo.go and with the
// table in docs/migration.md. Both importers must agree on the mapping or a
// dry run would describe a different import than --apply performs.
const KIND_ALIASES: Record<string, ContentInput['kind']> = {
  post: 'post',
  posts: 'post',
  article: 'post',
  singlepage: 'page',
  'single-page': 'page',
  page: 'page',
  pages: 'page',
  link: 'link',
  links: 'link',
  moment: 'moment',
  moments: 'moment',
  journal: 'moment',
};

function normalizeKind(raw: string | undefined): {
  kind?: ContentInput['kind'];
  error?: string;
} {
  const value = String(raw ?? '')
    .trim()
    .toLowerCase();
  if (!value) return { kind: 'post' };
  if (!Object.hasOwn(KIND_ALIASES, value)) return { error: 'UNKNOWN_CONTENT_KIND' };
  return { kind: KIND_ALIASES[value] };
}

// A friend link without a URL cannot become valid content, so it fails its own
// record rather than silently importing as a plain post.
function featuresFor(
  kind: ContentInput['kind'],
  meta: Record<string, unknown>,
): { features?: Record<string, unknown>; error?: string } {
  if (kind !== 'link') return {};
  const url = [meta.url, meta.link].find(
    (value): value is string =>
      typeof value === 'string' && value.trim().length > 0,
  );
  if (!url) return { error: 'MISSING_LINK_URL' };
  const link: Record<string, unknown> = { url: url.trim() };
  if (typeof meta.logo === 'string' && /^https?:\/\//.test(meta.logo))
    link.logo = meta.logo;
  const features: Record<string, unknown> = { link };
  if (typeof meta.description === 'string' && meta.description)
    features.summary = meta.description.slice(0, 2000);
  return { features };
}
const asList = (value: unknown) =>
  Array.isArray(value)
    ? value.map(String)
    : typeof value === 'string'
      ? [value]
      : [];
function canonical(input: ContentInput) {
  const { baseRevision, ...clean } = ContentInputSchema.parse(input);
  return JSON.stringify(clean);
}

export async function importHalo(
  options: ImportOptions,
): Promise<ImportReport> {
  const inventory = JSON.parse(
    await readFile(resolve(options.inventoryPath), 'utf8'),
  ) as { source: string; records: InventoryRecord[] };
  if (typeof inventory.source !== 'string' || !Array.isArray(inventory.records))
    throw new Error('Invalid import inventory');
  const source = resolve(inventory.source),
    apply = !!options.apply;
  const report: ImportReport = {
    at: now(),
    mode: apply ? 'draft-import' : 'dry-run',
    records: [],
  };
  const reportPath = resolve(
    options.reportPath || '.local/migration/import-report.json',
  );
  const keys = new Set<string>();
  const paths = new Set<string>();
  const prepared = [];
  // Validate the complete source set before opening a writable database. A changed
  // source checksum must never leave an unreported, partially imported batch.
  for (const record of inventory.records) {
    if (!record.filename || basename(record.filename) !== record.filename)
      throw new Error('Invalid source path');
    const bytes = await readFile(join(source, record.filename));
    const digest = createHash('sha256').update(bytes).digest('hex');
    if (digest !== record.sha256)
      throw new Error('Source checksum changed: ' + record.filename);
    let body = bytes.toString('utf8'),
      meta: Record<string, unknown> = {};
    if (record.format === 'markdown') {
      let parsed;
      try {
        parsed = matter(body, frontmatterOptions);
      } catch {
        const header = /^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/.exec(body);
        const title = header && /^title:\s*(.+:\s*)$/m.exec(header[1]);
        if (!title || /^['"]/.test(title[1]))
          throw new Error('Unrecognized frontmatter');
        parsed = matter(
          body.replace(
            header![1],
            header![1].replace(
              title[0],
              `title: ${JSON.stringify(title[1].trim())}`,
            ),
          ),
          frontmatterOptions,
        );
      }
      body = parsed.content;
      meta = parsed.data;
    }
    const key = 'halo:' + String(record.metadata?.legacyId || record.filename);
    if (keys.has(key))
      throw new Error('Duplicate source identity: ' + record.filename);
    keys.add(key);
    const normalized = normalizeKind(record.kind);
    const features = normalized.kind
      ? featuresFor(normalized.kind, meta)
      : { error: undefined };
    let input: ContentInput | null = null;
    let failure = normalized.error || features.error;
    if (!failure) {
      try {
        input = ContentInputSchema.parse({
          title: String(
            record.publicMatch?.title ||
              record.metadata?.title ||
              basename(record.filename).replace(/\.(md|html)$/, ''),
          ),
          path:
            record.publicMatch?.route ||
            record.metadata?.permalink ||
            '/drafts/' + digest.slice(0, 16),
          kind: normalized.kind,
          ...(features.features ? { features: features.features } : {}),
          format: record.format,
          body,
          excerpt: '',
          tags: asList(meta.tags),
          categories: asList(meta.categories),
          cover: typeof meta.cover === 'string' ? meta.cover : '',
          publishedAt: record.publicMatch?.publishedAt
            ? new Date(record.publicMatch.publishedAt).toISOString()
            : null,
          commentEnabled: true,
          license: 'CC BY-NC-SA 4.0',
        });
      } catch {
        failure = 'INVALID_CONTENT';
      }
    }
    if (input) {
      if (paths.has(input.path))
        throw new Error('Duplicate target path: ' + record.filename);
      paths.add(input.path);
    }
    prepared.push({ record, bytes, digest, key, input, failure });
  }
  const dbPath = resolve(
    options.dbPath || process.env.SEDGE_DB || '.local/data/blog.sqlite',
  );
  let db: Db | null = null;
  try {
    if (apply) {
      db = openDb(dbPath);
      // Link and moment content is gated by its extension. Seed the registry the
      // same way the app does, otherwise a fresh database rejects those kinds.
      ensureExtensions(db);
    }
    else {
      try {
        await stat(dbPath);
        db = new Database(dbPath, { readonly: true, fileMustExist: true });
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== 'ENOENT') throw error;
      }
    }
    for (const item of prepared) {
      const { record, bytes, digest, key, input } = item;
      if (!input) {
        report.records.push({
          filename: record.filename,
          status: 'failed',
          reason: item.failure || 'INVALID_CONTENT',
        });
        report.blocked = true;
        continue;
      }
      const evaluate = (): ImportRecord => {
        const existing = db
          ?.prepare('SELECT * FROM contents WHERE source_key=?')
          .get(key) as ContentRow | undefined;
        const base = {
          filename: record.filename,
          observedPublic: !!record.publicMatch,
          path: input.path,
          ...(existing ? { id: existing.id } : {}),
        };
        const imported = existing?.import_revision
          ? revisionOf(db!, existing.id, existing.import_revision)
          : null;
        // Both raw source and mapped public metadata contribute to a delta. Checking
        // only file bytes would silently miss corrections to a title, route or date.
        if (
          existing?.source_hash === digest &&
          imported &&
          canonical(imported) === canonical(input)
        )
          return { ...base, status: 'unchanged' };
        if (existing && existing.revision !== existing.import_revision)
          return { ...base, status: 'conflict-local-edits' };
        const occupied = db
          ?.prepare('SELECT id FROM contents WHERE path=? AND id!=?')
          .get(input.path, existing?.id || '');
        if (
          occupied ||
          (existing?.selected_revision != null && input.path !== existing.path)
        )
          return { ...base, status: 'conflict-path' };
        if (!apply)
          return { ...base, status: existing ? 'ready-update' : 'ready' };
        const content = saveContent(
          db!,
          {
            ...input,
            ...(existing ? { baseRevision: existing.revision } : {}),
          },
          existing?.id,
        );
        db!
          .prepare('INSERT OR REPLACE INTO import_sources VALUES(?,?,?,?,?)')
          .run(key, record.filename, digest, bytes, now());
        db!
          .prepare(
            'UPDATE contents SET source_key=?,source_hash=?,import_revision=? WHERE id=?',
          )
          .run(key, digest, content.revision, content.id);
        return {
          ...base,
          id: content.id,
          status: existing ? 'draft-updated' : 'draft-imported',
        };
      };
      // Re-read and save under one transaction, so a concurrent editor cannot be
      // overwritten between the local-edit check and revision creation.
      try {
        report.records.push(apply ? db!.transaction(evaluate)() : evaluate());
      } catch (error) {
        report.records.push({
          filename: record.filename,
          status: 'failed',
          reason:
            typeof (error as { code?: unknown }).code === 'string'
              ? String((error as { code: string }).code)
              : 'IMPORT_FAILED',
        });
        report.blocked = true;
      }
    }
    if (
      report.records.some(
        (r) => r.status.startsWith('conflict-') || r.status === 'failed',
      )
    )
      report.blocked = true;
  } finally {
    db?.close();
    await mkdir(dirname(reportPath), { recursive: true, mode: 0o700 });
    await writeFile(reportPath, JSON.stringify(report, null, 2), {
      mode: 0o600,
    });
  }
  return report;
}

if (
  process.argv[1] &&
  fileURLToPath(import.meta.url) === resolve(process.argv[1])
) {
  const args = process.argv.slice(2);
  const flag = (name: string) => {
    const index = args.indexOf(name),
      value = index < 0 ? undefined : args[index + 1];
    if (!value || value.startsWith('--'))
      throw new Error('Missing value for ' + name);
    return value;
  };
  if (!args.includes('--inventory'))
    throw new Error(
      'Usage: import:halo -- --inventory inventory.json [--apply] [--report private-report.json]; imports as drafts only',
    );
  const report = await importHalo({
    inventoryPath: flag('--inventory'),
    apply: args.includes('--apply'),
    ...(args.includes('--report') ? { reportPath: flag('--report') } : {}),
  });
  console.log(
    JSON.stringify({
      mode: report.mode,
      records: report.records.length,
      blocked: !!report.blocked,
      counts: report.records.reduce<Record<string, number>>(
        (counts, row) => (
          (counts[row.status] = (counts[row.status] || 0) + 1),
          counts
        ),
        {},
      ),
    }),
  );
  if (report.blocked) process.exitCode = 2;
}

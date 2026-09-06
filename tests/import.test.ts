import test from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  mkdir,
  readFile,
  writeFile,
  rm,
  stat,
  copyFile,
  symlink,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createHash } from 'node:crypto';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { importHalo } from '../tools/import-halo.ts';
import { openDb } from '../apps/server/src/db.ts';
import {
  getContent,
  saveContent,
  queueRelease,
} from '../apps/server/src/content.ts';
const exec = promisify(execFile);
const sha = (body: string) => createHash('sha256').update(body).digest('hex');
async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-import-')),
    source = join(root, 'source');
  await mkdir(source);
  const dbPath = join(root, 'data/blog.sqlite'),
    inventoryPath = join(root, 'inventory.json'),
    reportPath = join(root, 'report.json');
  const original = '---\ntitle: 原稿标题\ntags: [技术]\n---\n\n原始正文。\n';
  const record = {
    filename: 'article.md',
    sha256: sha(original),
    format: 'markdown',
    metadata: {
      legacyId: 'legacy-a',
      title: '原稿标题',
      permalink: '/archives/250',
    },
    publicMatch: {
      title: '公开标题',
      route: '/archives/250',
      publishedAt: '2024-01-02T03:04:05.000Z',
    },
  };
  const inventory = { source, records: [record] };
  await writeFile(join(source, record.filename), original);
  await writeFile(inventoryPath, JSON.stringify(inventory));
  return {
    root,
    source,
    dbPath,
    inventoryPath,
    reportPath,
    original,
    record,
    inventory,
    options: { dbPath, inventoryPath, reportPath },
    sync: () => writeFile(inventoryPath, JSON.stringify(inventory)),
    close: () => rm(root, { recursive: true, force: true }),
  };
}

test('migration dry-run never executes JavaScript frontmatter from an export', async () => {
  const f = await fixture();
  const marker = 'SEDGE_IMPORT_EXECUTION_TEST';
  try {
    delete process.env[marker];
    for (const language of ['javascript', 'js', 'JavaScript']) {
      const body = `---${language}\n(process.env.${marker} = 'executed', {tags: ['payload']})\n---\n正文\n`;
      await writeFile(join(f.source, f.record.filename), body);
      f.record.sha256 = sha(body);
      await f.sync();
      await assert.rejects(importHalo(f.options), /frontmatter|元数据/);
      assert.equal(process.env[marker], undefined);
      await assert.rejects(stat(f.dbPath), { code: 'ENOENT' });
    }
  } finally {
    delete process.env[marker];
    await f.close();
  }
});

test('inventory treats executable export frontmatter as a parse error without executing it', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-inventory-safe-'));
  try {
    const script = join(root, 'tools/preflight/inventory.mjs');
    const source = join(root, '资料/补充/export2doc_fixture');
    const marker = join(root, 'executed.txt');
    await mkdir(join(root, 'tools/preflight'), { recursive: true });
    await mkdir(source, { recursive: true });
    await symlink(resolve('node_modules'), join(root, 'node_modules'), 'dir');
    await copyFile(resolve('tools/preflight/inventory.mjs'), script);
    await writeFile(
      join(source, 'payload.md'),
      `---js\n(process.getBuiltinModule('node:fs').writeFileSync(${JSON.stringify(marker)}, 'executed'), {title: 'payload'})\n---\n正文`,
    );
    const result = await exec(process.execPath, [script], { cwd: root });
    assert.equal(JSON.parse(result.stdout).frontmatterParseErrors, 1);
    await assert.rejects(stat(marker), { code: 'ENOENT' });
    const inventory = JSON.parse(
      await readFile(
        join(root, '.local/preflight/import-inventory.json'),
        'utf8',
      ),
    );
    assert.ok(
      inventory.records[0].warnings.includes('frontmatter-parse-error'),
    );
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('dry run reads existing state without creating a database; repeated apply is idempotent and private', async () => {
  const f = await fixture();
  try {
    const dry = await importHalo(f.options);
    assert.equal(dry.records[0]!.status, 'ready');
    await assert.rejects(stat(f.dbPath), { code: 'ENOENT' });
    const applied = await importHalo({ ...f.options, apply: true });
    const id = applied.records[0]!.id!;
    assert.equal(applied.records[0]!.status, 'draft-imported');
    let db = openDb(f.dbPath);
    assert.equal(getContent(db, id).publishedRevision, null);
    assert.equal(getContent(db, id).content.title, '公开标题');
    assert.equal(
      getContent(db, id).content.publishedAt,
      f.record.publicMatch.publishedAt,
    );
    const beforeAudit = db.prepare('SELECT count(*) n FROM audit').get();
    db.close();
    assert.equal((await importHalo(f.options)).records[0]!.status, 'unchanged');
    assert.equal(
      (await importHalo({ ...f.options, apply: true })).records[0]!.status,
      'unchanged',
    );
    db = openDb(f.dbPath);
    assert.equal(getContent(db, id).revision, 1);
    assert.deepEqual(
      db.prepare('SELECT count(*) n FROM audit').get(),
      beforeAudit,
    );
    assert.equal(
      (
        db.prepare('SELECT payload FROM import_sources').get() as {
          payload: Buffer;
        }
      ).payload.toString(),
      f.original,
    );
    db.close();
  } finally {
    await f.close();
  }
});

test('source deltas create a draft revision while preserving the selected published revision', async () => {
  const f = await fixture();
  try {
    const id = (await importHalo({ ...f.options, apply: true })).records[0]!
      .id!;
    let db = openDb(f.dbPath);
    queueRelease(db, [{ id, revision: 1 }], []);
    db.close();
    const next = f.original.replace('原始正文。', '上游更新正文。');
    f.record.sha256 = sha(next);
    await writeFile(join(f.source, f.record.filename), next);
    await f.sync();
    assert.equal(
      (await importHalo(f.options)).records[0]!.status,
      'ready-update',
    );
    db = openDb(f.dbPath);
    assert.equal(getContent(db, id).revision, 1);
    db.close();
    assert.equal(
      (await importHalo({ ...f.options, apply: true })).records[0]!.status,
      'draft-updated',
    );
    db = openDb(f.dbPath);
    const content = getContent(db, id);
    assert.equal(content.revision, 2);
    assert.equal(content.publishedRevision, 1);
    assert.match(content.content.body, /上游更新/);
    assert.equal(
      (db.prepare('SELECT count(*) n FROM releases').get() as { n: number }).n,
      1,
    );
    db.close();
  } finally {
    await f.close();
  }
});

test('public metadata corrections are a delta even when the original file checksum is unchanged', async () => {
  const f = await fixture();
  try {
    const id = (await importHalo({ ...f.options, apply: true })).records[0]!
      .id!;
    f.record.publicMatch.title = '核对后的公开标题';
    f.record.publicMatch.publishedAt = '2023-12-30T08:00:00.000Z';
    await f.sync();
    assert.equal(
      (await importHalo(f.options)).records[0]!.status,
      'ready-update',
    );
    assert.equal(
      (await importHalo({ ...f.options, apply: true })).records[0]!.status,
      'draft-updated',
    );
    const db = openDb(f.dbPath);
    const content = getContent(db, id);
    assert.equal(content.revision, 2);
    assert.equal(content.content.title, f.record.publicMatch.title);
    assert.equal(content.content.publishedAt, f.record.publicMatch.publishedAt);
    assert.equal(
      (
        db.prepare('SELECT source_hash FROM contents WHERE id=?').get(id) as {
          source_hash: string;
        }
      ).source_hash,
      sha(f.original),
    );
    db.close();
    assert.equal((await importHalo(f.options)).records[0]!.status, 'unchanged');
  } finally {
    await f.close();
  }
});

test('dry run and apply protect local edits and CLI returns a conflict exit code', async () => {
  const f = await fixture();
  try {
    const id = (await importHalo({ ...f.options, apply: true })).records[0]!
      .id!;
    let db = openDb(f.dbPath);
    const original = getContent(db, id);
    saveContent(
      db,
      { ...original.content, body: '保留本地编辑', baseRevision: 1 },
      id,
    );
    db.close();
    const next = f.original + '上游新增段落';
    f.record.sha256 = sha(next);
    await writeFile(join(f.source, f.record.filename), next);
    await f.sync();
    for (const apply of [false, true]) {
      const report = await importHalo({ ...f.options, apply });
      assert.equal(report.records[0]!.status, 'conflict-local-edits');
      assert.equal(report.blocked, true);
    }
    db = openDb(f.dbPath);
    assert.equal(getContent(db, id).revision, 2);
    assert.equal(getContent(db, id).content.body, '保留本地编辑');
    assert.equal(
      (
        db.prepare('SELECT source_hash FROM contents WHERE id=?').get(id) as {
          source_hash: string;
        }
      ).source_hash,
      sha(f.original),
    );
    db.close();
    await assert.rejects(
      exec(
        process.execPath,
        [
          resolve('node_modules/tsx/dist/cli.mjs'),
          resolve('tools/import-halo.ts'),
          '--inventory',
          f.inventoryPath,
          '--apply',
          '--report',
          f.reportPath,
        ],
        { cwd: f.root, env: { ...process.env, SEDGE_DB: f.dbPath } },
      ),
      (error: any) =>
        error.code === 2 && error.stdout.includes('conflict-local-edits'),
    );
    assert.equal(
      JSON.parse(await readFile(f.reportPath, 'utf8')).blocked,
      true,
    );
  } finally {
    await f.close();
  }
});

test('complete input validation prevents partial writes on later checksum or duplicate identity failures', async () => {
  const f = await fixture();
  try {
    const second = {
      ...f.record,
      filename: 'second.md',
      sha256: 'wrong',
      metadata: { ...f.record.metadata, legacyId: 'legacy-b' },
      publicMatch: { ...f.record.publicMatch, route: '/archives/251' },
    };
    await writeFile(join(f.source, second.filename), f.original);
    f.inventory.records.push(second);
    await f.sync();
    await assert.rejects(
      importHalo({ ...f.options, apply: true }),
      /Source checksum changed/,
    );
    await assert.rejects(stat(f.dbPath), { code: 'ENOENT' });
    second.sha256 = sha(f.original);
    second.metadata.legacyId = f.record.metadata.legacyId;
    await f.sync();
    await assert.rejects(
      importHalo({ ...f.options, apply: true }),
      /Duplicate source identity/,
    );
    await assert.rejects(stat(f.dbPath), { code: 'ENOENT' });
    second.metadata.legacyId = 'legacy-b';
    second.publicMatch.route = f.record.publicMatch.route;
    await f.sync();
    await assert.rejects(
      importHalo({ ...f.options, apply: true }),
      /Duplicate target path/,
    );
    await assert.rejects(stat(f.dbPath), { code: 'ENOENT' });
  } finally {
    await f.close();
  }
});

test('unmatched material stays unpublished and the known unquoted title export is parsed without editing originals', async () => {
  const f = await fixture();
  try {
    const raw = '---\ntitle: C语言 条件运算符 ?:\n---\n\n正文保持原样';
    f.record.sha256 = sha(raw);
    (f.record as any).publicMatch = null;
    f.record.metadata.title = 'C语言 条件运算符 ?:';
    await writeFile(join(f.source, f.record.filename), raw);
    await f.sync();
    const report = await importHalo({ ...f.options, apply: true });
    assert.equal(report.records[0]!.observedPublic, false);
    const db = openDb(f.dbPath);
    const content = getContent(db, report.records[0]!.id!);
    assert.equal(content.content.publishedAt, null);
    assert.equal(content.publishedRevision, null);
    assert.match(content.content.body, /正文保持原样/);
    db.close();
    assert.equal(
      await readFile(join(f.source, f.record.filename), 'utf8'),
      raw,
    );
  } finally {
    await f.close();
  }
});

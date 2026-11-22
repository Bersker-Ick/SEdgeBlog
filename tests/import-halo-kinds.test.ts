import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { openDb } from '../apps/server/src/db.ts';
import { ensureExtensions } from '../apps/server/src/extensions.ts';
import { importHalo } from '../tools/import-halo.ts';

async function workspace(files: Record<string, string>, kinds: Record<string, string>) {
  const root = await mkdtemp(join(tmpdir(), 'halo-kinds-'));
  const source = join(root, 'input');
  await mkdir(source, { recursive: true });
  const records = [];
  for (const [name, body] of Object.entries(files)) {
    await writeFile(join(source, name), body, { mode: 0o600 });
    records.push({
      filename: name,
      sha256: createHash('sha256').update(body).digest('hex'),
      format: 'markdown',
      kind: kinds[name],
      metadata: { title: name.replace(/\.md$/, '') },
    });
  }
  const inventory = join(root, 'inventory.json');
  await writeFile(
    inventory,
    JSON.stringify({ source, records }),
    { mode: 0o600 },
  );
  return {
    root,
    dbPath: join(root, 'blog.sqlite'),
    inventoryPath: inventory,
    reportPath: join(root, 'report.json'),
  };
}

function enable(dbPath: string, ids: string[]) {
  const db = openDb(dbPath);
  ensureExtensions(db);
  for (const id of ids)
    db.prepare('UPDATE plugins SET enabled=1 WHERE id=?').run(id);
  db.close();
}

function storedKind(dbPath: string, id: string) {
  const db = openDb(dbPath);
  const row = db
    .prepare(
      'SELECT value FROM revisions WHERE content_id=? ORDER BY revision DESC LIMIT 1',
    )
    .get(id) as { value: string };
  db.close();
  const parsed = JSON.parse(row.value) as {
    kind?: string;
    features?: { link?: { url?: string } };
  };
  return { kind: parsed.kind, url: parsed.features?.link?.url };
}

const files = {
  'post.md': '---\ntitle: 文章\n---\n正文\n',
  'page.md': '---\ntitle: 关于\n---\n独立页面\n',
  'link.md':
    '---\ntitle: 友站\nurl: https://friend.example.com\ndescription: 一个朋友\n---\n\n',
  'moment.md': '---\ntitle: 傍晚\n---\n随手记\n',
};
const kinds = {
  'post.md': 'post',
  'page.md': 'singlepage',
  'link.md': 'links',
  'moment.md': 'moments',
};

test('导入器按 kind 保存页面、友链与瞬间', async () => {
  const ws = await workspace(files, kinds);
  // The extension gate is real: importing with it off must not downgrade kinds.
  const blocked = await importHalo({
    inventoryPath: ws.inventoryPath,
    dbPath: ws.dbPath,
    reportPath: ws.reportPath,
    apply: true,
  });
  assert.equal(blocked.blocked, true);
  const reasons = Object.fromEntries(
    blocked.records.map((r) => [r.filename, `${r.status}:${r.reason ?? ''}`]),
  );
  assert.match(reasons['post.md'], /^draft-imported/);
  assert.match(reasons['page.md'], /^draft-imported/);
  assert.equal(reasons['link.md'], 'failed:PLUGIN_DISABLED');
  assert.equal(reasons['moment.md'], 'failed:PLUGIN_DISABLED');

  enable(ws.dbPath, ['links', 'moments']);
  const report = await importHalo({
    inventoryPath: ws.inventoryPath,
    dbPath: ws.dbPath,
    reportPath: ws.reportPath,
    apply: true,
  });
  assert.equal(report.blocked, undefined);
  const want: Record<string, string> = {
    'post.md': 'post',
    'page.md': 'page',
    'link.md': 'link',
    'moment.md': 'moment',
  };
  for (const record of report.records) {
    assert.ok(['unchanged', 'draft-imported'].includes(record.status), record.status);
    if (!record.id) continue;
    const stored = storedKind(ws.dbPath, record.id);
    assert.equal(stored.kind, want[record.filename]);
    if (record.filename === 'link.md')
      assert.equal(stored.url, 'https://friend.example.com');
  }
});

test('未知 kind 与缺失网址逐条失败，不整批中止', async () => {
  const ws = await workspace(
    { 'odd.md': '---\ntitle: 未知\n---\n正文\n', 'bare.md': '---\ntitle: 缺网址\n---\n正文\n' },
    { 'odd.md': 'quantum', 'bare.md': 'links' },
  );
  const report = await importHalo({
    inventoryPath: ws.inventoryPath,
    dbPath: ws.dbPath,
    reportPath: ws.reportPath,
    apply: true,
  });
  assert.equal(report.blocked, true);
  const reasons = Object.fromEntries(
    report.records.map((r) => [r.filename, r.reason]),
  );
  assert.equal(reasons['odd.md'], 'UNKNOWN_CONTENT_KIND');
  assert.equal(reasons['bare.md'], 'MISSING_LINK_URL');
});

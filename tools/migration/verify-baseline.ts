import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { execFileSync } from 'node:child_process';
import Database from 'better-sqlite3';

const directory = await mkdtemp(join(tmpdir(), 'sedge-baseline-verify-'));
try {
  for (const output of ['a', 'b'])
    execFileSync(
      process.execPath,
      [
        '--import',
        'tsx',
        'tools/migration/export-baseline.ts',
        join(directory, output),
      ],
      { stdio: 'pipe' },
    );
  for (const name of [
    'schema.sql',
    'initial-seeds.json',
    'app-seeds.json',
    'production-default-seeds.json',
  ])
    assert.equal(
      await readFile(join(directory, 'a', name), 'utf8'),
      await readFile(join(directory, 'b', name), 'utf8'),
      name,
    );
  const db = new Database(':memory:');
  try {
    db.exec(await readFile(join(directory, 'a', 'schema.sql'), 'utf8'));
    const seeds = JSON.parse(
      await readFile(
        join(directory, 'a', 'production-default-seeds.json'),
        'utf8',
      ),
    ) as Record<string, Record<string, any>[]>;
    for (const [table, rows] of Object.entries(seeds))
      for (const row of rows) {
        const columns = Object.keys(row);
        db.prepare(
          `INSERT INTO "${table}" (${columns.map((column) => '"' + column + '"').join(',')}) VALUES (${columns.map(() => '?').join(',')})`,
        ).run(...Object.values(row));
      }
    assert.deepEqual(db.pragma('foreign_key_check'), []);
    assert.equal(db.pragma('integrity_check', { simple: true }), 'ok');
    for (const table of ['admins', 'sessions', 'account_ids'])
      assert.equal(
        (
          db.prepare(`SELECT count(*) AS n FROM ${table}`).get() as {
            n: number;
          }
        ).n,
        0,
      );
    const endpoints = JSON.parse(
      await readFile(join(directory, 'a', 'endpoints.json'), 'utf8'),
    ) as { sources: unknown[] }[];
    assert(endpoints.length > 100);
    assert(
      endpoints.every((endpoint) => endpoint.sources.length > 0),
      'Every runtime endpoint needs a source location',
    );
  } finally {
    db.close();
  }
  console.log(
    'PASS: deterministic schema/seeds, schema reconstruction, seed FK/integrity, no accounts, route sources',
  );
} finally {
  await rm(directory, { recursive: true, force: true });
}

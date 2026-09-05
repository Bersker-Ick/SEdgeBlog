import Database from 'better-sqlite3';
import { createHash } from 'node:crypto';
import {
  mkdir,
  mkdtemp,
  readFile,
  writeFile,
  stat,
  rename,
  rm,
  cp,
  readdir,
  chmod,
} from 'node:fs/promises';
import { join, resolve, dirname, relative, basename, sep } from 'node:path';
import { create, extract, list } from 'tar';
import { type Db, uid, now, audit, openDb } from './db.ts';
import { ossClient } from './media.ts';
import { verifyArtifact } from '@sedge/publisher';
import { fail } from './errors.ts';
export interface ArchiveManifest {
  schemaVersion: 1;
  id: string;
  createdAt: string;
  files: { path: string; sha256: string; size: number }[];
  mediaCount: number;
  releaseCount: number;
  secretsIncluded: false;
}
const digest = (bytes: Buffer) =>
  createHash('sha256').update(bytes).digest('hex');
async function filesAt(root: string) {
  const files: ArchiveManifest['files'] = [];
  async function walk(dir: string) {
    for (const entry of await readdir(dir, { withFileTypes: true })) {
      const path = join(dir, entry.name);
      if (entry.isSymbolicLink())
        throw Error('Archive source cannot contain symbolic links');
      if (entry.isDirectory()) await walk(path);
      else if (entry.isFile()) {
        const bytes = await readFile(path);
        files.push({
          path: relative(root, path).split(sep).join('/'),
          sha256: digest(bytes),
          size: bytes.length,
        });
      }
    }
  }
  await walk(root);
  return files.sort((a, b) => a.path.localeCompare(b.path));
}
export async function createFullBackup(
  db: Db,
  root = process.env.SEDGE_DATA_DIR || '.local/data',
  options: { getMedia?: (key: string) => Promise<Buffer> } = {},
) {
  const id = uid(),
    stamp = now(),
    directory = resolve(root, 'backups');
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const stage = await mkdtemp(join(directory, '.backup-'));
  const destination = join(directory, id + '.tar.gz');
  let snapshot: Database.Database | undefined;
  try {
    await db.backup(join(stage, 'blog.sqlite'));
    snapshot = new Database(join(stage, 'blog.sqlite'));
    snapshot.pragma('journal_mode = DELETE');
    const media = snapshot
      .prepare('SELECT id,object_key,sha256,size FROM media')
      .all() as {
      id: string;
      object_key: string;
      sha256: string;
      size: number;
    }[];
    await mkdir(join(stage, 'media'));
    let client: ReturnType<typeof ossClient> | undefined;
    for (const item of media) {
      if (!/^[\w-]+$/.test(item.id)) throw Error('Invalid media identity');
      let bytes: Buffer;
      try {
        if (options.getMedia) bytes = await options.getMedia(item.object_key);
        else {
          client ??= ossClient();
          bytes = (await client.get(item.object_key)).content;
        }
      } catch {
        fail(
          502,
          'BACKUP_MEDIA_UNAVAILABLE',
          '有图片尚未完成备份，请检查媒体服务后重试',
        );
      }
      if (digest(bytes) !== item.sha256 || bytes.length !== item.size)
        fail(502, 'BACKUP_MEDIA_MISMATCH', '图片与保存记录不一致，备份未完成');
      await writeFile(join(stage, 'media', item.id), bytes, { mode: 0o600 });
    }
    const releases = snapshot
      .prepare(
        "SELECT id,artifact_dir FROM releases WHERE state='built' AND artifact_dir IS NOT NULL ORDER BY generation DESC LIMIT 5",
      )
      .all() as { id: string; artifact_dir: string }[];
    await mkdir(join(stage, 'releases'));
    await mkdir(join(stage, 'code'));
    for (const name of ['package.json', 'package-lock.json'])
      await cp(resolve(name), join(stage, 'code', name));
    for (const release of releases) {
      await verifyArtifact(release.artifact_dir, release.id);
      await cp(release.artifact_dir, join(stage, 'releases', release.id), {
        recursive: true,
      });
      await cp(
        release.artifact_dir + '.manifest.json',
        join(stage, 'releases', release.id + '.manifest.json'),
      );
    }
    const data = {
      schemaVersion: 1,
      siteSettings: JSON.parse(
        (snapshot.prepare('SELECT value FROM settings WHERE id=1').get() as any)
          .value,
      ),
      media: snapshot
        .prepare('SELECT id,object_key,url,original_url,mime,name FROM media')
        .all(),
      releases: releases.map((r) => r.id),
      externalMediaPolicy:
        '旧文章外部媒体保持原地址；本包仅包含本系统上传且登记的原件。外部资源迁移清单另行保存。',
      requiredSecrets: [
        'OSS_ACCESS_KEY_ID',
        'OSS_ACCESS_KEY_SECRET',
        'CLOUDFLARE_API_TOKEN',
        'EDGEONE_API_TOKEN',
      ],
    };
    snapshot.close();
    snapshot = undefined;
    await writeFile(
      join(stage, 'metadata.json'),
      JSON.stringify(data, null, 2),
      { mode: 0o600 },
    );
    const manifest: ArchiveManifest = {
      schemaVersion: 1,
      id,
      createdAt: stamp,
      files: await filesAt(stage),
      mediaCount: media.length,
      releaseCount: releases.length,
      secretsIncluded: false,
    };
    await writeFile(
      join(stage, 'manifest.json'),
      JSON.stringify(manifest, null, 2),
      { mode: 0o600 },
    );
    await create(
      {
        gzip: true,
        file: destination + '.partial',
        cwd: stage,
        portable: true,
        strict: true,
      },
      [
        'blog.sqlite',
        'media',
        'releases',
        'code',
        'metadata.json',
        'manifest.json',
      ],
    );
    await rename(destination + '.partial', destination);
    await chmod(destination, 0o600);
    const size = (await stat(destination)).size;
    const sha256 = digest(await readFile(destination));
    await writeFile(
      destination + '.json',
      JSON.stringify({ id, createdAt: stamp, size, sha256, format: 'tar.gz' }),
      { mode: 0o600 },
    );
    db.prepare('INSERT INTO backups VALUES(?,?,?,?)').run(
      id,
      destination,
      stamp,
      size,
    );
    audit(db, 'backup.full', id);
    return {
      id,
      createdAt: stamp,
      size,
      format: 'tar.gz',
      mediaCount: media.length,
      releaseCount: releases.length,
    };
  } finally {
    snapshot?.close();
    await rm(stage, { recursive: true, force: true });
    await rm(destination + '.partial', { force: true });
  }
}
export async function restoreFullBackup(source: string, destination: string) {
  source = resolve(source);
  destination = resolve(destination);
  try {
    await stat(destination);
    throw Error(
      'Restore destination already exists; choose a new isolated directory',
    );
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'ENOENT') throw e;
  }
  const seen = new Set<string>();
  let total = 0;
  await list({
    file: source,
    strict: true,
    onReadEntry: (entry) => {
      const path = entry.path.replace(/\/$/, '');
      if (
        !path ||
        path.startsWith('/') ||
        path.includes('\\') ||
        path.split('/').includes('..') ||
        !['File', 'Directory'].includes(entry.type)
      )
        throw Error('Unsafe backup archive');
      if (seen.has(path)) throw Error('Duplicate backup archive path');
      seen.add(path);
      total += entry.size;
      if (total > 10 * 1024 ** 3 || entry.size > 1024 ** 3)
        throw Error('Backup exceeds restore limits');
    },
  });
  await mkdir(dirname(destination), { recursive: true, mode: 0o700 });
  const stage = await mkdtemp(join(dirname(destination), '.restore-'));
  let restored = false;
  try {
    await extract({
      file: source,
      cwd: stage,
      strict: true,
      noChmod: true,
      preservePaths: false,
      filter: (_path, entry) =>
        'type' in entry && ['File', 'Directory'].includes(entry.type),
    });
    const manifest = JSON.parse(
      await readFile(join(stage, 'manifest.json'), 'utf8'),
    ) as ArchiveManifest;
    if (manifest.schemaVersion !== 1 || !Array.isArray(manifest.files))
      throw Error('Unsupported backup schema');
    const actual = (await filesAt(stage)).filter(
      (f) => f.path !== 'manifest.json',
    );
    if (JSON.stringify(actual) !== JSON.stringify(manifest.files))
      throw Error('Backup contents do not match manifest');
    const db = openDb(join(stage, 'blog.sqlite'));
    try {
      if (
        db.pragma('integrity_check', { simple: true }) !== 'ok' ||
        (db.pragma('foreign_key_check') as unknown[]).length
      )
        throw Error('Restored database failed integrity checks');
      db.prepare('DELETE FROM sessions').run();
      db.prepare('DELETE FROM worker_lock').run();
      db.prepare(
        "UPDATE jobs SET state='queued',lease_owner=NULL,lease_until=NULL WHERE state='running'",
      ).run();
      db.prepare(
        "UPDATE deployments SET state='unknown',error='恢复后需要核对远端结果' WHERE state IN ('uploading','verifying')",
      ).run();
      const ids = db
        .prepare('SELECT id FROM releases WHERE artifact_dir IS NOT NULL')
        .all() as { id: string }[];
      for (const row of ids) {
        if (
          manifest.files.some((f) =>
            f.path.startsWith('releases/' + row.id + '/'),
          )
        )
          db.prepare('UPDATE releases SET artifact_dir=? WHERE id=?').run(
            join(destination, 'releases', row.id),
            row.id,
          );
        else {
          db.prepare('UPDATE releases SET artifact_dir=NULL WHERE id=?').run(
            row.id,
          );
          if (
            db
              .prepare(
                "SELECT id FROM deployments WHERE release_id=? AND state='queued'",
              )
              .get(row.id)
          ) {
            db.prepare("UPDATE releases SET state='queued' WHERE id=?").run(
              row.id,
            );
            db.prepare(
              "UPDATE jobs SET state='queued',attempts=0,next_attempt=0,lease_owner=NULL,lease_until=NULL WHERE release_id=?",
            ).run(row.id);
          }
        }
      }
      db.prepare('DELETE FROM backups').run();
      db.pragma('wal_checkpoint(TRUNCATE)');
    } finally {
      db.close();
    }
    await rename(stage, destination);
    restored = true;
    return {
      restored: true,
      directory: destination,
      mediaCount: manifest.mediaCount,
      releaseCount: manifest.releaseCount,
    };
  } finally {
    if (!restored) await rm(stage, { recursive: true, force: true });
  }
}

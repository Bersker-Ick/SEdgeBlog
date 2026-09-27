import { resetStoragePoliciesAfterRestore } from './storage-policies.ts';
import { createReadStream } from 'node:fs';
import {
  assetBackupFiles,
  assetRoot,
  resetAssetsAfterRestore,
  verifyAssetBackupFiles,
} from './assets.ts';
import {
  prepareAnalyticsBackup,
  resetAnalyticsAfterRestore,
  aggregateAnalytics,
} from './analytics.ts';
import { resetSecurityAfterRestore } from './security.ts';
import { resetReviewsAfterRestore } from './reviews.ts';
import { resetOperationsAfterRestore } from './operations.ts';
import { resetModerationAfterRestore } from './moderation.ts';
import { resetExtensionsAfterRestore } from './extensions.ts';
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
import { join, resolve, dirname, relative, sep } from 'node:path';
import { create, extract, list } from 'tar';
import { type Db, uid, now, audit, openDb } from './db.ts';
import { ossClient } from './media.ts';
import { verifyArtifact, repositoryRoot } from '@sedge/publisher';
import { fail } from './errors.ts';
import { readThemePackage, runtimeDigest } from '@sedge/theme-tools';
import { themeRoot } from './themes.ts';
export interface ArchiveManifest {
  schemaVersion: 1;
  id: string;
  createdAt: string;
  files: { path: string; sha256: string; size: number }[];
  mediaCount: number;
  releaseCount: number;
  themeCount?: number;
  secretsIncluded: false;
}
const digest = (bytes: Buffer) =>
  createHash('sha256').update(bytes).digest('hex');
export async function fileDigest(path: string) {
  const hash = createHash('sha256');
  for await (const bytes of createReadStream(path)) hash.update(bytes);
  return hash.digest('hex');
}
// Preserved build source is resolved from a known code root so a full backup
// never depends on the process working directory. The environment override keeps
// the container and installed-instance layouts explicit.
const codeSource = (name: string) =>
  join(resolve(process.env.SEDGE_CODE_ROOT || repositoryRoot), name);
async function filesAt(root: string) {
  const files: ArchiveManifest['files'] = [];
  async function walk(dir: string) {
    for (const entry of await readdir(dir, { withFileTypes: true })) {
      const path = join(dir, entry.name);
      if (entry.isSymbolicLink())
        throw Error('Archive source cannot contain symbolic links');
      if (entry.isDirectory()) await walk(path);
      else if (entry.isFile()) {
        const size = (await stat(path)).size;
        files.push({
          path: relative(root, path).split(sep).join('/'),
          sha256: await fileDigest(path),
          size,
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
  options: {
    getMedia?: (key: string) => Promise<Buffer>;
    owns?: () => boolean;
  } = {},
) {
  const checkOwnership = () => {
    if (options.owns && !options.owns()) throw Error('Backup ownership lost');
  };
  checkOwnership();
  const id = uid(),
    stamp = now(),
    directory = resolve(root, 'backups');
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const stage = await mkdtemp(join(directory, '.backup-'));
  const destination = join(directory, id + '.tar.gz');
  let snapshot: Database.Database | undefined;
  let ownsArchive = false,
    committed = false;
  try {
    checkOwnership();
    await db.backup(join(stage, 'blog.sqlite'));
    checkOwnership();
    snapshot = new Database(join(stage, 'blog.sqlite'));
    snapshot.pragma('journal_mode = DELETE');
    while (aggregateAnalytics(snapshot)) {
      // Drain every pending batch before the summaries are frozen.
    }
    prepareAnalyticsBackup(snapshot);
    await mkdir(join(stage, 'assets'));
    for (const file of assetBackupFiles(snapshot)) {
      if (
        file.path.startsWith('/') ||
        file.path.split('/').includes('..') ||
        file.path.includes('\\')
      )
        throw Error('Unsafe asset path');
      const source = join(assetRoot(db), file.path),
        destination = join(stage, 'assets', file.path);
      if (
        (await stat(source)).size !== file.size ||
        (await fileDigest(source)) !== file.sha256
      )
        throw Error('Asset source mismatch');
      await mkdir(dirname(destination), { recursive: true, mode: 0o700 });
      await cp(source, destination, { errorOnExist: true, force: false });
    }
    await verifyAssetBackupFiles(snapshot, join(stage, 'assets'));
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
      checkOwnership();
      if (!/^[\w-]+$/.test(item.id)) throw Error('Invalid media identity');
      let bytes: Buffer;
      try {
        const local = snapshot
          .prepare(
            'SELECT path FROM asset_files WHERE object_key=? AND sha256=?',
          )
          .get(item.object_key, item.sha256) as any;
        if (local) bytes = await readFile(join(stage, 'assets', local.path));
        else if (options.getMedia)
          bytes = await options.getMedia(item.object_key);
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
      checkOwnership();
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
      await cp(codeSource(name), join(stage, 'code', name));
    const themeRows = snapshot
      .prepare('SELECT package_digest FROM themes')
      .all() as { package_digest: string }[];
    const runtimeRefs = new Set<string>();
    for (const row of snapshot.prepare('SELECT bundle FROM releases').all() as {
      bundle: string;
    }[]) {
      const theme = JSON.parse(row.bundle).theme;
      if (theme?.runtimeDigest) runtimeRefs.add(theme.runtimeDigest);
    }
    const themeState = snapshot
      .prepare('SELECT published_snapshot FROM theme_state WHERE id=1')
      .get() as { published_snapshot: string | null } | undefined;
    if (themeState?.published_snapshot)
      runtimeRefs.add(JSON.parse(themeState.published_snapshot).runtimeDigest);
    await mkdir(join(stage, 'themes'));
    for (const theme of themeRows) {
      const pkg = readThemePackage(theme.package_digest, themeRoot(db));
      await cp(pkg.directory, join(stage, 'themes', theme.package_digest), {
        recursive: true,
      });
      await cp(
        join(themeRoot(db), `${theme.package_digest}.sedge-theme.zip`),
        join(stage, 'themes', `${theme.package_digest}.sedge-theme.zip`),
      );
    }
    const preservedRuntimes: string[] = [];
    if (themeRows.length) {
      // Preserve current build source and lock data; immutable runtime images are kept once in the operator's runtime store.
      for (const name of [
        'tsconfig.json',
        'apps/admin/package.json',
        'apps/server/package.json',
        'apps/site',
        'packages/contracts',
        'packages/render',
        'packages/theme-sdk',
        'packages/theme-tools',
        'packages/publisher',
        'themes',
        'tools/theme-runner-entry.ts',
        'tools/theme-runner.ts',
        'Dockerfile.theme-builder',
      ]) {
        await mkdir(dirname(join(stage, 'code', name)), { recursive: true });
        await cp(codeSource(name), join(stage, 'code', name), {
          recursive: true,
          filter: (path) =>
            ![
              'node_modules',
              'dist',
              '.astro',
              '.local',
              '.sedge',
              '.sedge-toolchain',
            ].includes(path.split('/').at(-1)!),
        });
      }
      await writeFile(
        join(stage, 'code', 'runtime.json'),
        JSON.stringify({
          currentRuntimeDigest: runtimeDigest(),
          requiredRuntimeDigests: [...runtimeRefs],
          imageStore: 'separately-preserved',
        }),
      );
      for (const digest of runtimeRefs) {
        if (!/^[a-f0-9]{64}$/.test(digest))
          throw Error('Invalid runtime reference');
        if (!process.env.SEDGE_THEME_RUNTIME_STORE) continue;
        let descriptor: Buffer;
        try {
          descriptor = await readFile(
            resolve(
              process.env.SEDGE_THEME_RUNTIME_STORE,
              digest,
              'descriptor.json',
            ),
          );
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code === 'ENOENT') continue;
          throw error;
        }
        const record = JSON.parse(descriptor.toString('utf8'));
        if (record.runtimeDigest !== digest)
          throw Error('Runtime descriptor mismatch');
        await mkdir(join(stage, 'code', 'runtimes'), { recursive: true });
        await writeFile(
          join(stage, 'code', 'runtimes', `${digest}.json`),
          descriptor,
        );
        preservedRuntimes.push(digest);
      }
    }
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
      themes: themeRows.map((r) => r.package_digest),
      runtimeRecovery: {
        required: [...runtimeRefs],
        preservedDescriptors: preservedRuntimes,
        imagesIncluded: false,
      },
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
      themeCount: themeRows.length,
      secretsIncluded: false,
    };
    await writeFile(
      join(stage, 'manifest.json'),
      JSON.stringify(manifest, null, 2),
      { mode: 0o600 },
    );
    await writeFile(destination + '.partial', '', { flag: 'wx', mode: 0o600 });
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
        'assets',
        'releases',
        'code',
        'themes',
        'metadata.json',
        'manifest.json',
      ],
    );
    await rename(destination + '.partial', destination);
    ownsArchive = true;
    await chmod(destination, 0o600);
    const size = (await stat(destination)).size;
    const sha256 = await fileDigest(destination);
    await writeFile(
      destination + '.json',
      JSON.stringify({ id, createdAt: stamp, size, sha256, format: 'tar.gz' }),
      { mode: 0o600 },
    );
    if (options.owns && !options.owns()) throw Error('Backup ownership lost');
    db.transaction(() => {
      db.prepare('INSERT INTO backups VALUES(?,?,?,?)').run(
        id,
        destination,
        stamp,
        size,
      );
      audit(db, 'backup.full', id);
    })();
    committed = true;
    return {
      id,
      createdAt: stamp,
      size,
      format: 'tar.gz',
      mediaCount: media.length,
      releaseCount: releases.length,
      themeCount: themeRows.length,
      runtimeRecovery: {
        required: [...runtimeRefs],
        preservedDescriptors: preservedRuntimes,
        imagesIncluded: false,
      },
    };
  } finally {
    snapshot?.close();
    await rm(stage, { recursive: true, force: true });
    await rm(destination + '.partial', { force: true });
    if (ownsArchive && !committed) {
      await rm(destination, { force: true });
      await rm(destination + '.json', { force: true });
    }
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
      await verifyAssetBackupFiles(db, join(stage, 'assets'));
      resetAssetsAfterRestore(db);
      resetStoragePoliciesAfterRestore(db);
      resetAnalyticsAfterRestore(db);
      resetSecurityAfterRestore(db);
      resetReviewsAfterRestore(db);
      resetExtensionsAfterRestore(db);
      resetModerationAfterRestore(db);
      resetOperationsAfterRestore(db);
      db.prepare('DELETE FROM theme_preview_sessions').run();
      db.prepare('DELETE FROM theme_preview_tickets').run();
      db.prepare(
        "UPDATE theme_previews SET state='expired',artifact_dir=NULL,error='恢复后请重新生成预览'",
      ).run();
      const restoredThemes = db
        .prepare('SELECT package_digest FROM themes')
        .all() as { package_digest: string }[];
      for (const theme of restoredThemes)
        readThemePackage(theme.package_digest, join(stage, 'themes'));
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
      themeCount: manifest.themeCount || 0,
    };
  } finally {
    if (!restored) await rm(stage, { recursive: true, force: true });
  }
}

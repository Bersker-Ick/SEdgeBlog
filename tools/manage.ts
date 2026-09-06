import { resetStoragePoliciesAfterRestore } from '../apps/server/src/storage-policies.ts';
import Database from 'better-sqlite3';
import {
  assetBackupFiles,
  verifyAssetBackupFiles,
  resetAssetsAfterRestore,
} from '../apps/server/src/assets.ts';
import { resetAnalyticsAfterRestore } from '../apps/server/src/analytics.ts';
import { resetReviewsAfterRestore } from '../apps/server/src/reviews.ts';
import {
  resetSecurityAfterRestore,
  revokeSecurity,
  securityEvent,
} from '../apps/server/src/security.ts';
import { initAuthorization } from '../apps/server/src/authorization.ts';
import { resetOperationsAfterRestore } from '../apps/server/src/operations.ts';
import { resetModerationAfterRestore } from '../apps/server/src/moderation.ts';
import { readFile, writeFile, mkdir, copyFile, stat } from 'node:fs/promises';
import { resolve, dirname } from 'node:path';
import { createHash, randomBytes } from 'node:crypto';
import { openDb, now } from '../apps/server/src/db.ts';
import { passwordHash } from '../apps/server/src/auth.ts';
import {
  createFullBackup,
  restoreFullBackup,
} from '../apps/server/src/archive.ts';
import { createBackup } from '../apps/server/src/backup.ts';
import { loadLocalEnv } from '../apps/server/src/config.ts';
import { resetExtensionsAfterRestore } from '../apps/server/src/extensions.ts';
loadLocalEnv();
const [command, ...args] = process.argv.slice(2);
const flag = (name: string) => args[args.indexOf(name) + 1];
if (command === 'setup') {
  const db = openDb();
  const username = args.includes('--username') ? flag('--username') : 'admin';
  if (db.prepare('SELECT username FROM admins').get())
    throw new Error(
      'Administrator already exists; use reset-password while service is stopped',
    );
  const password = args.includes('--password-file')
    ? (await readFile(flag('--password-file'), 'utf8')).trim()
    : process.env.SEDGE_ADMIN_PASSWORD;
  if (!password || password.length < 14)
    throw new Error(
      'Provide SEDGE_ADMIN_PASSWORD or --password-file with at least 14 characters',
    );
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    username,
    await passwordHash(password),
  );
  initAuthorization(db);
  db.close();
  console.log('管理员已创建。');
} else if (command === 'select-owner') {
  if (!args.includes('--username') || !args.includes('--local-owner-access'))
    throw new Error(
      'select-owner --username NAME --local-owner-access; stop the core before selecting the owner',
    );
  const db = openDb(),
    username = flag('--username');
  db.transaction(() => {
    const account = db
      .prepare('SELECT id FROM account_ids WHERE username=?')
      .get(username) as any;
    if (!account) throw new Error('Account not found');
    if (
      !(
        db
          .prepare('SELECT maintenance FROM authorization_state WHERE id=1')
          .get() as any
      )?.maintenance
    )
      throw new Error(
        'Owner selection only applies to pending legacy migration',
      );
    db.prepare(
      "UPDATE account_profiles SET role='owner',status='active',permissions_version=permissions_version+1 WHERE account_id=?",
    ).run(account.id);
    db.prepare('UPDATE authorization_state SET maintenance=0 WHERE id=1').run();
    db.prepare('DELETE FROM sessions').run();
    initAuthorization(db);
  })();
  db.close();
  console.log('所有者已指定，旧会话已撤销。');
} else if (command === 'reset-password') {
  const db = openDb();
  const username = flag('--username');
  const password = (await readFile(flag('--password-file'), 'utf8')).trim();
  if (password.length < 14) throw new Error('Password needs 14 characters');
  const result = db
    .prepare('UPDATE admins SET password_hash=? WHERE username=?')
    .run(await passwordHash(password), username);
  if (!result.changes) throw new Error('Administrator does not exist');
  const account = db
    .prepare('SELECT id FROM account_ids WHERE username=?')
    .get(username) as any;
  if (account) {
    revokeSecurity(db, account.id);
    securityEvent(db, account.id, 'password_changed');
  }
  db.close();
  console.log('密码已更新，旧会话已注销。');
} else if (command === 'backup') {
  const db = openDb();
  console.log(
    JSON.stringify(
      args.includes('--full')
        ? await createFullBackup(db)
        : await createBackup(db),
    ),
  );
  db.close();
} else if (command === 'restore') {
  if (!args.includes('--source') || !args.includes('--destination'))
    throw new Error(
      'restore --source backup.sqlite --destination new-directory/blog.sqlite',
    );
  const source = resolve(flag('--source')),
    destination = resolve(flag('--destination'));
  if (source.endsWith('.tar.gz')) {
    console.log(JSON.stringify(await restoreFullBackup(source, destination)));
    process.exit(0);
  }
  try {
    await stat(destination);
    throw new Error('Destination exists; restore requires a new isolated path');
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'ENOENT') throw e;
  }
  const metadata = JSON.parse(await readFile(source + '.json', 'utf8'));
  const bytes = await readFile(source);
  if (createHash('sha256').update(bytes).digest('hex') !== metadata.sha256)
    throw new Error('Backup checksum mismatch');
  const inspection = new Database(source, { readonly: true });
  let assetFiles: { path: string; sha256: string; size: number }[] = [];
  try {
    if (
      inspection
        .prepare("SELECT 1 FROM sqlite_master WHERE name='asset_sources'")
        .get()
    )
      assetFiles = assetBackupFiles(inspection);
    if (assetFiles.length) {
      if (!args.includes('--assets-source'))
        throw new Error(
          'Backup contains media files. Use a full backup archive or provide --assets-source pointing to its matching assets directory.',
        );
      await verifyAssetBackupFiles(
        inspection,
        resolve(flag('--assets-source')),
      );
    }
  } finally {
    inspection.close();
  }
  if (assetFiles.length) {
    const sourceRoot = resolve(flag('--assets-source')),
      destinationRoot = resolve(dirname(destination), 'assets');
    try {
      await stat(destinationRoot);
      throw new Error('Destination assets directory already exists');
    } catch (e) {
      if ((e as NodeJS.ErrnoException).code !== 'ENOENT') throw e;
    }
    for (const file of assetFiles) {
      const target = resolve(destinationRoot, file.path);
      await mkdir(dirname(target), { recursive: true, mode: 0o700 });
      await copyFile(resolve(sourceRoot, file.path), target);
    }
  }
  await mkdir(dirname(destination), { recursive: true, mode: 0o700 });
  await copyFile(source, destination);
  const db = openDb(destination);
  if ((db.pragma('integrity_check') as any[])[0].integrity_check !== 'ok')
    throw new Error('Integrity check failed');
  if ((db.pragma('foreign_key_check') as any[]).length)
    throw new Error('Foreign keys check failed');
  db.prepare('DELETE FROM sessions').run();
  db.prepare('DELETE FROM theme_preview_sessions').run();
  await verifyAssetBackupFiles(db, resolve(dirname(destination), 'assets'));
  resetAssetsAfterRestore(db);
  resetStoragePoliciesAfterRestore(db);
  resetAnalyticsAfterRestore(db);
  resetReviewsAfterRestore(db);
  resetSecurityAfterRestore(db);
  resetExtensionsAfterRestore(db);
  resetModerationAfterRestore(db);
  resetOperationsAfterRestore(db);
  db.prepare('DELETE FROM theme_preview_tickets').run();
  db.prepare(
    "UPDATE theme_previews SET state='expired',artifact_dir=NULL,error='恢复后请重新生成预览'",
  ).run();
  db.prepare('DELETE FROM worker_lock').run();
  db.prepare(
    "UPDATE deployments SET state='unknown',error='恢复后需要核对远端结果' WHERE state IN ('uploading','verifying')",
  ).run();
  db.prepare(
    "UPDATE jobs SET state='queued',lease_owner=NULL,lease_until=NULL WHERE state='running'",
  ).run();
  // A database-only backup carries no build artifacts. Never follow absolute
  // paths into the source installation after restoring into an isolated root.
  db.prepare('UPDATE releases SET artifact_dir=NULL').run();
  db.prepare('DELETE FROM backups').run();
  console.log(
    JSON.stringify({
      restored: true,
      contents: (db.prepare('SELECT count(*) n FROM contents').get() as any).n,
      comments: (db.prepare('SELECT count(*) n FROM comments').get() as any).n,
    }),
  );
  db.close();
} else {
  throw new Error('Expected setup, reset-password, backup or restore');
}

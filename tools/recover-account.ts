import { parseArgs } from 'node:util';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { openDb, type Db } from '../apps/server/src/db.ts';
import {
  revokeSecurity,
  securityEvent,
  rotateSecurityEncryption,
} from '../apps/server/src/security.ts';

export function recoverAccount(
  db: Db,
  username: string,
  factors: string[],
  confirmRestore = false,
  targetUsername = username,
) {
  const allowed = ['totp', 'passkeys', 'recovery-codes'];
  if (factors.some((x) => !allowed.includes(x)))
    throw new Error('恢复因素只能为 totp、passkeys 或 recovery-codes');
  return db.transaction(() => {
    const owner = db
      .prepare(
        'SELECT a.id,p.role,p.status FROM account_ids a JOIN account_profiles p ON p.account_id=a.id WHERE a.username=?',
      )
      .get(username) as any;
    if (!owner || owner.role !== 'owner' || owner.status !== 'active')
      throw new Error('必须明确指定有效站点所有者账号');
    const account = db
      .prepare(
        'SELECT a.id FROM account_ids a JOIN admins u ON u.username=a.username WHERE a.username=?',
      )
      .get(targetUsername) as any;
    if (!account) throw new Error('要恢复的账号不存在');
    if (!factors.length && !confirmRestore)
      throw new Error('请明确指定需要移除的因素，或确认备份恢复检查');
    if (factors.includes('totp'))
      db.prepare('DELETE FROM account_totp WHERE account_id=?').run(account.id);
    if (factors.includes('passkeys'))
      db.prepare('DELETE FROM account_passkeys WHERE account_id=?').run(
        account.id,
      );
    if (factors.includes('recovery-codes') || factors.includes('totp'))
      db.prepare('DELETE FROM account_recovery_codes WHERE account_id=?').run(
        account.id,
      );
    revokeSecurity(db, account.id);
    securityEvent(
      db,
      account.id,
      'offline_account_recovery',
      'success',
      'local',
      'local',
    );
    if (confirmRestore) {
      db.prepare('UPDATE security_state SET restore_locked=0 WHERE id=1').run();
      securityEvent(
        db,
        account.id,
        'restore_security_confirmed',
        'success',
        'local',
        'local',
      );
    }
    return {
      username: targetUsername,
      owner: username,
      removed: factors,
      restoreConfirmed: confirmRestore,
    };
  })();
}
if (
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  const { values } = parseArgs({
    options: {
      database: { type: 'string' },
      owner: { type: 'string' },
      account: { type: 'string' },
      remove: { type: 'string', multiple: true },
      'confirm-restore': { type: 'boolean' },
      'rotate-encryption': { type: 'boolean' },
      'local-owner-access': { type: 'boolean' },
    },
  });
  if (!values.database || !values.owner || !values['local-owner-access'])
    throw new Error(
      '用法：--database <DB> --owner <用户名> --local-owner-access --remove totp|passkeys|recovery-codes 或 --confirm-restore；此命令仅供有服务器本地所有者访问权限者执行',
    );
  const db = openDb(resolve(values.database));
  try {
    if (values['rotate-encryption']) {
      const owner = db
        .prepare(
          "SELECT a.id FROM account_ids a JOIN account_profiles p ON p.account_id=a.id WHERE a.username=? AND p.role='owner' AND p.status='active'",
        )
        .get(values.owner) as any;
      if (!owner) throw new Error('必须明确指定有效站点所有者账号');
      const rotated = db.transaction(() => {
        const count = rotateSecurityEncryption(db);
        securityEvent(
          db,
          owner.id,
          'encryption_key_rotated',
          'success',
          'local',
          'local',
        );
        return count;
      })();
      console.log(JSON.stringify({ rotated }));
    } else
      console.log(
        JSON.stringify(
          recoverAccount(
            db,
            values.owner,
            values.remove || [],
            !!values['confirm-restore'],
            values.account || values.owner,
          ),
        ),
      );
  } finally {
    db.close();
  }
}

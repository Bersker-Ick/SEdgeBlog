import type { Db } from './db.ts';
import { now, uid } from './db.ts';
import { fail } from './errors.ts';
export type AccountRole = 'owner' | 'admin' | 'editor' | 'author';
export type AccountActor = {
  accountId: string;
  username: string;
  role: AccountRole;
  securityVersion: number;
  permissionsVersion: number;
  sessionTokenHash?: string;
};
export type Capability =
  | 'content.read'
  | 'content.write'
  | 'content.publish'
  | 'content.review'
  | 'content.override'
  | 'media.read'
  | 'media.write'
  | 'settings.manage'
  | 'storage.manage'
  | 'team.manage'
  | 'backup.manage'
  | 'analytics.read'
  | 'analytics.manage'
  | 'security.self'
  | 'template.read'
  | 'template.write'
  | 'comments.manage';
export type Resource = { contentId?: string; mediaId?: string };
const capabilities: Record<AccountRole, Set<Capability>> = {
  owner: new Set([
    'content.read',
    'content.write',
    'content.publish',
    'content.review',
    'content.override',
    'media.read',
    'media.write',
    'settings.manage',
    'storage.manage',
    'team.manage',
    'backup.manage',
    'analytics.read',
    'analytics.manage',
    'security.self',
    'template.read',
    'template.write',
    'comments.manage',
  ]),
  admin: new Set([
    'content.read',
    'content.write',
    'content.publish',
    'content.review',
    'content.override',
    'media.read',
    'media.write',
    'settings.manage',
    'storage.manage',
    'team.manage',
    'analytics.read',
    'analytics.manage',
    'security.self',
    'template.read',
    'template.write',
    'comments.manage',
  ]),
  editor: new Set([
    'content.read',
    'content.write',
    'content.publish',
    'content.review',
    'media.read',
    'media.write',
    'analytics.read',
    'security.self',
    'template.read',
    'template.write',
    'comments.manage',
  ]),
  author: new Set([
    'content.read',
    'content.write',
    'media.read',
    'media.write',
    'analytics.read',
    'security.self',
    'template.read',
    'template.write',
  ]),
};
export function initAuthorization(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS account_profiles(account_id TEXT PRIMARY KEY,role TEXT NOT NULL CHECK(role IN ('owner','admin','editor','author')),status TEXT NOT NULL DEFAULT 'active',security_version INTEGER NOT NULL DEFAULT 1,permissions_version INTEGER NOT NULL DEFAULT 1,verified_email TEXT,created_at TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS authorization_state(id INTEGER PRIMARY KEY CHECK(id=1),maintenance INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS content_ownership(content_id TEXT PRIMARY KEY REFERENCES contents(id),account_id TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS media_ownership(media_id TEXT PRIMARY KEY REFERENCES media(id),account_id TEXT NOT NULL,shared INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS revision_audit(content_id TEXT NOT NULL,revision INTEGER NOT NULL,actor_id TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(content_id,revision));
 CREATE TABLE IF NOT EXISTS account_tombstones(account_id TEXT PRIMARY KEY,username TEXT NOT NULL,deleted_at TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS team_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));`);
  db.transaction(() => {
    const users = db
      .prepare('SELECT username FROM admins ORDER BY username')
      .all() as { username: string }[];
    const initialized = db
      .prepare('SELECT id FROM authorization_state WHERE id=1')
      .get();
    if (!initialized && users.length)
      db.prepare('INSERT INTO authorization_state VALUES(1,?)').run(
        users.length > 1 ? 1 : 0,
      );
    for (const { username } of users) {
      db.prepare('INSERT OR IGNORE INTO account_ids VALUES(?,?)').run(
        username,
        uid(),
      );
      const id = (
        db
          .prepare('SELECT id FROM account_ids WHERE username=?')
          .get(username) as any
      ).id;
      db.prepare(
        'INSERT OR IGNORE INTO account_profiles(account_id,role,created_at) VALUES(?,?,?)',
      ).run(id, !initialized && users.length === 1 ? 'owner' : 'admin', now());
    }
    const owner = db
      .prepare(
        "SELECT account_id FROM account_profiles WHERE role='owner' AND status='active' ORDER BY created_at LIMIT 1",
      )
      .get() as any;
    if (owner) {
      db.prepare(
        'INSERT OR IGNORE INTO content_ownership SELECT id,? FROM contents',
      ).run(owner.account_id);
      db.prepare(
        'INSERT OR IGNORE INTO media_ownership SELECT id,?,0 FROM media',
      ).run(owner.account_id);
    }
  })();
}
export function resolveActor(db: Db, username: string): AccountActor {
  if (
    !db
      .prepare(
        'SELECT 1 FROM account_ids a JOIN account_profiles p ON p.account_id=a.id WHERE a.username=?',
      )
      .get(username) &&
    // 账号可由 setup 在 openDb 之后创建，此时才补一次初始化；初始化内容完全由
    // admins 表决定，admins 中不存在的用户名不可能从中得到账号，无需写事务。
    db.prepare('SELECT 1 FROM admins WHERE username=?').get(username)
  )
    initAuthorization(db);
  if (
    (
      db
        .prepare('SELECT maintenance FROM authorization_state WHERE id=1')
        .get() as any
    )?.maintenance
  )
    fail(503, 'OWNER_SELECTION_REQUIRED', '请先在服务器上指定站点所有者');
  const row = db
    .prepare(
      'SELECT a.id,p.* FROM admins u JOIN account_ids a ON a.username=u.username JOIN account_profiles p ON p.account_id=a.id WHERE u.username=?',
    )
    .get(username) as any;
  if (!row || row.status !== 'active')
    fail(401, 'ACCOUNT_UNAVAILABLE', '账号已停用或已删除，请联系站点所有者');
  return {
    accountId: row.id,
    username,
    role: row.role,
    securityVersion: row.security_version,
    permissionsVersion: row.permissions_version,
  };
}
export function requestActor(
  db: Db,
  session: {
    username: string;
    accountId: string;
    tokenHash: string;
    securityVersion: number;
    permissionsVersion: number;
  },
): AccountActor {
  const actor = resolveActor(db, session.username);
  if (
    actor.accountId !== session.accountId ||
    actor.securityVersion !== session.securityVersion ||
    actor.permissionsVersion !== session.permissionsVersion ||
    !db
      .prepare(
        'SELECT 1 FROM sessions WHERE token_hash=? AND username=? AND expires_at>?',
      )
      .get(session.tokenHash, session.username, now())
  )
    fail(401, 'ACCOUNT_CHANGED', '会话或权限已改变，请重新登录');
  return { ...actor, sessionTokenHash: session.tokenHash };
}
export function can(
  db: Db,
  actor: AccountActor,
  action: Capability,
  resource: Resource = {},
): boolean {
  if (!capabilities[actor.role]?.has(action)) return false;
  if (actor.role === 'owner' || actor.role === 'admin') return true;
  if (
    actor.role === 'author' &&
    resource.contentId &&
    !db
      .prepare(
        'SELECT 1 FROM content_ownership WHERE content_id=? AND account_id=?',
      )
      .get(resource.contentId, actor.accountId)
  )
    return false;
  if (resource.mediaId) {
    const owner = db
      .prepare('SELECT account_id,shared FROM media_ownership WHERE media_id=?')
      .get(resource.mediaId) as any;
    if (
      !owner ||
      (owner.account_id !== actor.accountId &&
        !(action === 'media.read' && owner.shared))
    )
      return false;
  }
  return true;
}
export function authorize(
  db: Db,
  actor: AccountActor,
  action: Capability,
  resource: Resource = {},
) {
  if (
    actor.sessionTokenHash &&
    !db
      .prepare(
        'SELECT 1 FROM sessions WHERE token_hash=? AND username=? AND expires_at>?',
      )
      .get(actor.sessionTokenHash, actor.username, now())
  )
    fail(401, 'ACCOUNT_CHANGED', '会话已结束，请重新登录');
  const fresh = resolveActor(db, actor.username);
  if (
    fresh.accountId !== actor.accountId ||
    fresh.securityVersion !== actor.securityVersion ||
    fresh.permissionsVersion !== actor.permissionsVersion
  )
    fail(401, 'ACCOUNT_CHANGED', '账号权限已更新，请重新登录');
  if (!can(db, fresh, action, resource))
    fail(403, 'FORBIDDEN', '当前账号无权执行此操作');
  return fresh;
}
export function ownContent(db: Db, id: string, actor: AccountActor) {
  db.prepare('INSERT OR IGNORE INTO content_ownership VALUES(?,?)').run(
    id,
    actor.accountId,
  );
  const row = db
    .prepare('SELECT revision FROM contents WHERE id=?')
    .get(id) as any;
  if (row)
    db.prepare('INSERT OR IGNORE INTO revision_audit VALUES(?,?,?,?)').run(
      id,
      row.revision,
      actor.accountId,
      now(),
    );
}
export function ownMedia(db: Db, id: string, actor: AccountActor) {
  db.prepare('INSERT OR IGNORE INTO media_ownership VALUES(?,?,0)').run(
    id,
    actor.accountId,
  );
}
// Exact route patterns: an unregistered new management route never inherits access.
const routes: [string, RegExp, Capability][] = [
  ['GET', /^session$/, 'security.self'],
  ['GET|DELETE', /^account\/sessions(?:\/[^/]+)?$/, 'security.self'],
  ['PUT', /^accounts\/password$/, 'security.self'],
  ['GET|POST', /^accounts$/, 'team.manage'],
  ['DELETE', /^accounts\/[^/]+$/, 'team.manage'],
  ['PATCH', /^accounts\/[^/]+\/(role|status)$/, 'team.manage'],
  [
    'GET|POST|PUT|PATCH|DELETE',
    /^security(?:\/(?:step-up|totp\/(?:setup|confirm)|totp|passkeys(?:\/[^/]+)?|recovery-codes\/rotate|email\/(?:request|confirm)|events))?$/,
    'security.self',
  ],
  ['GET', /^writing\/(plugins|settings)$/, 'content.read'],
  ['GET', /^contents(?:\/[^/]+(?:\/revisions)?)?$/, 'content.read'],
  ['POST', /^contents$/, 'content.write'],
  ['PUT', /^contents\/[^/]+$/, 'content.write'],
  ['POST', /^contents\/[^/]+\/summarize$/, 'settings.manage'],
  ['GET', /^preview-context$/, 'content.write'],
  ['POST', /^preview$/, 'content.write'],
  ['POST', /^writing\/(save|batch)$/, 'content.write'],
  ['GET', /^writing\/operations\/[^/]+$/, 'content.read'],
  ['GET|POST', /^writing\/templates$/, 'template.read'],
  ['PATCH|DELETE', /^writing\/templates\/[^/]+$/, 'template.write'],
  ['POST', /^contents\/[^/]+\/reviews$/, 'content.write'],
  ['PATCH', /^contents\/[^/]+\/owner$/, 'team.manage'],
  ['GET', /^reviews(?:\/[^/]+)?$/, 'content.read'],
  ['POST', /^reviews\/[^/]+\/(comments|cancel)$/, 'content.write'],
  ['POST', /^reviews\/[^/]+\/decision$/, 'content.review'],
  ['GET|PUT', /^settings$/, 'settings.manage'],
  ['POST', /^publish$/, 'content.publish'],
  ['POST', /^contents\/[^/]+\/withdraw$/, 'content.override'],
  ['GET', /^releases$/, 'content.publish'],
  [
    'GET|POST',
    /^releases\/[^/]+\/capacity(?:\/acknowledge)?$/,
    'content.publish',
  ],
  ['GET', /^storage-policies$/, 'media.read'],
  [
    'POST|PATCH',
    /^storage-policies(?:\/[^/]+(?:\/(?:default|probe))?)?$/,
    'storage.manage',
  ],
  ['POST', /^assets\/[^/]+\/versions\/[^/]+\/transfer$/, 'media.write'],
  ['POST', /^releases\/[^/]+\/(rollback|retry)$/, 'content.override'],
  [
    'GET|POST|PUT|PATCH|DELETE',
    /^themes(?:\/[^/]+(?:\/(config|copy-config|screenshot))?)?$/,
    'settings.manage',
  ],
  [
    'GET|POST',
    /^theme-previews(?:\/[^/]+(?:\/(access|publish))?)?$/,
    'settings.manage',
  ],
  [
    'GET|POST|PATCH',
    /^media(?:\/(query|groups|batch|uploads\/[^/]+|[^/]+(?:\/references)?))?$/,
    'media.read',
  ],
  [
    'GET|POST|PUT|PATCH|DELETE',
    /^assets(?:\/(?:uploads(?:\/[^/]+(?:\/(?:parts\/\d+|complete))?)?|jobs\/[^/]+(?:\/(?:retry|reconcile))?|[^/]+(?:\/(?:versions|retry|reconcile|source|share))?))?$/,
    'media.read',
  ],
  ['GET|POST', /^comments$/, 'comments.manage'],
  ['PATCH', /^comments\/[^/]+$/, 'comments.manage'],
  ['POST', /^comments\/[^/]+\/reply$/, 'comments.manage'],
  ['GET|PUT', /^moderation$/, 'comments.manage'],
  [
    'POST|DELETE',
    /^moderation\/notifications\/[^/]+(?:\/retry)?$/,
    'comments.manage',
  ],
  ['GET|POST', /^backups(?:\/[^/]+)?$/, 'backup.manage'],
  ['GET', /^export$/, 'backup.manage'],
  [
    'GET|PUT|POST',
    /^operations(?:\/(?:backups(?:\/[^/]+\/(retry|reconcile))?|alerts\/[^/]+\/acknowledge))?$/,
    'backup.manage',
  ],
  [
    'GET|POST|DELETE',
    /^publish-schedules(?:\/[^/]+(?:\/reschedule)?)?$/,
    'content.publish',
  ],
  ['GET|PUT', /^plugins(?:\/[^/]+)?$/, 'settings.manage'],
  [
    'GET|POST|PUT|DELETE',
    /^feeds(?:\/[^/]+(?:\/refresh)?)?$/,
    'settings.manage',
  ],
  ['GET|POST', /^extension-jobs(?:\/[^/]+(?:\/retry)?)?$/, 'settings.manage'],
  ['GET', /^subscribers$/, 'settings.manage'],
  [
    'GET',
    /^analytics\/(overview|contents|sources|search|conversions)$/,
    'analytics.read',
  ],
  ['GET|PUT|DELETE', /^analytics\/settings$/, 'analytics.manage'],
];
export function authorizeRoute(
  db: Db,
  actor: AccountActor,
  method: string,
  path: string,
) {
  const route = path.replace(/^\/api\/admin\//, '');
  const entry = routes.find(
    ([methods, pattern]) =>
      methods.split('|').includes(method) && pattern.test(route),
  );
  if (!entry) fail(403, 'UNREGISTERED_CAPABILITY', '此操作尚未开放');
  const match = /^contents\/([^/]+)/.exec(route);
  authorize(
    db,
    actor,
    entry[2],
    match ? { contentId: decodeURIComponent(match[1]) } : {},
  );
}

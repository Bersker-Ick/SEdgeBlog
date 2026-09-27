import {
  collectionDefinitions,
  categoryEntries,
  taxonomyPath,
  type ContentBundle,
} from '../../../packages/contracts/src/index.ts';
import Database from 'better-sqlite3';
import { randomBytes, createHmac } from 'node:crypto';
import { z } from 'zod';
import type { Hono } from 'hono';
import {
  AnalyticsSettingsSchema,
  AnalyticsBatchSchema,
  AnalyticsAttributionSchema,
  type PublicAnalytics,
} from '../../../packages/contracts/src/analytics.ts';
import { type Db, uid, now } from './db.ts';
import { settings } from './content.ts';
import {
  requestActor,
  authorize,
  type AccountActor,
} from './authorization.ts';
import { fail } from './errors.ts';
export function initAnalytics(db: Db) {
  db.exec(`CREATE TABLE IF NOT EXISTS analytics_state(id INTEGER PRIMARY KEY CHECK(id=1),settings TEXT NOT NULL,site_id TEXT NOT NULL,epoch TEXT NOT NULL,secret TEXT NOT NULL,started_at TEXT,raw_available_from TEXT);
 CREATE TABLE IF NOT EXISTS analytics_events(id INTEGER PRIMARY KEY AUTOINCREMENT,epoch TEXT NOT NULL,event_id TEXT NOT NULL,event_type TEXT NOT NULL,day TEXT NOT NULL,content_id TEXT NOT NULL,path TEXT NOT NULL,source TEXT NOT NULL,session_key TEXT,visitor_key TEXT,properties TEXT NOT NULL,received_at TEXT NOT NULL,UNIQUE(epoch,event_id));
 CREATE INDEX IF NOT EXISTS analytics_events_day ON analytics_events(day);
 CREATE TABLE IF NOT EXISTS analytics_daily(day TEXT NOT NULL,content_id TEXT NOT NULL,path TEXT NOT NULL,event_type TEXT NOT NULL,source TEXT NOT NULL,count INTEGER NOT NULL,PRIMARY KEY(day,content_id,path,event_type,source));
 CREATE TABLE IF NOT EXISTS analytics_daily_visitors(day TEXT NOT NULL,content_id TEXT NOT NULL,kind TEXT NOT NULL,anonymous_key TEXT NOT NULL,PRIMARY KEY(day,content_id,kind,anonymous_key));
 CREATE TABLE IF NOT EXISTS analytics_aggregation_cursor(epoch TEXT PRIMARY KEY,last_id INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS analytics_search_daily(day TEXT NOT NULL,term TEXT NOT NULL,duration TEXT NOT NULL,results_bucket TEXT NOT NULL,count INTEGER NOT NULL,PRIMARY KEY(day,term,duration,results_bucket));
 CREATE TABLE IF NOT EXISTS analytics_conversion_receipts(id TEXT PRIMARY KEY,subscriber_key TEXT NOT NULL,accepted_at TEXT NOT NULL,confirmed_at TEXT,content_id TEXT NOT NULL,path TEXT NOT NULL,source TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS analytics_conversion_subscriber ON analytics_conversion_receipts(subscriber_key,accepted_at);
 CREATE TABLE IF NOT EXISTS analytics_audience_history(day TEXT NOT NULL,kind TEXT NOT NULL,count INTEGER NOT NULL,PRIMARY KEY(day,kind));
 CREATE TABLE IF NOT EXISTS analytics_conversion_history(day TEXT NOT NULL,content_id TEXT NOT NULL,path TEXT NOT NULL,source TEXT NOT NULL,accepted INTEGER NOT NULL,confirmed INTEGER NOT NULL,confirmed_seven INTEGER NOT NULL,PRIMARY KEY(day,content_id,path,source));
 CREATE TABLE IF NOT EXISTS analytics_collection_days(day TEXT PRIMARY KEY,accepted INTEGER NOT NULL);
 `);
  db.prepare(
    'INSERT OR IGNORE INTO analytics_state VALUES(1,?,?,?, ?,NULL,NULL)',
  ).run(
    JSON.stringify(AnalyticsSettingsSchema.parse({})),
    uid(),
    uid(),
    randomBytes(32).toString('hex'),
  );
}
function state(db: Db) {
  return db.prepare('SELECT * FROM analytics_state WHERE id=1').get() as any;
}
export function analyticsSettings(db: Db) {
  const s = state(db);
  return {
    ...AnalyticsSettingsSchema.parse(JSON.parse(s.settings)),
    startedAt: s.started_at,
    rawAvailableFrom: s.raw_available_from,
  };
}
export function publicAnalytics(db: Db): PublicAnalytics | undefined {
  const s = state(db),
    v = AnalyticsSettingsSchema.parse(JSON.parse(s.settings));
  if (!v.enabled) return;
  const site = settings(db);
  return {
    schemaVersion: 1,
    enabled: true,
    siteId: s.site_id,
    epoch: s.epoch,
    endpoint: new URL('/api/analytics/events', site.apiUrl || site.siteUrl)
      .href,
    allowedOrigins: [new URL(site.siteUrl).origin],
    estimateVisitors: v.estimateVisitors,
    recordSearchTerms: v.recordSearchTerms,
    respectPrivacy: v.respectPrivacy,
  };
}
function publicRoutes(db: Db) {
  // A target exposes its latest successful bundle, never an arbitrary historical release.
  const releases = db
    .prepare(
      `SELECT DISTINCT r.bundle FROM releases r JOIN deployments d ON d.release_id=r.id
    WHERE d.state='succeeded' AND r.revoked=0 AND NOT EXISTS (
      SELECT 1 FROM deployments newer JOIN releases nr ON nr.id=newer.release_id
      WHERE newer.target=d.target AND newer.state='succeeded' AND nr.generation>r.generation)`,
    )
    .all() as { bundle: string }[];
  const routes = new Map<string, string>();
  const addRoute = (path: string, id = '') =>
    routes.set(normalizedPath(path), id);
  for (const row of releases) {
    const b = JSON.parse(row.bundle) as ContentBundle;
    if (b.preview) continue;
    const posts = b.contents.filter((c) => c.kind === 'post');
    for (const path of [
      '/',
      '/archives',
      '/tags',
      '/categories',
      '/search',
      '/404',
      '/ly',
    ])
      addRoute(path);
    if (b.settings.enhancements?.safeLinks) addRoute('/out');
    for (
      let page = 2;
      page <= Math.ceil(posts.length / b.settings.pageSize);
      page++
    )
      addRoute(`/page/${page}`);
    for (const tag of new Set(posts.flatMap((c) => c.tags)))
      addRoute(taxonomyPath('tags', tag));
    for (const category of categoryEntries(
      b.contents,
      b.settings.categoryDefinitions,
    ))
      addRoute(category.href);
    for (const c of b.contents) addRoute(c.path, c.id);
    for (const collection of collectionDefinitions(
      b.contents,
      b.extensions,
      b.settings.pageSize,
    )) {
      const container = b.contents.find(
        (c) => c.path === collection.containerPath,
      );
      const count =
        collection.kind === 'feeds'
          ? (b.extensions?.feeds.length ?? 0)
          : b.contents.filter((c) => c.kind === collection.contentKind).length;
      for (
        let page = 1;
        page <= Math.max(1, Math.ceil(count / collection.pageSize));
        page++
      )
        addRoute(
          page === 1 ? collection.path : `${collection.path}/page/${page}`,
          container?.id ?? '',
        );
    }
  }
  return routes;
}
function normalizedPath(path: string) {
  // Browsers percent-encode Unicode paths; bundles contain both plain article
  // paths and encoded taxonomy paths. Compare one decoded representation.
  try {
    const decoded = decodeURIComponent(path);
    return decoded === '/' ? '/' : decoded.replace(/\/+$/, '');
  } catch {
    // Malformed encodings cannot match a published route.
    return '';
  }
}
function sourceHost(value?: string) {
  if (!value) return '';
  const v = value.toLowerCase().replace(/\.$/, '');
  if (
    v === 'localhost' ||
    !v.includes('.') ||
    /^\d+[.:]/.test(v) ||
    v.length > 253
  )
    return '';
  return v;
}
function anonymize(s: any, day: string, purpose: string, value: string) {
  return createHmac('sha256', s.secret)
    .update(`${s.epoch}|${day}|${purpose}|${value}`)
    .digest('hex');
}
function safeTerm(term: string | undefined, enabled: boolean) {
  if (!enabled || !term) return '';
  const t = term.trim().slice(0, 80);
  return /@|\d[\d\s+()-]{6,}|[A-Za-z0-9_=-]{24,}|https?:\/\//.test(t) ? '' : t;
}
export function collectAnalytics(db: Db, raw: unknown) {
  const s = state(db),
    config = AnalyticsSettingsSchema.parse(JSON.parse(s.settings));
  if (!config.enabled) fail(403, 'ANALYTICS_DISABLED', '访问统计未启用');
  const input = AnalyticsBatchSchema.parse(raw);
  if (input.siteId !== s.site_id || input.epoch !== s.epoch)
    fail(409, 'ANALYTICS_EPOCH', '采集配置已更新');
  const routes = publicRoutes(db),
    received = now(),
    day = received.slice(0, 10);
  const events = input.events.map((e) => {
    const path = normalizedPath(e.pagePath),
      contentId = routes.get(path);
    if (contentId === undefined || (e.contentId && e.contentId !== contentId))
      fail(400, 'ANALYTICS_PATH', '页面不在公开路由中');
    // Receipt date is the consistent aggregation date. Old buffered events are rejected, not replayed after restore.
    if (Math.abs(Date.parse(e.occurredAt) - Date.now()) > 600000)
      fail(400, 'ANALYTICS_TIME', '事件时间已过期');
    const properties =
      e.eventType === 'search'
        ? {
            ...e.properties,
            term: safeTerm(e.properties.term, config.recordSearchTerms),
          }
        : {};
    return { ...e, path, contentId, properties };
  });
  // A separate non-waiting connection prevents analytics from occupying the primary writer's busy timeout.
  const conn = db.name === ':memory:' ? db : new Database(db.name);
  const oldTimeout =
    db.name === ':memory:'
      ? (db.pragma('busy_timeout', { simple: true }) as number)
      : 0;
  conn.pragma('busy_timeout=0');
  try {
    return conn
      .transaction(() => {
        const count =
          (
            conn
              .prepare(
                'SELECT accepted FROM analytics_collection_days WHERE day=?',
              )
              .get(day) as any
          )?.accepted ?? 0;
        const seen = new Set<string>();
        const existing = conn.prepare(
          'SELECT 1 FROM analytics_events WHERE epoch=? AND event_id=?',
        );
        const fresh = events.filter((event) => {
          if (seen.has(event.eventId)) return false;
          seen.add(event.eventId);
          return !existing.get(s.epoch, event.eventId);
        });
        if (count + fresh.length > config.dailyBudget)
          fail(429, 'ANALYTICS_BUDGET', '当日采集已达到限额');
        let accepted = 0;
        for (const e of fresh) {
          accepted += conn
            .prepare(
              'INSERT OR IGNORE INTO analytics_events(epoch,event_id,event_type,day,content_id,path,source,session_key,visitor_key,properties,received_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)',
            )
            .run(
              s.epoch,
              e.eventId,
              e.eventType,
              day,
              e.contentId,
              e.path,
              sourceHost(e.referrerHost),
              e.sessionId ? anonymize(s, day, 'session', e.sessionId) : null,
              config.estimateVisitors && e.visitorToken
                ? anonymize(s, day, 'visitor', e.visitorToken)
                : null,
              JSON.stringify(e.properties),
              received,
            ).changes;
        }
        conn
          .prepare(
            'INSERT INTO analytics_collection_days VALUES(?,?) ON CONFLICT(day) DO UPDATE SET accepted=accepted+excluded.accepted',
          )
          .run(day, accepted);
        return { accepted };
      })
      .immediate();
  } finally {
    if (conn !== db) conn.close();
    else conn.pragma(`busy_timeout=${oldTimeout}`);
  }
}
export function aggregateAnalytics(db: Db, limit = 500) {
  return db.transaction(() => {
    const s = state(db),
      cursor =
        (
          db
            .prepare(
              'SELECT last_id FROM analytics_aggregation_cursor WHERE epoch=?',
            )
            .get(s.epoch) as any
        )?.last_id ?? 0;
    const rows = db
      .prepare(
        'SELECT * FROM analytics_events WHERE epoch=? AND id>? ORDER BY id LIMIT ?',
      )
      .all(s.epoch, cursor, Math.min(1000, limit)) as any[];
    for (const r of rows) {
      db.prepare(
        'INSERT INTO analytics_daily VALUES(?,?,?,?,?,1) ON CONFLICT(day,content_id,path,event_type,source) DO UPDATE SET count=count+1',
      ).run(r.day, r.content_id, r.path, r.event_type, r.source);
      if (r.event_type === 'pageview')
        for (const [kind, key] of [
          ['session', r.session_key],
          ['visitor', r.visitor_key],
        ])
          if (key)
            db.prepare(
              'INSERT OR IGNORE INTO analytics_daily_visitors VALUES(?,?,?,?)',
            ).run(r.day, r.content_id, kind, key);
      if (r.event_type === 'search') {
        const p = JSON.parse(r.properties);
        db.prepare(
          'INSERT INTO analytics_search_daily VALUES(?,?,?,?,1) ON CONFLICT(day,term,duration,results_bucket) DO UPDATE SET count=count+1',
        ).run(
          r.day,
          p.term ?? '',
          p.duration,
          p.resultCount === 0 ? 'zero' : p.resultCount < 10 ? 'few' : 'many',
        );
      }
    }
    if (rows.length)
      db.prepare(
        'INSERT INTO analytics_aggregation_cursor VALUES(?,?) ON CONFLICT(epoch) DO UPDATE SET last_id=excluded.last_id',
      ).run(s.epoch, rows.at(-1).id);
    return rows.length;
  })();
}
export function maintainAnalytics(db: Db) {
  aggregateAnalytics(db);
  const raw = new Date(Date.now() - 30 * 86400000).toISOString().slice(0, 10),
    summary = new Date(Date.now() - 730 * 86400000).toISOString().slice(0, 10);
  db.prepare(
    'DELETE FROM analytics_events WHERE id IN (SELECT id FROM analytics_events WHERE day<? LIMIT 500)',
  ).run(raw);
  for (const table of [
    'analytics_daily',
    'analytics_daily_visitors',
    'analytics_search_daily',
    'analytics_collection_days',
    'analytics_audience_history',
    'analytics_conversion_history',
  ])
    db.prepare(`DELETE FROM ${table} WHERE day<?`).run(summary);
  db.prepare(
    'DELETE FROM analytics_conversion_receipts WHERE accepted_at<?',
  ).run(summary);
  db.prepare(
    'UPDATE analytics_state SET raw_available_from=CASE WHEN raw_available_from IS NULL OR raw_available_from<? THEN ? ELSE raw_available_from END WHERE id=1',
  ).run(raw, raw);
}
export function analyticsAttribution(db: Db, raw: unknown) {
  if (!raw) return null;
  const parsed = AnalyticsAttributionSchema.safeParse(raw);
  if (!parsed.success) return null;
  const s = state(db),
    c = analyticsSettings(db),
    a = parsed.data;
  if (!c.enabled || a.siteId !== s.site_id || a.epoch !== s.epoch) return null;
  const path = normalizedPath(a.pagePath),
    id = publicRoutes(db).get(path);
  if (id === undefined || (a.contentId && id !== a.contentId)) return null;
  return { contentId: id, path, source: sourceHost(a.referrerHost) };
}
export function recordSubscriptionAccepted(
  db: Db,
  subscriberId: string,
  operationId: string,
  attribution: unknown,
) {
  const a = analyticsAttribution(db, attribution);
  if (!a) return;
  const s = state(db);
  db.prepare(
    'INSERT OR IGNORE INTO analytics_conversion_receipts VALUES(?,?,?,NULL,?,?,?)',
  ).run(
    operationId,
    createHmac('sha256', s.secret)
      .update(`conversion|${subscriberId}`)
      .digest('hex'),
    now(),
    a.contentId,
    a.path,
    a.source,
  );
}
export function recordSubscriptionConfirmed(db: Db, subscriberId: string) {
  if (!analyticsSettings(db).enabled) return;
  const s = state(db),
    key = createHmac('sha256', s.secret)
      .update(`conversion|${subscriberId}`)
      .digest('hex');
  const row = db
    .prepare(
      'SELECT id FROM analytics_conversion_receipts WHERE subscriber_key=? AND confirmed_at IS NULL ORDER BY accepted_at DESC LIMIT 1',
    )
    .get(key) as any;
  if (row)
    db.prepare(
      'UPDATE analytics_conversion_receipts SET confirmed_at=? WHERE id=? AND confirmed_at IS NULL',
    ).run(now(), row.id);
}
export function prepareAnalyticsBackup(db: Db, compactSnapshot = true) {
  // Complete the snapshot's summaries before removing its pending raw events.
  // The caller supplies the backup copy; this must not scrub the live database.
  while (aggregateAnalytics(db, 1000)) {
    // Drain every pending batch before the summaries are frozen.
  }
  db.exec(`INSERT INTO analytics_audience_history SELECT day,kind,count(DISTINCT anonymous_key) FROM analytics_daily_visitors WHERE 1 GROUP BY day,kind ON CONFLICT(day,kind) DO UPDATE SET count=count+excluded.count;
 INSERT INTO analytics_conversion_history SELECT substr(accepted_at,1,10),content_id,path,source,count(*),sum(CASE WHEN confirmed_at IS NOT NULL THEN 1 ELSE 0 END),sum(CASE WHEN confirmed_at IS NOT NULL AND julianday(confirmed_at)-julianday(accepted_at)<=7 THEN 1 ELSE 0 END) FROM analytics_conversion_receipts WHERE 1 GROUP BY substr(accepted_at,1,10),content_id,path,source ON CONFLICT(day,content_id,path,source) DO UPDATE SET accepted=accepted+excluded.accepted,confirmed=confirmed+excluded.confirmed,confirmed_seven=confirmed_seven+excluded.confirmed_seven;`);
  db.exec(
    'DELETE FROM analytics_events; DELETE FROM analytics_daily_visitors; DELETE FROM analytics_conversion_receipts; DELETE FROM analytics_aggregation_cursor;',
  );
  db.prepare('UPDATE analytics_state SET secret=? WHERE id=1').run(
    randomBytes(32).toString('hex'),
  );
  // Row deletion alone leaves identifiers in SQLite free pages. Only backup
  // copies are compacted here, outside any transaction; never the live writer.
  if (compactSnapshot) db.exec('VACUUM');
}
export function resetAnalyticsAfterRestore(db: Db) {
  prepareAnalyticsBackup(db, false);
  db.prepare(
    'UPDATE analytics_state SET epoch=?,raw_available_from=? WHERE id=1',
  ).run(uid(), now().slice(0, 10));
}
const rangeSchema = z
  .object({ from: z.iso.date(), to: z.iso.date() })
  .refine(
    (r) =>
      r.from <= r.to && Date.parse(r.to) - Date.parse(r.from) <= 365 * 86400000,
    '日期范围最长366天',
  );
function readRange(query: Record<string, string>) {
  return rangeSchema.parse({
    from:
      query.from ??
      new Date(Date.now() - 29 * 86400000).toISOString().slice(0, 10),
    to: query.to ?? now().slice(0, 10),
  });
}
function scope(actor: AccountActor, alias = '') {
  return actor.role === 'author'
    ? ` AND ${alias}content_id IN (SELECT content_id FROM content_ownership WHERE account_id=@actor)`
    : '';
}
export function queryAnalytics(
  db: Db,
  actor: AccountActor,
  view: string,
  query: Record<string, string>,
) {
  authorize(db, actor, 'analytics.read');
  const range = readRange(query),
    params = { ...range, actor: actor.accountId };
  const sc = scope(actor);
  const rows = db
    .prepare(
      `SELECT day,event_type eventType,sum(count) count FROM analytics_daily WHERE day>=@from AND day<=@to${sc} GROUP BY day,event_type ORDER BY day`,
    )
    .all(params);
  if (view === 'overview') {
    const days =
      Math.round((Date.parse(range.to) - Date.parse(range.from)) / 86400000) +
      1;
    const previous = {
      from: new Date(Date.parse(range.from) - days * 86400000)
        .toISOString()
        .slice(0, 10),
      to: new Date(Date.parse(range.from) - 86400000)
        .toISOString()
        .slice(0, 10),
      actor: actor.accountId,
    };
    return {
      settings: analyticsSettings(db),
      range,
      trend: rows,
      previous: db
        .prepare(
          `SELECT event_type eventType,sum(count) count FROM analytics_daily WHERE day>=@from AND day<=@to${sc} GROUP BY event_type`,
        )
        .all(previous),
      dailyAudience: db
        .prepare(
          `SELECT day,kind,sum(count) count FROM (SELECT day,kind,count(DISTINCT anonymous_key) count FROM analytics_daily_visitors WHERE day>=@from AND day<=@to${sc} GROUP BY day,kind ${actor.role === 'author' ? '' : 'UNION ALL SELECT day,kind,count FROM analytics_audience_history WHERE day>=@from AND day<=@to'}) GROUP BY day,kind ORDER BY day`,
        )
        .all(params),
      collectedDays: db
        .prepare(
          'SELECT day FROM analytics_collection_days WHERE day>=@from AND day<=@to ORDER BY day',
        )
        .all({ from: range.from, to: range.to }),
    };
  }
  if (view === 'contents')
    return db
      .prepare(
        `SELECT content_id contentId,path,sum(count) views FROM analytics_daily WHERE day>=@from AND day<=@to AND event_type='pageview'${sc} GROUP BY content_id,path ORDER BY views DESC LIMIT 100`,
      )
      .all(params);
  if (view === 'sources')
    return db
      .prepare(
        `SELECT source,sum(count) views FROM analytics_daily WHERE day>=@from AND day<=@to AND event_type='pageview'${sc} GROUP BY source ORDER BY views DESC LIMIT 100`,
      )
      .all(params);
  if (view === 'search') {
    // Searches are a site-wide action without an owned article. Authors cannot inspect site search terms.
    if (actor.role === 'author') return { terms: [], buckets: [] };
    return {
      terms: db
        .prepare(
          "SELECT term,sum(count) count FROM (SELECT CASE WHEN sum(count)>=5 AND term!='' THEN term ELSE '其他' END term,sum(count) count FROM analytics_search_daily WHERE day>=? AND day<=? GROUP BY term) GROUP BY term ORDER BY count DESC LIMIT 100",
        )
        .all(range.from, range.to),
      buckets: db
        .prepare(
          'SELECT duration,results_bucket resultsBucket,sum(count) count FROM analytics_search_daily WHERE day>=? AND day<=? GROUP BY duration,results_bucket',
        )
        .all(range.from, range.to),
    };
  }
  if (view === 'conversions') {
    const live = db
      .prepare(
        `SELECT count(*) accepted,sum(CASE WHEN confirmed_at IS NOT NULL THEN 1 ELSE 0 END) confirmedForCohort,sum(CASE WHEN julianday('now')-julianday(accepted_at)>=7 THEN 1 ELSE 0 END) matureAccepted,sum(CASE WHEN julianday('now')-julianday(accepted_at)>=7 AND confirmed_at IS NOT NULL AND julianday(confirmed_at)-julianday(accepted_at)<=7 THEN 1 ELSE 0 END) matureConfirmed FROM analytics_conversion_receipts WHERE substr(accepted_at,1,10)>=@from AND substr(accepted_at,1,10)<=@to${sc}`,
      )
      .get(params) as any;
    const history = db
      .prepare(
        `SELECT sum(accepted) accepted,sum(confirmed) confirmedForCohort,sum(CASE WHEN julianday('now')-julianday(day||'T23:59:59Z')>=7 THEN accepted ELSE 0 END) matureAccepted,sum(CASE WHEN julianday('now')-julianday(day||'T23:59:59Z')>=7 THEN confirmed_seven ELSE 0 END) matureConfirmed FROM analytics_conversion_history WHERE day>=@from AND day<=@to${sc}`,
      )
      .get(params) as any;
    return Object.fromEntries(
      Object.keys(live).map((key) => [
        key,
        (live[key] || 0) + (history[key] || 0),
      ]),
    );
  }

  fail(400, 'ANALYTICS_QUERY', '不支持的统计维度');
}
const collectionLimiters = new WeakMap<
  Db,
  Map<string, { at: number; count: number }>
>();
const limiterSalt = randomBytes(32);
function clearSearchTerms(db: Db) {
  const buckets = db
    .prepare(
      'SELECT day,duration,results_bucket,sum(count) count FROM analytics_search_daily GROUP BY day,duration,results_bucket',
    )
    .all() as any[];
  db.exec(
    "DELETE FROM analytics_search_daily; UPDATE analytics_events SET properties=json_set(properties,'$.term','') WHERE event_type='search'",
  );
  const insert = db.prepare(
    "INSERT INTO analytics_search_daily VALUES(?,'',?,?,?)",
  );
  for (const bucket of buckets)
    insert.run(
      bucket.day,
      bucket.duration,
      bucket.results_bucket,
      bucket.count,
    );
}
export function registerAnalyticsRoutes(
  app: Hono<any>,
  db: Db,
  source: (c: any) => string = () => 'direct',
) {
  const limiter = new Map<string, { at: number; count: number }>();
  collectionLimiters.set(db, limiter);
  app.post('/api/analytics/events', async (c) => {
    const origin = c.req.header('origin'),
      site = settings(db);
    if (origin !== new URL(site.siteUrl).origin)
      fail(403, 'ORIGIN_DENIED', '采集来源不允许');
    const key = createHmac('sha256', limiterSalt)
        .update(source(c))
        .digest('hex'),
      timestamp = Date.now(),
      previous = limiter.get(key);
    if (previous && timestamp - previous.at < 10000) {
      if (previous.count >= 60) fail(429, 'ANALYTICS_RATE', '采集请求过于频繁');
      previous.count++;
    } else {
      if (limiter.size >= 10000) {
        for (const [key, item] of limiter)
          if (timestamp - item.at >= 10000) limiter.delete(key);
        if (limiter.size >= 10000) fail(429, 'ANALYTICS_RATE', '采集暂忙');
      }
      limiter.set(key, { at: timestamp, count: 1 });
    }
    const bytes = await c.req.arrayBuffer();
    if (bytes.byteLength > 8192) fail(413, 'TOO_LARGE', '采集批次过大');
    try {
      return c.json(
        {
          data: collectAnalytics(
            db,
            JSON.parse(new TextDecoder().decode(bytes)),
          ),
        },
        202,
      );
    } catch (e) {
      if ((e as any).code === 'SQLITE_BUSY')
        return c.json(
          { error: { code: 'ANALYTICS_BUSY', message: '采集暂忙' } },
          503,
        );
      throw e;
    }
  });
  app.get('/api/admin/analytics/settings', (c) =>
    c.json({ data: analyticsSettings(db) }),
  );
  app.put('/api/admin/analytics/settings', async (c) => {
    const a = requestActor(db, c.get('session')),
      input = AnalyticsSettingsSchema.parse(await c.req.json());
    authorize(db, a, 'analytics.manage');
    db.transaction(() => {
      db.prepare(
        'UPDATE analytics_state SET settings=?,started_at=CASE WHEN ? AND started_at IS NULL THEN ? ELSE started_at END WHERE id=1',
      ).run(JSON.stringify(input), input.enabled ? 1 : 0, now());
      if (!input.estimateVisitors)
        db.exec(
          "DELETE FROM analytics_daily_visitors WHERE kind='visitor'; DELETE FROM analytics_audience_history WHERE kind='visitor'; UPDATE analytics_events SET visitor_key=NULL",
        );
      if (!input.recordSearchTerms) clearSearchTerms(db);
    })();
    return c.json({ data: analyticsSettings(db) });
  });
  app.delete('/api/admin/analytics/settings', (c) => {
    const a = requestActor(db, c.get('session'));
    authorize(db, a, 'analytics.manage');
    db.transaction(() => {
      clearSearchTerms(db);
    })();
    return c.json({ data: { deleted: true } });
  });
  for (const view of [
    'overview',
    'contents',
    'sources',
    'search',
    'conversions',
  ])
    app.get(`/api/admin/analytics/${view}`, (c) =>
      c.json({
        data: queryAnalytics(
          db,
          requestActor(db, c.get('session')),
          view,
          c.req.query(),
        ),
      }),
    );
}

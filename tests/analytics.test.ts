import test from 'node:test';
import assert from 'node:assert/strict';
import Database from 'better-sqlite3';
import { mkdtemp, rm, readFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { createApp } from '../apps/server/src/app.ts';
import { newSession } from '../apps/server/src/auth.ts';
import {
  ContentInputSchema,
  taxonomyPath,
} from '../packages/contracts/src/index.ts';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
  ownContent,
} from '../apps/server/src/authorization.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import {
  collectAnalytics,
  analyticsAttribution,
  aggregateAnalytics,
  publicAnalytics,
  queryAnalytics,
  prepareAnalyticsBackup,
  resetAnalyticsAfterRestore,
  recordSubscriptionAccepted,
  recordSubscriptionConfirmed,
} from '../apps/server/src/analytics.ts';
async function fixture() {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-analytics-')),
    db = openDb(join(dir, 'blog.sqlite'));
  db.prepare("INSERT INTO admins VALUES('owner','unused')").run();
  initAuthorization(db);
  const p = saveContent(db, {
    title: 'visible',
    body: 'public',
    path: '/article',
  });
  ownContent(db, p.id, resolveActor(db, 'owner'));
  const r = queueRelease(db, [{ id: p.id, revision: 1 }], ['test']);
  db.prepare(
    "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,1,'succeeded')",
  ).run(randomUUID(), r.releaseId, 'test');
  db.prepare('UPDATE analytics_state SET settings=?').run(
    JSON.stringify({
      enabled: true,
      estimateVisitors: true,
      recordSearchTerms: true,
      respectPrivacy: true,
      dailyBudget: 1000,
    }),
  );
  const config = publicAnalytics(db)!;
  return {
    db,
    dir,
    p,
    r,
    config,
    async close() {
      db.close();
      await rm(dir, { recursive: true, force: true });
    },
  };
}
function event(f: any, extra: any = {}) {
  return {
    schemaVersion: 1,
    eventId: randomUUID(),
    eventType: 'pageview',
    pagePath: '/article',
    contentId: f.p.id,
    releaseId: f.r.releaseId,
    occurredAt: new Date().toISOString(),
    sessionId: randomUUID(),
    visitorToken: randomUUID(),
    properties: {},
    ...extra,
  };
}
function batch(f: any, events: any[]) {
  return { siteId: f.config.siteId, epoch: f.config.epoch, events };
}
test('committed collection deduplicates retries and aggregation cursor is atomic; identifiers are purpose-separated daily hashes', async () => {
  const f = await fixture();
  try {
    const e = event(f);
    assert.equal(collectAnalytics(f.db, batch(f, [e])).accepted, 1);
    assert.equal(collectAnalytics(f.db, batch(f, [e])).accepted, 0);
    const row = f.db.prepare('SELECT * FROM analytics_events').get() as any;
    assert.notEqual(row.session_key, e.sessionId);
    assert.notEqual(row.visitor_key, e.visitorToken);
    assert.notEqual(row.session_key, row.visitor_key);
    f.db.exec(
      "CREATE TRIGGER fail_cursor BEFORE INSERT ON analytics_aggregation_cursor BEGIN SELECT RAISE(ABORT,'interrupt'); END;",
    );
    assert.throws(() => aggregateAnalytics(f.db));
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM analytics_daily').get() as any).n,
      0,
    );
    f.db.exec('DROP TRIGGER fail_cursor');
    assert.equal(aggregateAnalytics(f.db), 1);
    assert.equal(aggregateAnalytics(f.db), 0);
    assert.equal(
      (f.db.prepare('SELECT count FROM analytics_daily').get() as any).count,
      1,
    );
  } finally {
    await f.close();
  }
});

test('browser-encoded Chinese article and taxonomy paths collect and attribute to the same published route', async () => {
  const f = await fixture();
  try {
    const path = '/' + '中文长路径'.repeat(15);
    const post = saveContent(f.db, {
      title: '中文',
      body: '正文',
      path,
      tags: ['中文标签'],
    });
    const r = queueRelease(f.db, [{ id: post.id, revision: 1 }], ['test']);
    f.db
      .prepare(
        "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'succeeded')",
      )
      .run(randomUUID(), r.releaseId, 'test', r.generation);
    const encoded = new URL(path + '/', 'https://example.invalid').pathname;
    assert.ok(encoded.length > 500);
    assert.equal(
      collectAnalytics(
        f.db,
        batch(f, [
          event(f, {
            contentId: post.id,
            releaseId: r.releaseId,
            pagePath: encoded,
          }),
        ]),
      ).accepted,
      1,
    );
    const attribution = analyticsAttribution(f.db, {
      siteId: f.config.siteId,
      epoch: f.config.epoch,
      pagePath: encoded,
      contentId: post.id,
    });
    assert.equal(attribution?.contentId, post.id);
    assert.equal(attribution?.path, path);
    const tag = taxonomyPath('tags', '中文标签');
    assert.equal(
      collectAnalytics(
        f.db,
        batch(f, [
          event(f, {
            pagePath: tag.toLowerCase(),
            contentId: undefined,
          }),
        ]),
      ).accepted,
      1,
    );
    assert.throws(
      () =>
        collectAnalytics(
          f.db,
          batch(f, [
            event(f, {
              pagePath: '/%E4%ZZ',
              contentId: undefined,
            }),
          ]),
        ),
      (e: any) => e.code === 'ANALYTICS_PATH',
    );
    assert.equal(
      analyticsAttribution(f.db, {
        siteId: f.config.siteId,
        epoch: f.config.epoch,
        pagePath: '/%E4%ZZ',
      }),
      null,
    );
  } finally {
    await f.close();
  }
});
test('collector rejects private paths, forged content, stale epochs, unknown properties, email searches and budget excess', async () => {
  const f = await fixture();
  try {
    for (const e of [
      event(f, { pagePath: '/admin' }),
      event(f, { contentId: randomUUID() }),
      event(f, { properties: { email: 'private@example.invalid' } }),
      event(f, { occurredAt: '2000-01-01T00:00:00.000Z' }),
    ])
      assert.throws(() => collectAnalytics(f.db, batch(f, [e])));
    collectAnalytics(
      f.db,
      batch(f, [
        event(f, {
          eventType: 'search',
          pagePath: '/search',
          contentId: undefined,
          properties: {
            resultCount: 1,
            duration: 'fast',
            term: 'private@example.invalid',
          },
        }),
      ]),
    );
    assert.doesNotMatch(
      JSON.stringify(f.db.prepare('SELECT * FROM analytics_events').all()),
      /private@example/,
    );
    f.db.prepare('UPDATE analytics_collection_days SET accepted=1000').run();
    assert.throws(
      () => collectAnalytics(f.db, batch(f, [event(f)])),
      (e: any) => e.code === 'ANALYTICS_BUDGET',
    );
    resetAnalyticsAfterRestore(f.db);
    assert.throws(
      () => collectAnalytics(f.db, batch(f, [event(f)])),
      (e: any) => e.code === 'ANALYTICS_EPOCH',
    );
  } finally {
    await f.close();
  }
});
test('analytics write lock fails without primary 5-second wait and does not change writer timeout', async () => {
  const f = await fixture();
  const lock = new Database(f.db.name);
  try {
    lock.exec('BEGIN IMMEDIATE');
    const start = performance.now();
    assert.throws(
      () => collectAnalytics(f.db, batch(f, [event(f)])),
      (e: any) => e.code === 'SQLITE_BUSY',
    );
    assert(performance.now() - start < 300);
    assert.equal(f.db.pragma('busy_timeout', { simple: true }), 5000);
    lock.exec('ROLLBACK');
    collectAnalytics(f.db, batch(f, [event(f)]));
  } finally {
    if (lock.inTransaction) lock.exec('ROLLBACK');
    lock.close();
    await f.close();
  }
});
test('author analytics are server-scoped; backup cleanup runs only on snapshot and new restore epoch starts at new rows', async () => {
  const f = await fixture();
  try {
    f.db.prepare("INSERT INTO admins VALUES('author','unused')").run();
    initAuthorization(f.db);
    const a = resolveActor(f.db, 'author');
    f.db
      .prepare("UPDATE account_profiles SET role='author' WHERE account_id=?")
      .run(a.accountId);
    collectAnalytics(f.db, batch(f, [event(f)]));
    aggregateAnalytics(f.db);
    const who = resolveActor(f.db, 'author');
    assert.deepEqual(queryAnalytics(f.db, who, 'contents', {}), []);
    const file = join(f.dir, 'backup.sqlite');
    await f.db.backup(file);
    const copy = new Database(file);
    prepareAnalyticsBackup(copy);
    assert.equal(
      (copy.prepare('SELECT count(*) n FROM analytics_events').get() as any).n,
      0,
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM analytics_events').get() as any).n,
      1,
    );
    assert.equal(
      (copy.prepare('SELECT count FROM analytics_daily').get() as any).count,
      1,
    );
    resetAnalyticsAfterRestore(copy);
    const config = publicAnalytics(copy)!;
    collectAnalytics(copy, { ...batch(f, [event(f)]), epoch: config.epoch });
    aggregateAnalytics(copy);
    assert.equal(
      (copy.prepare('SELECT count FROM analytics_daily').get() as any).count,
      2,
    );
    copy.close();
  } finally {
    await f.close();
  }
});
test('subscription acceptance and confirmation use server receipts with no email and confirmation counted only once', async () => {
  const f = await fixture();
  try {
    const op = randomUUID(),
      subscriber = randomUUID(),
      attribution = {
        siteId: f.config.siteId,
        epoch: f.config.epoch,
        pagePath: '/article',
        contentId: f.p.id,
      };
    recordSubscriptionAccepted(f.db, subscriber, op, attribution);
    recordSubscriptionAccepted(f.db, subscriber, op, attribution);
    recordSubscriptionConfirmed(f.db, subscriber);
    recordSubscriptionConfirmed(f.db, subscriber);
    const result = queryAnalytics(
      f.db,
      resolveActor(f.db, 'owner'),
      'conversions',
      {},
    ) as any;
    assert.equal(result.accepted, 1);
    assert.equal(result.confirmedForCohort, 1);
    assert.equal(result.matureAccepted, 0);
    const row = f.db
      .prepare('SELECT * FROM analytics_conversion_receipts')
      .get() as any;
    assert.notEqual(row.subscriber_key, subscriber);
  } finally {
    await f.close();
  }
});

test('collection excludes routes removed from the latest successful deployment', async () => {
  const f = await fixture();
  try {
    const old = event(f);
    const next = saveContent(f.db, {
      title: 'replacement',
      body: 'public',
      path: '/replacement',
    });
    const r = queueRelease(f.db, [{ id: next.id, revision: 1 }], ['test']);
    const row = f.db
      .prepare('SELECT bundle FROM releases WHERE id=?')
      .get(r.releaseId) as any;
    const bundle = JSON.parse(row.bundle);
    bundle.contents = bundle.contents.filter((c: any) => c.id !== f.p.id);
    f.db
      .prepare('UPDATE releases SET bundle=? WHERE id=?')
      .run(JSON.stringify(bundle), r.releaseId);
    f.db
      .prepare(
        "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,2,'succeeded')",
      )
      .run(randomUUID(), r.releaseId, 'test');
    assert.throws(
      () => collectAnalytics(f.db, batch(f, [old])),
      (e: any) => e.code === 'ANALYTICS_PATH',
    );
    assert.equal(
      collectAnalytics(
        f.db,
        batch(f, [event(f, { pagePath: '/replacement', contentId: next.id })]),
      ).accepted,
      1,
    );
    assert.throws(
      () =>
        collectAnalytics(
          f.db,
          batch(f, [event(f, { pagePath: '/moments', contentId: undefined })]),
        ),
      (e: any) => e.code === 'ANALYTICS_PATH',
    );
  } finally {
    await f.close();
  }
});

test('backup preserves accepted conversion cohorts without subscriber identifiers or pending token linkage', async () => {
  const f = await fixture();
  try {
    const subscriber = randomUUID();
    recordSubscriptionAccepted(f.db, subscriber, randomUUID(), {
      siteId: f.config.siteId,
      epoch: f.config.epoch,
      pagePath: '/article',
      contentId: f.p.id,
    });
    recordSubscriptionConfirmed(f.db, subscriber);
    collectAnalytics(f.db, batch(f, [event(f)]));
    aggregateAnalytics(f.db);
    prepareAnalyticsBackup(f.db);
    const result = queryAnalytics(
      f.db,
      resolveActor(f.db, 'owner'),
      'conversions',
      {},
    ) as any;
    assert.equal(result.accepted, 1);
    assert.equal(result.confirmedForCohort, 1);
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM analytics_conversion_receipts')
          .get() as any
      ).n,
      0,
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM analytics_daily_visitors')
          .get() as any
      ).n,
      0,
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT count FROM analytics_audience_history WHERE kind=?')
          .get('visitor') as any
      ).count,
      1,
    );
  } finally {
    await f.close();
  }
});

function adminRequest(f: Awaited<ReturnType<typeof fixture>>) {
  const session = newSession(f.db, 'owner');
  const app = createApp(f.db);
  return (method: string, body?: unknown) =>
    app.request('/api/admin/analytics/settings', {
      method,
      headers: {
        cookie: `sedge_session=${session.token}`,
        'x-csrf-token': session.csrfToken,
        'Content-Type': 'application/json',
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
}

test('public route allowlist covers category ancestors, metadata-only categories and collection pagination', async () => {
  const f = await fixture();
  try {
    const bundle = JSON.parse(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(f.r.releaseId) as any
      ).bundle,
    );
    bundle.settings.pageSize = 5;
    bundle.settings.categoryDefinitions = [
      { name: '父分类' },
      { name: '子分类', parent: '父分类' },
      { name: '空分类' },
    ];
    bundle.contents[0].categories = ['子分类'];
    const containerId = randomUUID();
    bundle.contents.push({
      ...ContentInputSchema.parse({
        kind: 'page',
        title: '近况',
        path: '/updates',
        body: '',
        features: { template: 'moments' },
      }),
      id: containerId,
      revision: 1,
    });
    for (let i = 0; i < 6; i++)
      bundle.contents.push({
        ...ContentInputSchema.parse({
          kind: 'moment',
          title: `片段${i}`,
          path: `/notes/${i}`,
          body: '测试片段',
        }),
        id: randomUUID(),
        revision: 1,
      });
    bundle.extensions.plugins = [{ id: 'moments', version: '1.0.0' }];
    bundle.extensions.collections = { moments: { title: '近况', pageSize: 5 } };
    f.db
      .prepare('UPDATE releases SET bundle=? WHERE id=?')
      .run(JSON.stringify(bundle), f.r.releaseId);
    const routes = [
      [taxonomyPath('categories', '父分类'), undefined],
      [taxonomyPath('categories', '子分类'), undefined],
      [taxonomyPath('categories', '空分类'), undefined],
      ['/moments', undefined],
      ['/moments/page/2', undefined],
      ['/updates', containerId],
      ['/updates/page/2', containerId],
    ] as const;
    for (const [pagePath, contentId] of routes)
      assert.equal(
        collectAnalytics(f.db, batch(f, [event(f, { pagePath, contentId })]))
          .accepted,
        1,
        pagePath,
      );
    for (const pagePath of [
      '/moments/page/3',
      '/updates/page/3',
      taxonomyPath('categories', '未公开分类'),
      '/photos',
    ])
      assert.throws(
        () =>
          collectAnalytics(
            f.db,
            batch(f, [event(f, { pagePath, contentId: undefined })]),
          ),
        (e: any) => e.code === 'ANALYTICS_PATH',
        pagePath,
      );
    assert.throws(
      () =>
        collectAnalytics(
          f.db,
          batch(f, [
            event(f, { pagePath: '/updates/page/2', contentId: f.p.id }),
          ]),
        ),
      (e: any) => e.code === 'ANALYTICS_PATH',
    );
  } finally {
    await f.close();
  }
});

test('public HTTP collection rejects missing or foreign Origin, over 8 KiB and excess request rate', async () => {
  const f = await fixture();
  try {
    const app = createApp(f.db),
      origin = f.config.allowedOrigins[0];
    const request = (body: string, source?: string) =>
      app.request('/api/analytics/events', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          ...(source ? { origin: source } : {}),
        },
        body,
      });
    for (const source of [undefined, 'https://foreign.example'])
      assert.equal(
        (await request(JSON.stringify(batch(f, [event(f)])), source)).status,
        403,
      );
    assert.equal((await request(' '.repeat(8193), origin)).status, 413);
    const valid = JSON.stringify(batch(f, [event(f)]));
    const exact = valid + ' '.repeat(8192 - Buffer.byteLength(valid));
    assert.equal((await request(exact, origin)).status, 202);
    let limited = false;
    for (let i = 0; i < 61; i++) {
      const response = await request(valid, origin);
      if (response.status === 429) {
        assert.equal(
          ((await response.json()) as any).error.code,
          'ANALYTICS_RATE',
        );
        limited = true;
        break;
      }
      assert.equal(response.status, 202);
    }
    assert.ok(limited);
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM analytics_events').get() as any).n,
      1,
    );
  } finally {
    await f.close();
  }
});

test('clearing search terms preserves timing buckets and cannot resurrect words from unaggregated rows', async () => {
  const f = await fixture();
  try {
    const search = () =>
      event(f, {
        eventType: 'search',
        pagePath: '/search',
        contentId: undefined,
        properties: {
          term: '可识别搜索词',
          duration: 'medium',
          resultCount: 2,
        },
      });
    collectAnalytics(f.db, batch(f, Array.from({ length: 5 }, search)));
    aggregateAnalytics(f.db);
    collectAnalytics(f.db, batch(f, [search()]));
    const response = await adminRequest(f)('DELETE');
    assert.equal(response.status, 200);
    aggregateAnalytics(f.db);
    const result = queryAnalytics(
      f.db,
      resolveActor(f.db, 'owner'),
      'search',
      {},
    ) as any;
    assert.deepEqual(result.terms, [{ term: '其他', count: 6 }]);
    assert.deepEqual(result.buckets, [
      { duration: 'medium', resultsBucket: 'few', count: 6 },
    ]);
    assert.doesNotMatch(
      JSON.stringify(
        f.db.prepare('SELECT properties FROM analytics_events').all(),
      ),
      /可识别搜索词/,
    );
    aggregateAnalytics(f.db);
    assert.deepEqual(
      (queryAnalytics(f.db, resolveActor(f.db, 'owner'), 'search', {}) as any)
        .buckets,
      result.buckets,
    );
  } finally {
    await f.close();
  }
});

test('full daily budget still acknowledges committed event retries and rejects only new events', async () => {
  const f = await fixture();
  try {
    const e = event(f);
    collectAnalytics(f.db, batch(f, [e]));
    f.db.prepare('UPDATE analytics_collection_days SET accepted=1000').run();
    assert.equal(collectAnalytics(f.db, batch(f, [e, e])).accepted, 0);
    assert.throws(
      () => collectAnalytics(f.db, batch(f, [e, event(f)])),
      (e: any) => e.code === 'ANALYTICS_BUDGET',
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM analytics_events').get() as any).n,
      1,
    );
  } finally {
    await f.close();
  }
});

test('backup aggregates pending events before scrubbing keys and daily audience deduplicates across source and page', async () => {
  const f = await fixture();
  try {
    const sessionId = randomUUID(),
      visitorToken = randomUUID();
    collectAnalytics(
      f.db,
      batch(f, [
        event(f, { sessionId, visitorToken }),
        event(f, { sessionId, visitorToken, referrerHost: 'other.example' }),
        event(f, {
          pagePath: '/',
          contentId: undefined,
          sessionId,
          visitorToken,
        }),
        event(f),
      ]),
    );
    aggregateAnalytics(f.db, 1);
    const file = join(f.dir, 'scrubbed.sqlite');
    await f.db.backup(file);
    const copy = new Database(file);
    try {
      prepareAnalyticsBackup(copy);
      const result = queryAnalytics(
        copy,
        resolveActor(copy, 'owner'),
        'overview',
        {},
      ) as any;
      assert.equal(
        result.trend.find((x: any) => x.eventType === 'pageview').count,
        4,
      );
      assert.equal(
        result.dailyAudience.find((x: any) => x.kind === 'visitor').count,
        2,
      );
      assert.equal(
        result.dailyAudience.find((x: any) => x.kind === 'session').count,
        2,
      );
      const previousEpoch = publicAnalytics(copy)!.epoch;
      resetAnalyticsAfterRestore(copy);
      assert.notEqual(publicAnalytics(copy)!.epoch, previousEpoch);
      assert.equal(
        (copy.prepare('SELECT count(*) n FROM analytics_events').get() as any)
          .n,
        0,
      );
      assert.equal(
        (
          copy
            .prepare('SELECT count(*) n FROM analytics_daily_visitors')
            .get() as any
        ).n,
        0,
      );
      assert.deepEqual(
        (
          queryAnalytics(
            copy,
            resolveActor(copy, 'owner'),
            'overview',
            {},
          ) as any
        ).dailyAudience,
        result.dailyAudience,
      );
      assert.equal(
        (f.db.prepare('SELECT count(*) n FROM analytics_events').get() as any)
          .n,
        4,
      );
    } finally {
      copy.close();
    }
  } finally {
    await f.close();
  }
});

test('disabling visitor estimates removes live and historical visitor keys but keeps sessions and pageviews', async () => {
  const f = await fixture();
  try {
    collectAnalytics(f.db, batch(f, [event(f)]));
    aggregateAnalytics(f.db);
    f.db
      .prepare('INSERT INTO analytics_audience_history VALUES(?,?,?)')
      .run(new Date().toISOString().slice(0, 10), 'visitor', 3);
    const response = await adminRequest(f)('PUT', {
      enabled: true,
      estimateVisitors: false,
      recordSearchTerms: false,
      respectPrivacy: true,
      dailyBudget: 1000,
    });
    assert.equal(response.status, 200);
    const overview = queryAnalytics(
      f.db,
      resolveActor(f.db, 'owner'),
      'overview',
      {},
    ) as any;
    assert.ok(overview.dailyAudience.every((x: any) => x.kind !== 'visitor'));
    assert.equal(
      overview.dailyAudience.find((x: any) => x.kind === 'session').count,
      1,
    );
    assert.equal(
      (f.db.prepare('SELECT visitor_key FROM analytics_events').get() as any)
        .visitor_key,
      null,
    );
    assert.equal(overview.trend[0].count, 1);
  } finally {
    await f.close();
  }
});

test('backup compaction removes raw identifiers already deleted into SQLite free pages', async () => {
  const f = await fixture();
  try {
    f.db.pragma('secure_delete=OFF');
    const events = Array.from({ length: 30 }, () => event(f));
    for (let i = 0; i < events.length; i += 10)
      collectAnalytics(f.db, batch(f, events.slice(i, i + 10)));
    const removed = events[7],
      current = events.at(-1)!;
    const key = (
      f.db
        .prepare('SELECT visitor_key FROM analytics_events WHERE event_id=?')
        .get(current.eventId) as any
    ).visitor_key;
    f.db
      .prepare('DELETE FROM analytics_events WHERE event_id!=?')
      .run(current.eventId);
    const file = join(f.dir, 'private-backup.sqlite');
    await f.db.backup(file);
    assert.ok(
      (await readFile(file)).includes(Buffer.from(removed.eventId)),
      'fixture contains the deleted row bytes before compaction',
    );
    const copy = new Database(file);
    try {
      copy.pragma('journal_mode=DELETE');
      prepareAnalyticsBackup(copy);
    } finally {
      copy.close();
    }
    const bytes = await readFile(file);
    assert.ok(!bytes.includes(Buffer.from(removed.eventId)));
    assert.ok(!bytes.includes(Buffer.from(current.eventId)));
    assert.ok(!bytes.includes(Buffer.from(key)));
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM analytics_events').get() as any).n,
      1,
    );
  } finally {
    await f.close();
  }
});

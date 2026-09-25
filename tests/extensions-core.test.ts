import { recoverAccount } from '../tools/recover-account.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { openDb, now, type Db } from '../apps/server/src/db.ts';
import {
  saveContent,
  getContent,
  queueRelease,
  rollback,
  publicSubject,
} from '../apps/server/src/content.ts';
import {
  pluginState,
  updatePlugin,
  freezeExtensions,
  resetExtensionsAfterRestore,
} from '../apps/server/src/extensions.ts';
import {
  saveFeed,
  deleteFeed,
  parseFeed,
  feedOf,
} from '../apps/server/src/extension-feeds.ts';
import {
  queueFeedRefresh,
  runExtensionJob,
  queueSummary,
  extensionJobDetail,
  listExtensionJobs,
  subscribe,
  consumeSubscriptionToken,
  queuePublicationMail,
  retryExtensionJob,
  MailSendError,
  listSubscribers,
  type MailMessage,
} from '../apps/server/src/extension-jobs.ts';
import { createApp } from '../apps/server/src/app.ts';
import { newSession } from '../apps/server/src/auth.ts';
import { createBackup } from '../apps/server/src/backup.ts';
import {
  createFullBackup,
  restoreFullBackup,
} from '../apps/server/src/archive.ts';
import { getThemeState } from '../apps/server/src/themes.ts';
import {
  createThemePreview,
  getThemePreview,
  publishThemePreview,
} from '../apps/server/src/theme-previews.ts';
import { like } from '../apps/server/src/interactions.ts';
import type { PluginId } from '@sedge/contracts';
async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-extensions-'));
  const db = openDb(join(root, 'blog.sqlite'));
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'owner',
    'synthetic-test-only',
  );
  initAuthorization(db);
  return {
    db,
    root,
    close: async () => {
      if (db.open) db.close();
      await rm(root, { recursive: true, force: true });
    },
  };
}
function enable(db: Db, id: PluginId, settings: Record<string, unknown> = {}) {
  const p = pluginState(db, id);
  return updatePlugin(db, id, {
    baseRevision: p.revision,
    enabled: true,
    settings: { ...p.settings, ...settings },
  });
}
const post = (path = '/post') => ({
  kind: 'post',
  format: 'markdown',
  title: '文章',
  body: '文章内容',
  path,
});
const rss =
  '<rss version="2.0"><channel><title>朋友</title><item><guid>one</guid><title>更新</title><link>https://friend.example/post</link><description><![CDATA[<p>短摘要</p>]]></description><pubDate>Tue, 01 Sep 2026 00:00:00 GMT</pubDate></item><item><guid>one</guid><title>重复</title><link>https://friend.example/post</link></item></channel></rss>';
function credentials(t: any) {
  const keys = {
    SEDGE_AI_API_KEY: 'synthetic-key',
    SEDGE_SMTP_HOST: 'smtp.example.invalid',
    SEDGE_SMTP_PORT: '465',
    SEDGE_SMTP_SECURE: 'true',
  };
  const old = Object.fromEntries(
    Object.keys(keys).map((k) => [k, process.env[k]]),
  );
  Object.assign(process.env, keys);
  t.after(() => {
    for (const [k, v] of Object.entries(old))
      v === undefined ? delete process.env[k] : (process.env[k] = v);
  });
}

test('插件默认停用、配置修订与数据保留，扩展内容复用互动主体', async () => {
  const f = await fixture();
  try {
    assert.equal(pluginState(f.db, 'links').enabled, false);
    assert.throws(
      () =>
        saveContent(f.db, {
          ...post('/friend'),
          kind: 'link',
          features: { link: { url: 'https://friend.example' } },
        }),
      /启用/,
    );
    const p = enable(f.db, 'links');
    const c = saveContent(f.db, {
      ...post('/friend'),
      kind: 'link',
      features: { link: { url: 'https://friend.example' } },
    });
    const release = queueRelease(f.db, [{ id: c.id, revision: 1 }], []);
    like(f.db, c.id, 'synthetic-actor', {
      liked: true,
      sequence: 1,
      operationId: randomUUID(),
    });
    assert.equal(publicSubject(f.db, c.id).kind, 'link');
    updatePlugin(f.db, 'links', {
      baseRevision: p.revision,
      enabled: false,
      settings: p.settings,
    });
    assert.throws(() => publicSubject(f.db, c.id));
    assert.throws(
      () => saveContent(f.db, { ...c.content, baseRevision: 1 }, c.id),
      /启用/,
    );
    assert.throws(
      () => queueRelease(f.db, [{ id: c.id, revision: 1 }], []),
      /启用/,
    );
    const filtered = queueRelease(f.db, [], []);
    assert.equal(
      JSON.parse(
        (
          f.db
            .prepare('SELECT bundle FROM releases WHERE id=?')
            .get(filtered.releaseId) as any
        ).bundle,
      ).contents.length,
      0,
    );
    assert.equal(getContent(f.db, c.id).publishedRevision, 1);
    assert.equal(
      JSON.parse(
        (
          f.db
            .prepare('SELECT bundle FROM releases WHERE id=?')
            .get(release.releaseId) as any
        ).bundle,
      ).contents.length,
      1,
    );
    assert.throws(
      () =>
        updatePlugin(f.db, 'links', {
          baseRevision: p.revision,
          enabled: true,
          settings: p.settings,
        }),
      /改变/,
    );
    enable(f.db, 'links');
    assert.equal(publicSubject(f.db, c.id).kind, 'link');
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM plugin_revisions').get() as any).n,
      3,
    );
  } finally {
    await f.close();
  }
});

test('友链、瞬间和相册冻结选择修订，集合容器及分页冲突在排队前拒绝', async () => {
  const f = await fixture();
  try {
    enable(f.db, 'links');
    enable(f.db, 'moments');
    enable(f.db, 'photos');
    const link = saveContent(f.db, {
      ...post('/l'),
      kind: 'link',
      features: { link: { url: 'https://friend.example' } },
    });
    const moment = saveContent(f.db, { ...post('/m'), kind: 'moment' });
    const album = saveContent(f.db, {
      ...post('/a'),
      kind: 'album',
      features: { photos: [{ url: 'https://images.example/a.jpg' }] },
    });
    saveContent(
      f.db,
      { ...link.content, title: '私有修改', baseRevision: 1 },
      link.id,
    );
    const release = queueRelease(
      f.db,
      [link, moment, album].map((c) => ({ id: c.id, revision: 1 })),
      [],
    );
    const frozen = JSON.parse(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(release.releaseId) as any
      ).bundle,
    );
    assert.equal(
      frozen.contents.find((c: any) => c.id === link.id).title,
      '文章',
    );
    assert.deepEqual(
      frozen.extensions.plugins.map((p: any) => p.id),
      ['links', 'moments', 'photos'],
    );
    const conflict = saveContent(f.db, { ...post('/links'), kind: 'page' });
    assert.throws(
      () => queueRelease(f.db, [{ id: conflict.id, revision: 1 }], []),
      /冲突/,
    );
    const container = saveContent(
      f.db,
      { ...conflict.content, features: { template: 'links' }, baseRevision: 1 },
      conflict.id,
    );
    assert.doesNotThrow(() =>
      queueRelease(f.db, [{ id: container.id, revision: 2 }], []),
    );
  } finally {
    await f.close();
  }
});

test('插件改变使私有预览过期并拒绝旧预览发布', async () => {
  const f = await fixture();
  const old = process.env.SEDGE_PREVIEW_ORIGIN;
  process.env.SEDGE_PREVIEW_ORIGIN = 'http://{id}.preview.localhost:4340';
  try {
    enable(f.db, 'moments');
    const state = getThemeState(f.db);
    const preview = createThemePreview(f.db, {
      packageDigest: state.selectedDigest,
      selectionRevision: state.selectionRevision,
      configRevision: state.themes.find(
        (t) => t.packageDigest === state.selectedDigest,
      )!.config.revision,
    });
    f.db
      .prepare(
        "UPDATE theme_previews SET state='ready',artifact_dir='/tmp/synthetic-preview' WHERE id=?",
      )
      .run(preview.id);
    const plugin = pluginState(f.db, 'moments');
    updatePlugin(f.db, 'moments', {
      baseRevision: plugin.revision,
      enabled: false,
      settings: plugin.settings,
    });
    assert.equal(getThemePreview(f.db, preview.id).state, 'expired');
    assert.throws(() => publishThemePreview(f.db, preview.id, []), /过期/);
  } finally {
    old === undefined
      ? delete process.env.SEDGE_PREVIEW_ORIGIN
      : (process.env.SEDGE_PREVIEW_ORIGIN = old);
    await f.close();
  }
});

test('RSS任务持久抓取、去重、下次调度与发布快照隔离', async () => {
  const f = await fixture();
  try {
    enable(f.db, 'feeds');
    const source = saveFeed(f.db, {
      title: '朋友',
      url: 'https://friend.example/rss',
      enabled: true,
    });
    const job = queueFeedRefresh(f.db, source.id);
    assert.equal(queueFeedRefresh(f.db, source.id).jobId, job.jobId);
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => ({ status: 200, url, body: rss, headers: {} }),
      },
    });
    assert.equal(extensionJobDetail(f.db, job.jobId).state, 'succeeded');
    assert.equal(feedOf(f.db, source.id).entryCount, 1);
    assert(feedOf(f.db, source.id).nextFetchAt! > now());
    const released = queueRelease(f.db, [], []);
    const frozen = JSON.parse(
      (
        f.db
          .prepare('SELECT bundle FROM releases WHERE id=?')
          .get(released.releaseId) as any
      ).bundle,
    );
    assert.equal(frozen.extensions.feeds[0].excerpt, '短摘要');
    queueFeedRefresh(f.db, source.id);
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => ({
          status: 200,
          url,
          body: rss.replace('更新', '再次更新'),
          headers: {},
        }),
      },
    });
    assert.equal(freezeExtensions(f.db).feeds.length, 1);
    assert.equal(frozen.extensions.feeds[0].title, '更新');
    const restored = rollback(f.db, released.releaseId, []);
    assert.equal(
      JSON.parse(
        (
          f.db
            .prepare('SELECT bundle FROM releases WHERE id=?')
            .get(restored.releaseId) as any
        ).bundle,
      ).extensions.feeds[0].title,
      '更新',
    );
    deleteFeed(f.db, source.id);
    assert.equal(freezeExtensions(f.db).feeds.length, 0);
  } finally {
    await f.close();
  }
});

test('过期扩展租约阻止旧worker提交抓取结果', async () => {
  const f = await fixture();
  try {
    enable(f.db, 'feeds');
    const source = saveFeed(f.db, {
      title: '朋友',
      url: 'https://friend.example/rss',
      enabled: true,
    });
    const job = queueFeedRefresh(f.db, source.id);
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => {
          f.db
            .prepare('UPDATE extension_jobs SET lease_until=0 WHERE id=?')
            .run(job.jobId);
          return { status: 200, url, body: rss, headers: {} };
        },
      },
    });
    assert.equal(feedOf(f.db, source.id).entryCount, 0);
    assert.equal(extensionJobDetail(f.db, job.jobId).state, 'running');
  } finally {
    await f.close();
  }
});

test('RSS XML实体拒绝，Atom仅保留链接与摘要，停用不提交在途抓取结果', async () => {
  const f = await fixture();
  try {
    enable(f.db, 'feeds');
    const source = saveFeed(f.db, {
      title: '朋友',
      url: 'https://friend.example/rss',
      enabled: true,
    });
    assert.throws(() =>
      parseFeed(
        '<!DOCTYPE a [<!ENTITY b SYSTEM "file:///etc/passwd">]><rss/>',
        source,
      ),
    );
    const entries = parseFeed(
      '<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>a</id><title>标题</title><link href="/a" rel="alternate"/><summary>摘要</summary><content>不复制正文</content></entry></feed>',
      source,
    );
    assert.equal(entries[0].url, 'https://friend.example/a');
    assert(!JSON.stringify(entries).includes('不复制正文'));
    const job = queueFeedRefresh(f.db, source.id);
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => {
          const p = pluginState(f.db, 'feeds');
          updatePlugin(f.db, 'feeds', {
            baseRevision: p.revision,
            enabled: false,
            settings: p.settings,
          });
          return { status: 200, url, body: rss, headers: {} };
        },
      },
    });
    assert.equal(extensionJobDetail(f.db, job.jobId).state, 'failed');
    assert.equal(feedOf(f.db, source.id).entryCount, 0);
  } finally {
    await f.close();
  }
});

test('AI未配置不排队，冻结修订生成新草稿且不发布；编辑冲突保留结果', async (t) => {
  credentials(t);
  const f = await fixture();
  try {
    const c = saveContent(f.db, post());
    enable(f.db, 'ai');
    assert.throws(
      () => queueSummary(f.db, c.id, 1, resolveActor(f.db, 'owner')),
      /配置/,
    );
    enable(f.db, 'ai', {
      endpoint: 'https://ai.example/chat/completions',
      model: 'test',
    });
    const job = queueSummary(f.db, c.id, 1, resolveActor(f.db, 'owner'));
    assert.equal(
      queueSummary(f.db, c.id, 1, resolveActor(f.db, 'owner')).jobId,
      job.jobId,
    );
    let sent = '';
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url, options) => {
          sent = options!.body!;
          return {
            status: 200,
            url,
            body: JSON.stringify({
              choices: [{ message: { content: '生成摘要' } }],
            }),
            headers: {},
          };
        },
      },
    });
    assert(sent.includes('文章内容'));
    assert.equal(getContent(f.db, c.id).revision, 2);
    assert.equal(getContent(f.db, c.id).publishedRevision, null);
    assert.equal(getContent(f.db, c.id).content.features?.summary, '生成摘要');
    const next = queueSummary(f.db, c.id, 2, resolveActor(f.db, 'owner'));
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => {
          saveContent(
            f.db,
            {
              ...getContent(f.db, c.id).content,
              title: '编辑期间新标题',
              baseRevision: 2,
            },
            c.id,
          );
          return {
            status: 200,
            url,
            body: JSON.stringify({
              choices: [{ message: { content: '另一个摘要' } }],
            }),
            headers: {},
          };
        },
      },
    });
    assert.equal(getContent(f.db, c.id).revision, 3);
    assert.equal(getContent(f.db, c.id).content.title, '编辑期间新标题');
    assert.equal(extensionJobDetail(f.db, next.jobId).state, 'failed');
    assert.equal(
      extensionJobDetail(f.db, next.jobId).result.summary,
      '另一个摘要',
    );
    assert(!JSON.stringify(listExtensionJobs(f.db)).includes('synthetic-key'));
  } finally {
    await f.close();
  }
});

async function setupSubscriber(db: Db, messages: MailMessage[]) {
  enable(db, 'mail', { from: 'blog@example.invalid' });
  subscribe(db, {
    email: 'reader@example.invalid',
    operationId: randomUUID(),
    honeypot: '',
  });
  await runExtensionJob(db, {
    hooks: {
      sendMail: async (message) => {
        messages.push(message);
      },
    },
  });
  const token = new URL(
    messages[0].text.match(/https?:\/\/\S+/)![0],
  ).searchParams.get('token')!;
  return token;
}
test('SMTP双确认、同操作不重复、GET不确认、订阅地址脱敏且不进入公开包', async (t) => {
  credentials(t);
  const f = await fixture();
  try {
    const messages: MailMessage[] = [];
    const token = await setupSubscriber(f.db, messages);
    assert.equal(messages.length, 1);
    assert.equal(listSubscribers(f.db)[0].state, 'pending');
    const app = createApp(f.db);
    const res = await app.request(
      'http://localhost/api/public/subscriptions/confirm?token=' + token,
    );
    assert.equal(res.status, 200);
    assert.equal(listSubscribers(f.db)[0].state, 'pending');
    consumeSubscriptionToken(f.db, token, 'confirm');
    assert.equal(listSubscribers(f.db)[0].state, 'confirmed');
    assert.throws(
      () => consumeSubscriptionToken(f.db, token, 'confirm'),
      /过期/,
    );
    assert.equal(listSubscribers(f.db)[0].maskedEmail, 'r***@example.invalid');
    assert(!JSON.stringify(freezeExtensions(f.db)).includes('reader'));
    assert(!JSON.stringify(listExtensionJobs(f.db)).includes(token));
  } finally {
    await f.close();
  }
});

test('邮件只在公开部署完成后通知已确认订阅，新文章只通知一次；退订阻止发送', async (t) => {
  credentials(t);
  const f = await fixture();
  try {
    const messages: MailMessage[] = [];
    const token = await setupSubscriber(f.db, messages);
    consumeSubscriptionToken(f.db, token, 'confirm');
    const c = saveContent(f.db, post());
    const release = queueRelease(
      f.db,
      [{ id: c.id, revision: 1 }],
      ['synthetic'],
    );
    queuePublicationMail(f.db);
    assert.equal(listExtensionJobs(f.db).length, 1);
    f.db
      .prepare(
        "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'succeeded')",
      )
      .run(randomUUID(), release.releaseId, 'synthetic', release.generation);
    queuePublicationMail(f.db);
    queuePublicationMail(f.db);
    assert.equal(
      listExtensionJobs(f.db).filter((j) => j.kind === 'mail.notify').length,
      1,
    );
    await runExtensionJob(f.db, {
      hooks: {
        sendMail: async (message) => {
          messages.push(message);
        },
      },
    });
    assert.equal(messages.length, 2);
    assert(messages[1].text.includes('/post'));
    const unsubscribe = new URL(
      messages[1].text.match(/https?:\/\/\S+token=\S+/)![0],
    ).searchParams.get('token')!;
    consumeSubscriptionToken(f.db, unsubscribe, 'unsubscribe');
    assert.equal(listSubscribers(f.db)[0].state, 'unsubscribed');
    const r2 = queueRelease(f.db, [], ['synthetic']);
    f.db
      .prepare(
        "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'succeeded')",
      )
      .run(randomUUID(), r2.releaseId, 'synthetic', r2.generation);
    queuePublicationMail(f.db);
    assert.equal(
      listExtensionJobs(f.db).filter((j) => j.kind === 'mail.notify').length,
      1,
    );
  } finally {
    await f.close();
  }
});

test('SMTP未知结果禁止重发，租约中断也记unknown，恢复撤销令牌且不重放旧邮件', async (t) => {
  credentials(t);
  const f = await fixture();
  try {
    enable(f.db, 'mail', { from: 'blog@example.invalid' });
    const operationId = randomUUID();
    subscribe(f.db, { email: 'reader@example.invalid', operationId });
    subscribe(f.db, { email: 'reader@example.invalid', operationId });
    assert.equal(listExtensionJobs(f.db).length, 1);
    let count = 0;
    await runExtensionJob(f.db, {
      hooks: {
        sendMail: async () => {
          count++;
          throw new MailSendError(true);
        },
      },
    });
    const job = listExtensionJobs(f.db)[0];
    assert.equal(job.state, 'unknown');
    assert.throws(() => retryExtensionJob(f.db, job.id), /不能重复/);
    await runExtensionJob(f.db, {
      hooks: {
        sendMail: async () => {
          count++;
        },
      },
    });
    assert.equal(count, 1);
    f.db
      .prepare(
        "UPDATE extension_jobs SET state='running',lease_owner='dead',lease_until=0 WHERE id=?",
      )
      .run(job.id);
    await runExtensionJob(f.db, {
      hooks: {
        sendMail: async () => {
          count++;
        },
      },
    });
    assert.equal(listExtensionJobs(f.db)[0].state, 'unknown');
    f.db
      .prepare("UPDATE extension_jobs SET state='queued' WHERE id=?")
      .run(job.id);
    resetExtensionsAfterRestore(f.db);
    assert.equal(listExtensionJobs(f.db)[0].state, 'unknown');
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM subscription_tokens').get() as any)
        .n,
      0,
    );
  } finally {
    await f.close();
  }
});

test('扩展表进入一致完整备份恢复；恢复后令牌失效且新数据库独立', async (t) => {
  credentials(t);
  const f = await fixture();
  try {
    enable(f.db, 'feeds');
    const source = saveFeed(f.db, {
      title: '朋友',
      url: 'https://friend.example/rss',
      enabled: true,
    });
    await runExtensionJob(f.db, {
      hooks: {
        request: async (url) => ({ status: 200, url, body: rss, headers: {} }),
      },
    });
    enable(f.db, 'mail', { from: 'blog@example.invalid' });
    subscribe(f.db, {
      email: 'reader@example.invalid',
      operationId: randomUUID(),
    });
    const backup = await createFullBackup(f.db, f.root);
    const record = f.db
      .prepare('SELECT path FROM backups WHERE id=?')
      .get(backup.id) as any;
    const restored = await restoreFullBackup(
      record.path,
      join(f.root, 'restored'),
    );
    const db = openDb(join(f.root, 'restored', 'blog.sqlite'));
    try {
      assert.equal(feedOf(db, source.id).entryCount, 1);
      assert.equal(listSubscribers(db).length, 1);
      assert.equal(
        listExtensionJobs(db).find((j) => j.pluginId === 'mail')!.state,
        'unknown',
      );
      assert.equal(
        (db.prepare('SELECT count(*) n FROM subscription_tokens').get() as any)
          .n,
        0,
      );
      assert(
        (
          f.db
            .prepare('SELECT count(*) n FROM subscription_tokens')
            .get() as any
        ).n > 0,
      );
    } finally {
      db.close();
    }
  } finally {
    await f.close();
  }
});

test('扩展API鉴权、CSRF、kind筛选与jobs详情不泄露邮件payload', async () => {
  const f = await fixture();
  try {
    const app = createApp(f.db);
    assert.equal(
      (await app.request('http://localhost/api/admin/plugins')).status,
      401,
    );
    f.db
      .prepare('INSERT OR IGNORE INTO admins VALUES(?,?)')
      .run('synthetic', 'synthetic-session-only');
    const session = newSession(f.db, 'synthetic');
    const headers = {
      cookie: `sedge_session=${session.token}`,
      'content-type': 'application/json',
      'x-csrf-token': session.csrfToken,
    };
    const plugin = pluginState(f.db, 'moments');
    const request = {
      baseRevision: plugin.revision,
      enabled: true,
      settings: plugin.settings,
    };
    assert.equal(
      (
        await app.request('http://localhost/api/admin/plugins/moments', {
          method: 'PUT',
          headers: {
            cookie: headers.cookie,
            'content-type': 'application/json',
          },
          body: JSON.stringify(request),
        })
      ).status,
      403,
    );
    assert.equal(
      (
        await app.request('http://localhost/api/admin/plugins/moments', {
          method: 'PUT',
          headers,
          body: JSON.stringify(request),
        })
      ).status,
      200,
    );
    saveContent(f.db, post());
    saveContent(f.db, { ...post('/moment'), kind: 'moment' });
    const res = await app.request(
      'http://localhost/api/admin/contents?kind=moment',
      { headers },
    );
    assert.equal(((await res.json()) as any).data.length, 1);
  } finally {
    await f.close();
  }
});

test('持久RSS跨数据库重开恢复租约；缺日期条目排序稳定且无链接条目被跳过', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-feed-restart-'));
  let db = openDb(join(root, 'blog.sqlite'));
  try {
    enable(db, 'feeds');
    const source = saveFeed(db, {
      title: '朋友',
      url: 'https://friend.example/rss',
      enabled: true,
    });
    const job = queueFeedRefresh(db, source.id);
    db.prepare(
      "UPDATE extension_jobs SET state='running',attempts=1,lease_owner='dead',lease_until=0 WHERE id=?",
    ).run(job.jobId);
    db.close();
    db = openDb(join(root, 'blog.sqlite'));
    const body =
      '<rss><channel><item><guid>a</guid><title>A &amp; B</title><link>https://friend.example/a</link></item><item><guid>b</guid><title>没有链接</title></item></channel></rss>';
    const hooks = {
      request: async (url: string) => ({ status: 200, url, body, headers: {} }),
    };
    await runExtensionJob(db, { hooks });
    assert.equal(extensionJobDetail(db, job.jobId).state, 'succeeded');
    assert.equal(extensionJobDetail(db, job.jobId).attempts, 2);
    assert.equal(feedOf(db, source.id).entryCount, 1);
    const first = freezeExtensions(db).feeds[0];
    assert.equal(first.title, 'A & B');
    db.prepare(
      "UPDATE feed_entries SET published_at='2026-01-01T00:00:00.000Z' WHERE source_id=?",
    ).run(source.id);
    queueFeedRefresh(db, source.id);
    await runExtensionJob(db, { hooks });
    assert.equal(
      freezeExtensions(db).feeds[0].publishedAt,
      '2026-01-01T00:00:00.000Z',
    );
  } finally {
    if (db.open) db.close();
    await rm(root, { recursive: true, force: true });
  }
});

test('插件升级保留配置和历史；较新数据库不被旧核心降级', async () => {
  const f = await fixture();
  try {
    enable(f.db, 'music', {
      title: '音乐',
      tracks: [
        {
          title: '一首歌',
          artist: '歌手',
          url: 'https://audio.example/a.mp3',
          cover: '',
        },
      ],
    });
    f.db.prepare("UPDATE plugins SET version='0.9.0' WHERE id='music'").run();
    const upgraded = pluginState(f.db, 'music');
    assert.equal(upgraded.version, '1.0.0');
    assert.equal(upgraded.revision, 3);
    assert.equal(upgraded.settings.tracks[0].title, '一首歌');
    assert.equal(
      (
        f.db
          .prepare(
            "SELECT version FROM plugin_revisions WHERE plugin_id='music' AND revision=2",
          )
          .get() as any
      ).version,
      '0.9.0',
    );
    f.db.prepare("UPDATE plugins SET version='2.0.0' WHERE id='music'").run();
    assert.throws(() => pluginState(f.db, 'music'), /版本较新/);
    assert.equal(
      (
        f.db
          .prepare("SELECT version FROM plugins WHERE id='music'")
          .get() as any
      ).version,
      '2.0.0',
    );
  } finally {
    await f.close();
  }
});

test('真实本地TLS SMTP协议完成确认邮件提交；仅使用合成邮箱与隔离子进程配置', async () => {
  const { execFileSync, execFile } = await import('node:child_process');
  const { promisify } = await import('node:util');
  const { createServer } = await import('node:tls');
  const { readFile } = await import('node:fs/promises');
  const { once } = await import('node:events');
  const { pathToFileURL } = await import('node:url');
  const { resolve } = await import('node:path');
  const root = await mkdtemp(join(tmpdir(), 'sedge-smtp-protocol-'));
  const cert = join(root, 'cert.pem'),
    key = join(root, 'key.pem');
  let server: ReturnType<typeof createServer> | undefined;
  const sockets = new Set<any>();
  try {
    execFileSync(
      'openssl',
      [
        'req',
        '-x509',
        '-newkey',
        'rsa:2048',
        '-sha256',
        '-nodes',
        '-keyout',
        key,
        '-out',
        cert,
        '-days',
        '1',
        '-subj',
        '/CN=localhost',
        '-addext',
        'subjectAltName=DNS:localhost,IP:127.0.0.1',
      ],
      { stdio: 'ignore' },
    );
    const messages: string[] = [];
    server = createServer(
      { key: await readFile(key), cert: await readFile(cert) },
      (socket) => {
        sockets.add(socket);
        socket.on('close', () => sockets.delete(socket));
        socket.on('error', () => {});
        socket.write('220 localhost ESMTP synthetic test\r\n');
        let buffer = '',
          dataMode = false,
          content = '';
        socket.on('data', (chunk) => {
          buffer += chunk.toString();
          let index: number;
          while ((index = buffer.indexOf('\r\n')) >= 0) {
            const line = buffer.slice(0, index);
            buffer = buffer.slice(index + 2);
            if (dataMode) {
              if (line === '.') {
                messages.push(content);
                dataMode = false;
                content = '';
                socket.write('250 2.0.0 accepted\r\n');
              } else content += line + '\r\n';
            } else if (/^EHLO|^HELO/.test(line))
              socket.write('250-localhost\r\n250 SIZE 1048576\r\n');
            else if (/^MAIL FROM:|^RCPT TO:/.test(line))
              socket.write('250 2.1.0 ok\r\n');
            else if (line === 'DATA') {
              dataMode = true;
              socket.write('354 end with dot\r\n');
            } else if (line === 'QUIT') {
              socket.end('221 bye\r\n');
            } else socket.write('250 ok\r\n');
          }
        });
      },
    );
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const port = (server.address() as any).port;
    const moduleUrl = (file: string) => pathToFileURL(resolve(file)).href;
    const code = `import {openDb} from ${JSON.stringify(moduleUrl('apps/server/src/db.ts'))};import {pluginState,updatePlugin} from ${JSON.stringify(moduleUrl('apps/server/src/extensions.ts'))};import {subscribe,runExtensionJob,listExtensionJobs} from ${JSON.stringify(moduleUrl('apps/server/src/extension-jobs.ts'))};const db=openDb(${JSON.stringify(join(root, 'smtp.sqlite'))});const p=pluginState(db,'mail');updatePlugin(db,'mail',{baseRevision:p.revision,enabled:true,settings:{...p.settings,from:'blog@example.invalid'}});subscribe(db,{email:'reader@example.invalid',operationId:'12345678-1234-4234-9234-123456789012'});await runExtensionJob(db);console.log(JSON.stringify(listExtensionJobs(db).map(j=>({state:j.state,kind:j.kind}))));db.close();`;
    const result = await promisify(execFile)(
      process.execPath,
      ['--import', 'tsx', '--input-type=module', '--eval', code],
      {
        cwd: process.cwd(),
        timeout: 20000,
        env: {
          ...process.env,
          NODE_EXTRA_CA_CERTS: cert,
          SEDGE_SMTP_HOST: '127.0.0.1',
          SEDGE_SMTP_PORT: String(port),
          SEDGE_SMTP_SECURE: 'true',
          SEDGE_SMTP_USER: '',
          SEDGE_SMTP_PASSWORD: '',
        },
      },
    );
    assert.deepEqual(JSON.parse(result.stdout.trim()), [
      { state: 'succeeded', kind: 'mail.confirm' },
    ]);
    assert.equal(messages.length, 1);
    assert(messages[0].includes('To: reader@example.invalid'));
    assert(messages[0].includes('From: blog@example.invalid'));
    assert(messages[0].includes('Message-ID: <'));
  } finally {
    for (const socket of sockets) socket.destroy();
    if (server) {
      server.close();
      await once(server, 'close');
    }
    await rm(root, { recursive: true, force: true });
  }
});

test('构建运行时升级在排队前给恢复路径，新预览不受旧发布运行时阻塞', async () => {
  const f = await fixture();
  const previous = process.env.SEDGE_PREVIEW_ORIGIN;
  process.env.SEDGE_PREVIEW_ORIGIN = 'http://{id}.localhost:4340';
  try {
    const state = getThemeState(f.db);
    const saved = JSON.parse(
      (
        f.db
          .prepare('SELECT published_snapshot FROM theme_state WHERE id=1')
          .get() as any
      ).published_snapshot,
    );
    const before = JSON.stringify(saved);
    f.db
      .prepare('UPDATE theme_state SET published_snapshot=? WHERE id=1')
      .run(JSON.stringify({ ...saved, runtimeDigest: '0'.repeat(64) }));
    const c = saveContent(f.db, post());
    assert.throws(
      () => queueRelease(f.db, [{ id: c.id, revision: 1 }], []),
      (error: any) => error.code === 'THEME_RUNTIME_UPGRADE_REQUIRED',
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM jobs').get() as any).n,
      0,
    );
    assert.equal(getContent(f.db, c.id).publishedRevision, null);
    const selected = state.themes.find(
      (t) => t.packageDigest === state.selectedDigest,
    )!;
    const preview = createThemePreview(f.db, {
      packageDigest: selected.packageDigest,
      configRevision: selected.config.revision,
      selectionRevision: state.selectionRevision,
      selections: [{ id: c.id, revision: 1 }],
    });
    assert.equal(preview.state, 'queued');
    assert.notEqual(preview.theme.runtimeDigest, '0'.repeat(64));
    assert.equal(
      JSON.parse(
        (
          f.db
            .prepare('SELECT published_snapshot FROM theme_state WHERE id=1')
            .get() as any
        ).published_snapshot,
      ).runtimeDigest,
      '0'.repeat(64),
    );
  } finally {
    previous === undefined
      ? delete process.env.SEDGE_PREVIEW_ORIGIN
      : (process.env.SEDGE_PREVIEW_ORIGIN = previous);
    await f.close();
  }
});

test('旧主题未声明集合能力时阻止集合发布，安装新版主题保留原发布配置', async () => {
  const f = await fixture();
  const { cp, readFile, writeFile } = await import('node:fs/promises');
  const { packTheme } = await import('@sedge/theme-tools');
  const { installTheme, freezeTheme } =
    await import('../apps/server/src/themes.ts');
  try {
    getThemeState(f.db);
    const original = (
      f.db
        .prepare('SELECT published_snapshot FROM theme_state WHERE id=1')
        .get() as any
    ).published_snapshot;
    const source = join(f.root, 'legacy-theme');
    await cp('themes/paper', source, { recursive: true });
    const manifest = JSON.parse(
      await readFile(join(source, 'theme.json'), 'utf8'),
    );
    delete manifest.capabilities;
    manifest.id = 'synthetic.legacy';
    manifest.version = '1.0.0';
    await writeFile(join(source, 'theme.json'), JSON.stringify(manifest));
    const theme = await installTheme(
      f.db,
      await packTheme(source),
      'synthetic-test',
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT published_snapshot FROM theme_state WHERE id=1')
          .get() as any
      ).published_snapshot,
      original,
    );
    f.db
      .prepare('UPDATE theme_state SET published_snapshot=? WHERE id=1')
      .run(JSON.stringify(freezeTheme(f.db, theme.packageDigest)));
    enable(f.db, 'photos');
    const album = saveContent(f.db, {
      ...post('/album'),
      kind: 'album',
      features: { photos: [{ url: 'https://images.example/a.jpg' }] },
    });
    assert.throws(
      () => queueRelease(f.db, [{ id: album.id, revision: 1 }], []),
      (error: any) => error.code === 'THEME_CAPABILITY_REQUIRED',
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM jobs').get() as any).n,
      0,
    );
  } finally {
    await f.close();
  }
});

test('恢复点早于通知排队也不会补发原库已发送的旧文章', async (t) => {
  credentials(t);
  const f = await fixture();
  let restored: Db | undefined;
  try {
    const messages: MailMessage[] = [];
    consumeSubscriptionToken(
      f.db,
      await setupSubscriber(f.db, messages),
      'confirm',
    );
    const c = saveContent(f.db, post('/before-restore'));
    const release = queueRelease(
      f.db,
      [{ id: c.id, revision: 1 }],
      ['synthetic'],
    );
    f.db
      .prepare(
        "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'succeeded')",
      )
      .run(randomUUID(), release.releaseId, 'synthetic', release.generation);
    const backup = await createFullBackup(f.db, f.root);
    const path = (
      f.db.prepare('SELECT path FROM backups WHERE id=?').get(backup.id) as any
    ).path;
    assert.equal(
      listExtensionJobs(f.db).filter((j) => j.kind === 'mail.notify').length,
      0,
    );
    await runExtensionJob(f.db, {
      hooks: {
        sendMail: async (m) => {
          messages.push(m);
        },
      },
    });
    assert.equal(messages.length, 2);
    const destination = join(f.root, 'restored-baseline');
    await restoreFullBackup(path, destination);
    restored = openDb(join(destination, 'blog.sqlite'));
    await runExtensionJob(restored, {
      hooks: {
        sendMail: async (m) => {
          messages.push(m);
        },
      },
    });
    assert.equal(messages.length, 2);
    assert.equal(
      listExtensionJobs(restored).filter((j) => j.kind === 'mail.notify')
        .length,
      0,
    );
    // Exercise the offline owner confirmation before accepting new background work.
    recoverAccount(restored, 'owner', [], true);
    const later = saveContent(restored, post('/after-restore'));
    const next = queueRelease(
      restored,
      [{ id: later.id, revision: 1 }],
      ['synthetic'],
    );
    restored
      .prepare(
        "INSERT INTO deployments(id,release_id,target,generation,state) VALUES(?,?,?,?,'succeeded')",
      )
      .run(randomUUID(), next.releaseId, 'synthetic', next.generation);
    await runExtensionJob(restored, {
      hooks: {
        sendMail: async (m) => {
          messages.push(m);
        },
      },
    });
    assert.equal(messages.length, 3);
    assert(messages[2].text.includes('/after-restore'));
    assert(!messages[2].text.includes('/before-restore'));
  } finally {
    if (restored?.open) restored.close();
    await f.close();
  }
});

test('插件注册版本升级无需先读插件列表，直接预览查询及发布也会失效', async () => {
  const f = await fixture();
  const { pluginRegistry } = await import('../apps/server/src/extensions.ts');
  const previousVersion = pluginRegistry.links.version,
    previousOrigin = process.env.SEDGE_PREVIEW_ORIGIN;
  process.env.SEDGE_PREVIEW_ORIGIN = 'http://{id}.localhost:4340';
  try {
    enable(f.db, 'links');
    const state = getThemeState(f.db),
      theme = state.themes.find(
        (t) => t.packageDigest === state.selectedDigest,
      )!;
    const input = {
      packageDigest: theme.packageDigest,
      configRevision: theme.config.revision,
      selectionRevision: state.selectionRevision,
    };
    const preview = createThemePreview(f.db, input);
    f.db
      .prepare(
        "UPDATE theme_previews SET state='ready',artifact_dir='/tmp/synthetic' WHERE id=?",
      )
      .run(preview.id);
    pluginRegistry.links.version = '1.0.1';
    assert.equal(getThemePreview(f.db, preview.id).state, 'expired');
    assert.equal(
      (
        f.db
          .prepare("SELECT version FROM plugins WHERE id='links'")
          .get() as any
      ).version,
      '1.0.1',
    );
    const another = createThemePreview(f.db, input);
    f.db
      .prepare(
        "UPDATE theme_previews SET state='ready',artifact_dir='/tmp/synthetic' WHERE id=?",
      )
      .run(another.id);
    pluginRegistry.links.version = '1.0.2';
    assert.throws(
      () => publishThemePreview(f.db, another.id, []),
      (error: any) => error.code === 'THEME_PREVIEW_EXPIRED',
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM releases').get() as any).n,
      0,
    );
  } finally {
    pluginRegistry.links.version = previousVersion;
    previousOrigin === undefined
      ? delete process.env.SEDGE_PREVIEW_ORIGIN
      : (process.env.SEDGE_PREVIEW_ORIGIN = previousOrigin);
    await f.close();
  }
});

test('恢复撤销退订令牌后，已确认读者可主动申请新管理链接且同操作只发送一次', async (t) => {
  credentials(t);
  const f = await fixture();
  try {
    const messages: MailMessage[] = [];
    consumeSubscriptionToken(
      f.db,
      await setupSubscriber(f.db, messages),
      'confirm',
    );
    resetExtensionsAfterRestore(f.db);
    const request = {
      email: 'reader@example.invalid',
      operationId: randomUUID(),
    };
    const first = subscribe(f.db, request),
      second = subscribe(f.db, request);
    assert.deepEqual(first, second);
    assert.equal(
      listExtensionJobs(f.db).filter((j) => j.kind === 'mail.manage').length,
      1,
    );
    await runExtensionJob(f.db, {
      hooks: {
        sendMail: async (m) => {
          messages.push(m);
        },
      },
    });
    assert.equal(messages.length, 2);
    assert.equal(listSubscribers(f.db)[0].state, 'confirmed');
    const token = new URL(
      messages[1].text.match(/https?:\/\/\S+/)![0],
    ).searchParams.get('token')!;
    const app = createApp(f.db);
    assert.equal(
      (
        await app.request(
          'http://localhost/api/public/subscriptions/unsubscribe?token=' +
            token,
        )
      ).status,
      200,
    );
    assert.equal(listSubscribers(f.db)[0].state, 'confirmed');
    consumeSubscriptionToken(f.db, token, 'unsubscribe');
    assert.equal(listSubscribers(f.db)[0].state, 'unsubscribed');
    assert.throws(
      () => consumeSubscriptionToken(f.db, token, 'unsubscribe'),
      /已使用或过期/,
    );
    assert(!JSON.stringify(freezeExtensions(f.db)).includes(token));
  } finally {
    await f.close();
  }
});

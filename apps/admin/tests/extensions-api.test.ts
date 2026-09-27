import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { createApp } from '../../server/src/app.ts';
import { openDb } from '../../server/src/db.ts';
import { newSession } from '../../server/src/auth.ts';
import {
  ContentInputSchema,
  ContentFeaturesSchema,
  type AdminContent,
} from '../../../packages/contracts/src/index.ts';
import {
  PluginSettingsSchema,
  type PluginState,
  type PluginId,
  type FeedSource,
  type ExtensionJob,
} from '../../../packages/contracts/src/extensions.ts';
async function fixture() {
  const previousCwd = process.cwd();
  process.chdir(fileURLToPath(new URL('../../../', import.meta.url)));
  const directory = await mkdtemp(join(tmpdir(), 'sedge-admin-api-'));
  const previous = new Map<string, string | undefined>();
  for (const [name, value] of Object.entries({
    SEDGE_DATA_DIR: directory,
    SEDGE_AI_API_KEY: 'synthetic-admin-test-only',
    SEDGE_SMTP_HOST: 'smtp.example.invalid',
    SEDGE_SMTP_PORT: '465',
    SEDGE_SMTP_SECURE: 'true',
  })) {
    previous.set(name, process.env[name]);
    process.env[name] = value;
  }
  const db = openDb(join(directory, 'blog.sqlite'));
  db.prepare('INSERT INTO admins VALUES(?,?)').run('admin-contract-test','synthetic-session-only');
  const app = createApp(db), session = newSession(db, 'admin-contract-test');
  async function request<T>(
    path: string,
    method = 'GET',
    input?: unknown,
    status = 200,
  ): Promise<T> {
    const response = await app.request(`http://localhost${path}`, {
      method,
      headers: {
        cookie: `sedge_session=${session.token}`,
        'x-csrf-token': session.csrfToken,
        'content-type': 'application/json',
      },
      ...(input === undefined ? {} : { body: JSON.stringify(input) }),
    });
    const body = (await response.json()) as { data: T; error?: unknown };
    assert.equal(response.status, status, JSON.stringify(body.error));
    return body.data;
  }
  async function enable(id: PluginId, changes: Record<string, unknown> = {}) {
    const all = await request<PluginState[]>('/api/admin/plugins'),
      plugin = all.find((x) => x.id === id)!;
    return request<PluginState>(`/api/admin/plugins/${id}`, 'PUT', {
      baseRevision: plugin.revision,
      enabled: true,
      settings: PluginSettingsSchema.parse({ ...plugin.settings, ...changes }),
    });
  }
  return {
    db,
    request,
    enable,
    async close() {
      db.close();
      for (const [name, value] of previous) {
        if (value === undefined) delete process.env[name];
        else process.env[name] = value;
      }
      await rm(directory, { recursive: true, force: true });
      process.chdir(previousCwd);
    },
  };
}
test('后台完整设置与新内容信息可保存，友链分组新草稿不替换选定发布修订', async () => {
  const f = await fixture();
  try {
    for (const id of ['links', 'moments', 'photos'] as const) {
      const plugin = await f.enable(id, { title: `测试${id}`, pageSize: 20 });
      assert.equal(plugin.enabled, true);
      assert.deepEqual(
        Object.keys(plugin.settings).sort(),
        Object.keys(PluginSettingsSchema.parse({})).sort(),
      );
    }
    const common = ContentFeaturesSchema.parse({
      pinned: true,
      locale: 'en',
      translationKey: 'sample-translation',
      sourceName: '原作者',
      sourceUrl: 'https://example.invalid/source',
      thumbnail: 'left',
      share: false,
      donate: true,
      notice: '测试提示',
      summary: '测试摘要',
    });
    const created: AdminContent[] = [];
    for (const kind of ['link', 'moment', 'album'] as const) {
      const content = ContentInputSchema.parse({
        kind,
        title: `后台测试-${kind}`,
        path: `/${kind}/${randomUUID()}`,
        body: '仅在临时测试数据库的内容',
        features: {
          ...common,
          ...(kind === 'link'
            ? {
                link: {
                  url: 'https://friend.example.invalid',
                  group: '开发朋友',
                  logo: '',
                },
              }
            : {}),
          ...(kind === 'album'
            ? {
                photos: [
                  {
                    url: 'https://example.invalid/second.webp',
                    alt: '第二张',
                    caption: '先看这张',
                  },
                  {
                    url: 'https://example.invalid/first.webp',
                    alt: '第一张',
                    caption: '最后看',
                  },
                ],
              }
            : {}),
        },
      });
      const saved = await f.request<AdminContent>(
        '/api/admin/contents',
        'POST',
        content,
        201,
      );
      assert.equal(saved.revision, 1);
      assert.deepEqual(saved.content.features, content.features);
      created.push(saved);
    }
    const link = created[0],
      changed = await f.request<AdminContent>(
        `/api/admin/contents/${link.id}`,
        'PUT',
        {
          ...link.content,
          baseRevision: link.revision,
          features: {
            ...link.content.features,
            link: { ...link.content.features!.link, group: '新分组' },
          },
        },
      );
    assert.equal(changed.revision, 2);
    await f.request(
      '/api/admin/publish',
      'POST',
      {
        operationId: randomUUID(),
        selections: [{ id: link.id, revision: 1 }],
      },
      202,
    );
    const current = await f.request<AdminContent>(
      `/api/admin/contents/${link.id}`,
    );
    assert.equal(current.publishedRevision, 1);
    assert.equal(current.revision, 2);
    assert.equal(current.content.features!.link!.group, '新分组');
    await f.request(
      `/api/admin/contents/${link.id}`,
      'PUT',
      { ...link.content, baseRevision: 1 },
      409,
    );
  } finally {
    await f.close();
  }
});
test('后台订阅源刷新、摘要任务与脱敏订阅接口返回可用业务状态', async () => {
  const f = await fixture();
  try {
    await f.enable('feeds');
    const source = await f.request<FeedSource>(
      '/api/admin/feeds',
      'POST',
      {
        title: '测试订阅源',
        url: 'https://example.invalid/rss.xml',
        enabled: true,
      },
      201,
    );
    const changed = await f.request<FeedSource>(
      `/api/admin/feeds/${source.id}`,
      'PUT',
      {
        baseRevision: source.revision,
        title: '更新后的测试源',
        url: source.url,
        enabled: true,
      },
    );
    assert.equal(changed.revision, source.revision + 1);
    const refresh = await f.request<{ jobId: string }>(
      `/api/admin/feeds/${source.id}/refresh`,
      'POST',
      undefined,
      202,
    );
    assert.equal(typeof refresh.jobId, 'string');
    const jobs = await f.request<ExtensionJob[]>('/api/admin/extension-jobs');
    assert.equal(jobs.find((x) => x.id === refresh.jobId)?.state, 'queued');
    const detail = await f.request<ExtensionJob & { result: unknown }>(
      `/api/admin/extension-jobs/${refresh.jobId}`,
    );
    assert.equal(detail.result, null);
    assert.equal('payload' in detail, false);
    await f.request(
      `/api/admin/extension-jobs/${refresh.jobId}/retry`,
      'POST',
      undefined,
      409,
    );
    await f.enable('ai', {
      endpoint: 'https://example.invalid/v1/chat/completions',
      model: 'synthetic-model',
    });
    const post = await f.request<AdminContent>(
      '/api/admin/contents',
      'POST',
      ContentInputSchema.parse({
        kind: 'post',
        title: '摘要测试',
        path: '/articles/summary-test',
        body: '仅供本地测试的正文',
      }),
      201,
    );
    const summary = await f.request<{ jobId: string }>(
      `/api/admin/contents/${post.id}/summarize`,
      'POST',
      { revision: post.revision },
      202,
    );
    assert.equal(typeof summary.jobId, 'string');
    await f.enable('mail', { from: 'blog@example.invalid' });
    await f.request(
      '/api/public/subscriptions',
      'POST',
      {
        email: 'reader@example.invalid',
        operationId: randomUUID(),
        honeypot: '',
      },
      202,
    );
    const subscribers = await f.request<
      Array<{ maskedEmail: string; state: string; confirmedAt: null }>
    >('/api/admin/subscribers');
    assert.equal(subscribers[0].maskedEmail, 'r***@example.invalid');
    assert.equal(subscribers[0].state, 'pending');
    assert.equal(subscribers[0].confirmedAt, null);
    assert.equal(
      JSON.stringify(subscribers).includes('reader@example.invalid'),
      false,
    );
    const publicJobs = await f.request<ExtensionJob[]>(
      '/api/admin/extension-jobs',
    );
    assert.equal(
      JSON.stringify(publicJobs).includes('reader@example.invalid'),
      false,
    );
    await f.request(`/api/admin/feeds/${source.id}`, 'DELETE');
    assert.equal((await f.request<FeedSource[]>('/api/admin/feeds')).length, 0);
    // No worker is run: this verifies queue/API contracts without contacting an email, AI, or feed provider.
  } finally {
    await f.close();
  }
});

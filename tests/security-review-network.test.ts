import test from 'node:test';
import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { PassThrough } from 'node:stream';
import { createPublicRequester } from '../apps/server/src/extension-network.ts';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import {
  ensureExtensions,
  pluginState,
  updatePlugin,
} from '../apps/server/src/extensions.ts';
import { saveContent } from '../apps/server/src/content.ts';
import {
  queueSummary,
  runExtensionJob,
} from '../apps/server/src/extension-jobs.ts';

test('authenticated network requests require HTTPS and cannot forward credentials through redirects', async () => {
  let requests = 0;
  let redirect = false;
  const transport = (
    _url: unknown,
    _options: unknown,
    respond: (res: unknown) => void,
  ) => {
    requests++;
    const req = new EventEmitter() as any;
    req.destroy = (error: Error) => {
      req.emit('error', error);
      req.emit('close');
    };
    req.end = () =>
      queueMicrotask(() => {
        const res = new PassThrough() as any;
        res.statusCode = redirect ? 302 : 200;
        res.headers = redirect ? { location: 'https://other.example/' } : {};
        respond(res);
        res.end('public feed');
        req.emit('close');
      });
    return req;
  };
  const request = createPublicRequester({
    lookup: (async () => [{ address: '8.8.8.8', family: 4 }]) as any,
    httpRequest: transport as any,
    httpsRequest: transport as any,
  });
  for (const header of ['Authorization', 'authorization', 'Cookie']) {
    await assert.rejects(
      request('http://service.example/', {
        headers: { [header]: 'synthetic-credential' },
      }),
      { code: 'HTTPS_REQUIRED' },
    );
  }
  assert.equal(requests, 0);
  assert.equal((await request('http://feed.example/rss')).status, 200);
  redirect = true;
  await assert.rejects(
    request('https://service.example/', {
      headers: { Authorization: 'Bearer synthetic' },
    }),
  );
  assert.equal(
    requests,
    2,
    'authenticated redirect must not reach its second origin',
  );
});

test('AI settings, new work and previously queued payloads all reject cleartext endpoints', async () => {
  const db = openDb(':memory:');
  const previousKey = process.env.SEDGE_AI_API_KEY;
  process.env.SEDGE_AI_API_KEY = 'synthetic-review-only';
  try {
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'synthetic');
    initAuthorization(db);
    ensureExtensions(db);
    const plugin = pluginState(db, 'ai');
    assert.throws(
      () =>
        updatePlugin(db, 'ai', {
          baseRevision: plugin.revision,
          enabled: true,
          settings: {
            ...plugin.settings,
            model: 'test',
            endpoint: 'http://ai.example/',
          },
        }),
      { code: 'AI_HTTPS_REQUIRED' },
    );
    updatePlugin(db, 'ai', {
      baseRevision: plugin.revision,
      enabled: true,
      settings: {
        ...plugin.settings,
        model: 'test',
        endpoint: 'https://ai.example/',
      },
    });
    const post = saveContent(db, {
      kind: 'post',
      format: 'markdown',
      path: '/private',
      title: 'Private',
      body: 'private draft',
    });
    const actor = resolveActor(db, 'owner');
    const queued = queueSummary(db, post.id, 1, actor);
    // Simulate an existing frozen payload from the prior supported HTTP configuration.
    db.prepare(
      "UPDATE extension_jobs SET payload=json_set(payload,'$.endpoint',?) WHERE id=?",
    ).run('http://ai.example/', queued.jobId);
    let requests = 0;
    await runExtensionJob(db, {
      hooks: {
        request: async (url) => {
          requests++;
          return {
            status: 200,
            url,
            body: JSON.stringify({
              choices: [{ message: { content: 'summary' } }],
            }),
            headers: {},
          };
        },
      },
    });
    assert.equal(requests, 0);
    assert.equal(
      (
        db
          .prepare('SELECT state FROM extension_jobs WHERE id=?')
          .get(queued.jobId) as any
      ).state,
      'failed',
    );
    db.prepare(
      "UPDATE plugins SET settings=json_set(settings,'$.endpoint',?) WHERE id='ai'",
    ).run('http://ai.example/');
    assert.throws(() => queueSummary(db, post.id, 1, actor), {
      code: 'AI_HTTPS_REQUIRED',
    });
  } finally {
    db.close();
    if (previousKey === undefined) delete process.env.SEDGE_AI_API_KEY;
    else process.env.SEDGE_AI_API_KEY = previousKey;
  }
});

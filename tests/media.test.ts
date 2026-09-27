import { ensureExtensions } from '../apps/server/src/extensions.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { openDb } from '../apps/server/src/db.ts';
import {
  uploadMedia,
  mediaUploadReceipt,
  queryMedia,
  updateMedia,
  batchMedia,
  mediaReferences,
  type MediaStorage,
} from '../apps/server/src/media.ts';
import { saveContent, queueRelease } from '../apps/server/src/content.ts';
import { newSession } from '../apps/server/src/auth.ts';
import { createApp } from '../apps/server/src/app.ts';
const png = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=',
  'base64',
);
function fixture() {
  const db = openDb(':memory:');
  const objects = new Map<string, { bytes: Buffer; ownerId: string }>();
  let reads = 0,
    writes = 0,
    readFails = 0,
    loseWrite = false,
    foreign = false;
  const storage: MediaStorage = {
    identity: 'test-storage',
    prefix: 'test',
    publicUrl: 'https://images.example.test',
    async read(key) {
      reads++;
      if (readFails-- > 0) throw new Error('network');
      return objects.get(key) || null;
    },
    async write(key, bytes, metadata) {
      writes++;
      assert.ok(!objects.has(key), 'must never overwrite');
      objects.set(key, { bytes, ownerId: foreign ? 'foreign' : metadata.id });
      if (loseWrite) throw new Error('response lost');
    },
  };
  return {
    db,
    objects,
    storage,
    get reads() {
      return reads;
    },
    get writes() {
      return writes;
    },
    failReads(n: number) {
      readFails = n;
    },
    loseWrite() {
      loseWrite = true;
    },
    foreign() {
      foreign = true;
    },
  };
}
const file = () => new File([png], 'test.png', { type: 'image/png' });
test('upload UUID is persistent, owned by account, frozen metadata and file digest', async () => {
  const f = fixture();
  try {
    const operationId = randomUUID();
    const item = await uploadMedia(
      f.db,
      file(),
      { operationId, alt: '初始描述', group: '旅行' },
      f.storage,
      'account-a',
    );
    assert.equal(f.writes, 1);
    assert.equal(f.reads, 2);
    assert.equal(item.alt, '初始描述');
    const again = await uploadMedia(
      f.db,
      file(),
      { operationId, alt: '改变' },
      f.storage,
      'account-a',
    );
    assert.deepEqual(again, item);
    assert.equal(f.reads, 2);
    assert.equal(
      mediaUploadReceipt(f.db, operationId, 'account-a').media?.id,
      item.id,
    );
    assert.throws(
      () => mediaUploadReceipt(f.db, operationId, 'account-b'),
      /未找到/,
    );
    await assert.rejects(
      uploadMedia(f.db, file(), { operationId }, f.storage, 'account-b'),
      /已被使用/,
    );
    await assert.rejects(
      uploadMedia(
        f.db,
        new File([Buffer.concat([png, Buffer.from('different')])], 'other.png'),
        { operationId },
        f.storage,
        'account-a',
      ),
      /不同文件/,
    );
    assert.equal(f.writes, 1);
  } finally {
    f.db.close();
  }
});
test('lost write response reconciles reserved key; unknown reads never trigger another write', async () => {
  const f = fixture();
  try {
    f.loseWrite();
    const id = randomUUID();
    const item = await uploadMedia(
      f.db,
      file(),
      { operationId: id },
      f.storage,
    );
    assert.equal(f.writes, 1);
    assert.equal(mediaUploadReceipt(f.db, id).state, 'succeeded');
    const second = randomUUID();
    f.failReads(1);
    await assert.rejects(
      uploadMedia(f.db, file(), { operationId: second }, f.storage),
      /尚未确认/,
    );
    assert.equal(f.writes, 1);
    assert.equal(mediaUploadReceipt(f.db, second).state, 'unknown');
    await uploadMedia(f.db, file(), { operationId: second }, f.storage);
    assert.equal(f.writes, 2);
    assert.equal(f.objects.size, 2);
    assert.ok(item.url.endsWith('!webp'));
  } finally {
    f.db.close();
  }
});
test('foreign object is never accepted or overwritten on retry; active lease prevents concurrent write', async () => {
  const f = fixture();
  try {
    f.foreign();
    const id = randomUUID();
    await assert.rejects(
      uploadMedia(f.db, file(), { operationId: id }, f.storage),
      /尚未确认/,
    );
    await assert.rejects(
      uploadMedia(f.db, file(), { operationId: id }, f.storage),
      /尚未确认/,
    );
    assert.equal(f.writes, 1);
    f.db
      .prepare(
        'UPDATE media_upload_operations SET lease_owner=?,lease_until=? WHERE operation_id=?',
      )
      .run('other-worker', Date.now() + 60000, id);
    await assert.rejects(
      uploadMedia(f.db, file(), { operationId: id }, f.storage),
      /仍在上传/,
    );
    assert.equal(f.writes, 1);
    assert.equal(
      (f.db.prepare('SELECT COUNT(*) n FROM media').get() as { n: number }).n,
      0,
    );
  } finally {
    f.db.close();
  }
});
test('query, metadata revision and bulk archive remain atomic and preserve URLs and objects', async () => {
  const f = fixture();
  try {
    const a = await uploadMedia(f.db, file(), {}, f.storage),
      b = await uploadMedia(f.db, new File([png], 'second.png'), {}, f.storage);
    const edited = updateMedia(f.db, a.id, {
      baseRevision: 1,
      name: '风景',
      alt: '湖边',
      group: '旅行',
    });
    assert.equal(queryMedia(f.db, { q: '湖边' }).items[0]?.id, a.id);
    assert.equal(queryMedia(f.db, { group: '旅行', pageSize: 1 }).total, 1);
    assert.equal(queryMedia(f.db, { pageSize: 1, page: 2 }).items.length, 1);
    assert.throws(
      () => updateMedia(f.db, a.id, { baseRevision: 1, alt: '冲突' }),
      /已被修改/,
    );
    assert.throws(
      () =>
        batchMedia(f.db, {
          action: 'archive',
          selections: [
            { id: b.id, revision: 1 },
            { id: a.id, revision: 1 },
          ],
        }),
      /已被修改/,
    );
    assert.equal(queryMedia(f.db, {}).total, 2);
    const result = batchMedia(f.db, {
      action: 'archive',
      selections: [
        { id: a.id, revision: edited.revision },
        { id: b.id, revision: 1 },
      ],
    });
    assert.equal(queryMedia(f.db, {}).total, 0);
    assert.equal(queryMedia(f.db, { state: 'archived' }).total, 2);
    assert.equal(result[0]?.url, a.url);
    assert.equal(f.objects.size, 2);
    batchMedia(f.db, {
      action: 'restore',
      selections: result.map((item) => ({
        id: item.id,
        revision: item.revision,
      })),
    });
    assert.equal(queryMedia(f.db, {}).total, 2);
  } finally {
    f.db.close();
  }
});
test('legacy nine-column rows and old content revisions/releases/theme configs retain references', async () => {
  const f = fixture();
  try {
    const item = await uploadMedia(f.db, file(), {}, f.storage);
    const content = saveContent(f.db, {
      kind: 'post',
      title: '图片文章',
      path: '/media-test',
      body: `![描述](${item.url})`,
      format: 'markdown',
      categories: [],
      tags: [],
    });
    const release = queueRelease(
      f.db,
      [{ id: content.id, revision: content.revision }],
      [],
    );
    saveContent(
      f.db,
      {
        kind: 'post',
        title: '图片文章',
        path: '/media-test',
        format: 'markdown',
        baseRevision: content.revision,
        body: '替换后的正文',
      },
      content.id,
    );
    const theme = f.db
      .prepare('SELECT package_digest FROM themes LIMIT 1')
      .get() as { package_digest: string };
    f.db
      .prepare(
        'INSERT INTO theme_configs(package_digest,revision,options,created_at) VALUES(?,?,?,?)',
      )
      .run(
        theme.package_digest,
        998,
        JSON.stringify({ cover: item.originalUrl }),
        new Date().toISOString(),
      );
    const refs = mediaReferences(f.db, item.id);
    assert.ok(
      refs.some(
        (ref) =>
          ref.kind === 'revision' &&
          ref.id === content.id &&
          ref.revision === 1,
      ),
    );
    assert.ok(
      refs.some(
        (ref) => ref.kind === 'release' && ref.id === release.releaseId,
      ),
    );
    assert.ok(refs.some((ref) => ref.kind === 'theme' && ref.revision === 998));
    assert.equal(
      refs.find((ref) => ref.kind === 'revision')?.href,
      `/admin/posts/${content.id}`,
    );
    const id = randomUUID();
    f.db
      .prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)')
      .run(
        id,
        'legacy',
        'https://example.test/legacy.png',
        'https://example.test/legacy.png',
        'legacy.png',
        'image/png',
        4,
        'digest',
        new Date().toISOString(),
      );
    assert.equal(queryMedia(f.db, { q: 'legacy' }).items[0]?.revision, 1);
    assert.equal(queryMedia(f.db, { q: 'legacy' }).items[0]?.alt, '');
  } finally {
    f.db.close();
  }
});
test('upload survives missing readback response and storage changes without creating another object', async () => {
  const f = fixture();
  try {
    const id = randomUUID();
    let calls = 0;
    const read = f.storage.read;
    f.storage.read = async (key) => {
      calls++;
      if (calls === 2) throw new Error('readback response lost');
      return read(key);
    };
    await assert.rejects(
      uploadMedia(f.db, file(), { operationId: id }, f.storage),
      /尚未确认/,
    );
    assert.equal(f.objects.size, 1);
    assert.equal(f.writes, 1);
    await assert.rejects(
      uploadMedia(
        f.db,
        file(),
        { operationId: id },
        { ...f.storage, identity: 'changed-target' },
      ),
      /上传位置已变更/,
    );
    assert.equal(f.writes, 1);
    const result = await uploadMedia(
      f.db,
      file(),
      { operationId: id },
      f.storage,
    );
    assert.ok(result.id);
    assert.equal(f.writes, 1);
    assert.equal(mediaUploadReceipt(f.db, id).state, 'succeeded');
  } finally {
    f.db.close();
  }
});
test('concurrent requests share a durable lease and finalize a single object', async () => {
  const f = fixture();
  try {
    const id = randomUUID();
    let release!: () => void;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    let started!: () => void;
    const entered = new Promise<void>((resolve) => {
      started = resolve;
    });
    const write = f.storage.write;
    f.storage.write = async (...args) => {
      started();
      await gate;
      return write(...args);
    };
    const first = uploadMedia(f.db, file(), { operationId: id }, f.storage);
    await entered;
    await assert.rejects(
      uploadMedia(f.db, file(), { operationId: id }, f.storage),
      /仍在上传/,
    );
    release();
    const result = await first;
    const retried = await uploadMedia(
      f.db,
      file(),
      { operationId: id },
      f.storage,
    );
    assert.equal(result.id, retried.id);
    assert.equal(f.writes, 1);
  } finally {
    f.db.close();
  }
});
test('reference links follow all five existing admin content routes', async () => {
  const f = fixture();
  try {
    ensureExtensions(f.db);
    f.db.prepare('UPDATE plugins SET enabled=1').run();
    const item = await uploadMedia(f.db, file(), {}, f.storage);
    const expected: Record<string, string> = {
      post: 'posts',
      page: 'pages',
      link: 'links',
      moment: 'moments',
      album: 'albums',
    };
    for (const [kind, section] of Object.entries(expected)) {
      const content = saveContent(f.db, {
        kind,
        title: `引用 ${kind}`,
        path: `/ref-${kind}`,
        body: `![引用](${item.url})`,
        ...(kind === 'album'
          ? { features: { photos: [{ url: item.url }] } }
          : {}),
        ...(kind === 'link'
          ? { features: { link: { url: 'https://example.test' } } }
          : {}),
      });
      const reference = mediaReferences(f.db, item.id).find(
        (entry) => entry.kind === 'revision' && entry.id === content.id,
      );
      assert.equal(reference?.href, `/admin/${section}/${content.id}`);
      assert.ok(!reference?.href?.startsWith('/content/'));
    }
    assert.ok(
      mediaReferences(f.db, item.id).every(
        (entry) => entry.kind === 'revision' || entry.href === undefined,
      ),
    );
  } finally {
    f.db.close();
  }
});

test('引用扫描在数据库内匹配，只返回命中的行且不影响其它行', async () => {
  const f = fixture();
  try {
    ensureExtensions(f.db);
    const item = await uploadMedia(f.db, file(), {}, f.storage);
    const other = await uploadMedia(
      f.db,
      file(),
      { operationId: randomUUID() },
      f.storage,
    );
    const content = saveContent(f.db, {
      kind: 'post',
      title: '引用扫描',
      path: '/reference-scan',
      body: `![图](${item.url})`,
      format: 'markdown',
      categories: [],
      tags: [],
    });
    // A snapshot that only carries the JSON-escaped form of the same URL.
    f.db
      .prepare('UPDATE settings SET value=? WHERE id=1')
      .run(JSON.stringify({ cover: item.originalUrl }));
    f.db
      .prepare(
        'INSERT INTO plugins(id,version,enabled,revision,settings,updated_at) VALUES(?,?,?,?,?,?)',
      )
      .run(
        'other-plugin',
        '1.0.0',
        1,
        1,
        JSON.stringify({}),
        new Date().toISOString(),
      );
    f.db
      .prepare(
        'INSERT INTO plugin_revisions(plugin_id,revision,version,enabled,settings,created_at) VALUES(?,?,?,?,?,?)',
      )
      .run(
        'other-plugin',
        1,
        '1.0.0',
        1,
        JSON.stringify({ cover: other.originalUrl }),
        new Date().toISOString(),
      );
    // A binary column holding the same bytes never counts as a reference.
    f.db
      .prepare(
        'INSERT INTO plugins(id,version,enabled,revision,settings,updated_at) VALUES(?,?,?,?,?,?)',
      )
      .run(
        'binary-settings',
        '1.0.0',
        0,
        1,
        Buffer.from(`binary ${item.originalUrl}`),
        new Date().toISOString(),
      );
    const refs = mediaReferences(f.db, item.id);
    assert.ok(
      refs.some((ref) => ref.kind === 'revision' && ref.id === content.id),
      JSON.stringify(refs),
    );
    assert.ok(refs.some((ref) => ref.kind === 'settings' && ref.id === '1'));
    assert.ok(!refs.some((ref) => ref.id === 'other-plugin'));
    assert.ok(!refs.some((ref) => ref.id === 'binary-settings'));
    assert.ok(
      !mediaReferences(f.db, other.id).some((ref) => ref.kind === 'settings'),
    );
  } finally {
    f.db.close();
  }
});
test('媒体列表在显式分页时返回单页，不带参数时保持旧的全量数组形状', async () => {
  const f = fixture();
  try {
    f.db
      .prepare('INSERT INTO admins VALUES(?,?)')
      .run('media-route-owner', 'unused');
    const owner = newSession(f.db, 'media-route-owner');
    for (let i = 0; i < 5; i++)
      await uploadMedia(
        f.db,
        file(),
        { operationId: randomUUID() },
        f.storage,
        'media-route-owner',
      );
    const app = createApp(f.db);
    const cookie = `sedge_session=${owner.token}`;
    const legacy = await app.request('/api/admin/media', {
      headers: { cookie },
    });
    assert.equal(legacy.status, 200);
    const legacyBody = (await legacy.json()) as { data: unknown[] };
    assert.equal(Array.isArray(legacyBody.data), true);
    assert.equal(legacyBody.data.length, 5);
    const paged = await app.request('/api/admin/media?page=2&pageSize=2', {
      headers: { cookie },
    });
    assert.equal(paged.status, 200);
    const pagedBody = (await paged.json()) as {
      data: {
        items: unknown[];
        page: number;
        pageSize: number;
        total: number;
        totalPages: number;
      };
    };
    assert.equal(pagedBody.data.items.length, 2);
    assert.equal(pagedBody.data.page, 2);
    assert.equal(pagedBody.data.pageSize, 2);
    assert.equal(pagedBody.data.total, 5);
    assert.equal(pagedBody.data.totalPages, 3);
    assert.equal(
      (
        await app.request('/api/admin/media?pageSize=500', {
          headers: { cookie },
        })
      ).status,
      400,
    );
    assert.equal(
      (await app.request('/api/admin/media?page=0', { headers: { cookie } }))
        .status,
      400,
    );
  } finally {
    f.db.close();
  }
});

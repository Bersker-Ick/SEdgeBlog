import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID, createHash } from 'node:crypto';
import { mkdtemp, rm, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import sharp from 'sharp';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
} from '../apps/server/src/authorization.ts';
import {
  createStoragePolicy,
  defaultStoragePolicy,
  patchStoragePolicy,
} from '../apps/server/src/storage-policies.ts';
import {
  createAssetUpload,
  receiveAssetPart,
  completeAssetUpload,
  runAssetJob,
  getAsset,
  transferAssetVersion,
  assetRoot,
  listAssets,
} from '../apps/server/src/assets.ts';
import {
  bodyMediaReferences,
  freezeBundleMedia,
} from '../apps/server/src/bundled-media.ts';
import { createApp } from '../apps/server/src/app.ts';
import { renderContent } from '../packages/render/src/index.ts';
import { SafeUrl } from '@sedge/contracts';
import { newSession } from '../apps/server/src/auth.ts';
const hash = (b: Buffer) => createHash('sha256').update(b).digest('hex');
test('local upload, immutable transfer, dependency closure and authenticated media serving', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-local-')),
    db = openDb(join(root, 'blog.sqlite'));
  try {
    db.prepare('INSERT INTO admins VALUES(?,?)').run('owner', 'unused');
    initAuthorization(db);
    const actor = resolveActor(db, 'owner');
    const first = createStoragePolicy(db, actor, {
      operationId: randomUUID(),
      name: '随站文件',
      driver: 'local-bundle',
    });
    const second = createStoragePolicy(db, actor, {
      operationId: randomUUID(),
      name: '另一位置',
      driver: 'local-bundle',
    });
    const bytes = await sharp({
      create: { width: 80, height: 40, channels: 3, background: 'red' },
    })
      .png()
      .toBuffer();
    const id = randomUUID();
    await createAssetUpload(db, actor, {
      operationId: id,
      name: 'local.png',
      mime: 'image/png',
      size: bytes.length,
      sha256: hash(bytes),
      storagePolicyId: first.id,
    });
    defaultStoragePolicy(db, actor, second.id, {
      operationId: randomUUID(),
      baseRevision: second.revision,
    });
    await receiveAssetPart(
      db,
      actor,
      id,
      0,
      hash(bytes),
      new Blob([new Uint8Array(bytes)]).stream(),
    );
    const receipt = await completeAssetUpload(db, actor, id);
    await runAssetJob(db, { jobId: receipt.jobId! });
    const asset = getAsset(db, actor, receipt.sourceId!);
    assert.equal(asset.state, 'ready');
    assert.equal(asset.storagePolicyId, first.id);
    assert.equal(asset.deliveryMode, 'bundled');
    assert.match(asset.url!, /^\/_media\//);
    const bundle: any = {
      contents: [
        { format: 'markdown', body: `![图](${asset.url})`, cover: '' },
      ],
      settings: {},
      theme: { options: {} },
      extensions: {},
    };
    freezeBundleMedia(db, bundle);
    assert.ok(bundle.localAssets.length > 0);
    assert.equal(bundle.mediaManifest.images.length, 1);
    for (const file of bundle.localAssets)
      assert.equal(
        hash(await readFile(join(assetRoot(db), file.sourcePath))),
        file.sha256,
      );
    const siteUrl = 'https://blog.example.com';
    const originalBody = bundle.contents[0].body;
    for (const reference of [
      asset.url! + '?v=1',
      asset.url! + '#view',
      asset.url! + '?v=1#view',
      siteUrl + asset.url + '?v=1#view',
      '//blog.example.com' + asset.url + '#view',
      asset.versions[0]!.variants[0]!.url + '?v=1',
    ]) {
      const body = `![图](${reference})`,
        normalized: any = {
          contents: [{ format: 'markdown', body }],
          settings: { siteUrl },
          theme: { options: {} },
        };
      freezeBundleMedia(db, normalized);
      assert.equal(
        normalized.localAssets.length,
        bundle.localAssets.length,
        reference,
      );
      assert.equal(normalized.mediaManifest.images.length, 1, reference);
      assert.equal(normalized.contents[0].body, body);
      const rendered = await renderContent('markdown', body, {
        mediaManifest: normalized.mediaManifest,
        siteUrl,
      });
      assert.ok(rendered.html.includes(`src="${reference}"`), reference);
      assert.match(rendered.html, /srcset=/, reference);
    }
    assert.equal(bundle.contents[0].body, originalBody);
    assert.equal(
      SafeUrl.parse(asset.url + '?v=1#view'),
      asset.url + '?v=1#view',
    );
    for (const reference of [
      'https://external.example.com' + asset.url,
      'http://blog.example.com' + asset.url,
      'https://blog.example.com:8443' + asset.url,
      '//external.example.com' + asset.url,
    ]) {
      const body = `![图](${reference})`,
        external: any = {
          contents: [{ format: 'markdown', body }],
          settings: { siteUrl },
          theme: { options: {} },
        };
      freezeBundleMedia(db, external);
      assert.equal(external.localAssets.length, 0);
      assert.equal(external.mediaManifest.images.length, 0);
      const rendered = await renderContent('markdown', body, {
        mediaManifest: bundle.mediaManifest,
        siteUrl,
      });
      assert.doesNotMatch(rendered.html, /srcset=/);
      assert.ok(rendered.html.includes(`src="${reference}"`));
    }
    assert.throws(
      () =>
        freezeBundleMedia(db, {
          ...bundle,
          settings: { siteUrl },
          contents: [
            {
              format: 'markdown',
              body: '![missing](https://blog.example.com/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000.png#view)',
            },
          ],
        }),
      /本地素材/,
    );
    const transfer = transferAssetVersion(
      db,
      actor,
      asset.id,
      asset.versions[0].id,
      { operationId: randomUUID(), storagePolicyId: second.id },
    );
    await runAssetJob(db, { jobId: transfer.id });
    const updated = getAsset(db, actor, asset.id);
    assert.equal(updated.versions.length, 2);
    assert.equal(updated.versions[0].state, 'ready');
    assert.notEqual(updated.url, asset.url);
    assert.equal(
      updated.versions[0].variants[0].sha256,
      asset.versions[0].variants[0].sha256,
    );
    assert.equal(
      (await listAssets(db, actor, { versionId: asset.versions[0].id })).items
        .length,
      1,
    );
    freezeBundleMedia(db, bundle);
    assert.equal(bundle.mediaManifest.images.length, 1);
    assert.equal(
      bundle.mediaManifest.images[0].versionId,
      asset.versions[0].id,
    );
    const empty: any = {
      contents: [
        {
          format: 'markdown',
          body: `\`![code](${asset.url})\`\n\ntext ${asset.url}`,
        },
      ],
      settings: {},
      theme: { options: {} },
    };
    freezeBundleMedia(db, empty);
    assert.equal(empty.localAssets.length, 0);
    assert.throws(
      () =>
        freezeBundleMedia(db, {
          ...empty,
          settings: {
            avatar:
              '/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000.png',
          },
        }),
      /本地素材/,
    );
    const app = createApp(db),
      session = newSession(db, 'owner');
    assert.equal((await app.request(asset.url!)).status, 401);
    const headers = { cookie: `sedge_session=${session.token}` };
    const settingsRow = db
      .prepare('SELECT value FROM settings WHERE id=1')
      .get() as any;
    db.prepare('UPDATE settings SET value=? WHERE id=1').run(
      JSON.stringify({ ...JSON.parse(settingsRow.value), siteUrl }),
    );
    const previewUrl = siteUrl + asset.url + '?v=1#view';
    const previewResponse = await app.request('/api/admin/preview', {
      method: 'POST',
      headers: {
        ...headers,
        origin: 'http://localhost:3000',
        'x-csrf-token': session.csrfToken,
        'content-type': 'application/json',
      },
      body: JSON.stringify({
        format: 'markdown',
        body: `![图](${previewUrl})`,
      }),
    });
    assert.equal(previewResponse.status, 200);
    const preview = ((await previewResponse.json()) as any).data;
    assert.equal(preview.siteUrl, siteUrl);
    assert.match(preview.html, /srcset=/);
    assert.ok(preview.html.includes(`src="${previewUrl}"`));

    const response = await app.request(asset.url!, { headers });
    assert.equal(response.status, 200);
    assert.equal(response.headers.get('cache-control'), 'private, no-store');
    const range = await app.request(asset.url!, {
      headers: { ...headers, range: 'bytes=0-9' },
    });
    assert.equal(range.status, 206);
    assert.equal((await range.arrayBuffer()).byteLength, 10);
    assert.equal(
      (
        await app.request(asset.url!, {
          headers: { ...headers, range: 'bytes=999999-' },
        })
      ).status,
      416,
    );
    assert.equal(
      (await app.request(asset.url!, { method: 'HEAD', headers })).status,
      200,
    );
  } finally {
    db.close();
    await rm(root, { recursive: true, force: true });
  }
});
test('dependency parser includes used references and media HTML, excludes unused definitions and code', () => {
  const refs = bodyMediaReferences(
    'markdown',
    '![x][yes]\n\n[yes]: https://media.test/used.png\n[no]: https://media.test/unused.png\n\n`![no](https://media.test/code.png)`\n\n<video src="https://media.test/movie.mp4" poster="https://media.test/poster.png"></video>',
  );
  assert.deepEqual([...refs].sort(), [
    'https://media.test/movie.mp4',
    'https://media.test/poster.png',
    'https://media.test/used.png',
  ]);
});

import { newSession } from '../apps/server/src/auth.ts';
import { getMedia, batchMedia } from '../apps/server/src/media.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID, createHash } from 'node:crypto';
import { mkdtemp, rm, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import sharp from 'sharp';
import { openDb } from '../apps/server/src/db.ts';
import {
  initAuthorization,
  resolveActor,
  requestActor,
} from '../apps/server/src/authorization.ts';
import {
  initAssets,
  createAssetUpload,
  receiveAssetPart,
  completeAssetUpload,
  assetUploadReceipt,
  runAssetJob,
  getAsset,
  getAssetJob,
  createAssetVersion,
  retryAssetJob,
  assetMediaManifest,
  assetRoot,
  assetBackupFiles,
  verifyAssetBackupFiles,
  resetAssetsAfterRestore,
  shareAsset,
  listAssets,
  cleanupAssetUploads,
  cancelAccountAssetWork,
  patchAsset,
} from '../apps/server/src/assets.ts';
import {
  ImageRecipeSchema,
  ASSET_PART_BYTES,
} from '../packages/contracts/src/assets.ts';
import {
  assetCapabilities,
  processAssetImage,
  scanAsset,
  validateAssetType,
} from '../apps/server/src/asset-process.ts';
import {
  AssetObjectMismatch,
  type AssetStorage,
} from '../apps/server/src/asset-storage.ts';
const hash = (value: Buffer) =>
  createHash('sha256').update(value).digest('hex');
async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-assets-')),
    db = openDb(join(root, 'blog.sqlite'));
  await writeFile(
    join(root, 'fixture.ndb'),
    'SyntheticFixture:0:*:414243444546',
  );
  db.prepare('INSERT INTO admins VALUES(?,?)').run(
    'owner',
    'not-used-for-login',
  );
  initAuthorization(db);
  initAssets(db);
  const actor = resolveActor(db, 'owner'),
    objects = new Map<string, { bytes: Buffer; expected: any }>();
  let writes = 0,
    lose = false;
  const storage: AssetStorage = {
    identity: 'isolated-test',
    prefix: 'test',
    publicUrl: 'https://assets.example.invalid',
    async inspect(key, expected) {
      const object = objects.get(key);
      if (!object) return false;
      if (
        JSON.stringify(object.expected) !== JSON.stringify(expected) ||
        hash(object.bytes) !== expected.sha256
      )
        throw new AssetObjectMismatch('对象不匹配');
      return true;
    },
    async write(key, path, expected, _checkpoint, save) {
      assert.equal(
        objects.has(key),
        false,
        'must never overwrite immutable objects',
      );
      writes++;
      await save({ uploadId: 'test-multipart', doneParts: [] });
      objects.set(key, { bytes: await readFile(path), expected });
      if (lose) {
        lose = false;
        throw Error('response lost after upload');
      }
    },
    async verifyDelivery() {},
  };
  return {
    root,
    db,
    actor,
    storage,
    objects,
    writes: () => writes,
    lose: () => (lose = true),
    async close() {
      db.close();
      await rm(root, { recursive: true, force: true });
    },
  };
}
async function upload(
  f: Awaited<ReturnType<typeof fixture>>,
  bytes: Buffer,
  name = 'image.png',
  mime = 'image/png',
) {
  const id = randomUUID();
  await createAssetUpload(f.db, f.actor, {
    operationId: id,
    name,
    mime,
    size: bytes.length,
    sha256: hash(bytes),
  });
  for (
    let part = 0;
    part < Math.ceil(bytes.length / ASSET_PART_BYTES);
    part++
  ) {
    const chunk = bytes.subarray(
      part * ASSET_PART_BYTES,
      (part + 1) * ASSET_PART_BYTES,
    );
    await receiveAssetPart(
      f.db,
      f.actor,
      id,
      part,
      hash(chunk),
      new Blob([new Uint8Array(chunk)]).stream(),
    );
  }
  return completeAssetUpload(f.db, f.actor, id);
}
test('private source is preserved; oriented metadata-stripped image variants become immutable ready media', async () => {
  const f = await fixture();
  try {
    const bytes = await sharp({
      create: { width: 600, height: 400, channels: 3, background: '#557733' },
    })
      .jpeg()
      .withMetadata({ orientation: 6 })
      .withExif({ IFD0: { Copyright: 'PRIVATE-METADATA' } })
      .toBuffer();
    const receipt = await upload(f, bytes, 'photo.jpg', 'image/jpeg');
    assert.equal(receipt.state, 'processing');
    assert.equal(f.writes(), 0);
    await runAssetJob(f.db, { storage: f.storage });
    const ready = assetUploadReceipt(f.db, f.actor, receipt.id);
    assert.equal(ready.state, 'ready', ready.error || '');
    const asset = getAsset(f.db, f.actor, ready.sourceId!);
    assert.equal(asset.width, 400);
    assert.equal(asset.height, 600);
    assert.ok(asset.versions[0]!.mediaId);
    const source = (f.db.prepare('SELECT path FROM asset_sources').get() as any)
      .path;
    assert.deepEqual(await readFile(join(assetRoot(f.db), source)), bytes);
    for (const object of f.objects.values()) {
      const metadata = await sharp(object.bytes).metadata();
      assert.equal(metadata.exif, undefined);
      assert.equal(metadata.icc, undefined);
      assert.equal(metadata.orientation, undefined);
    }
    const old = asset.versions[0]!,
      before = new Map(f.objects);
    const created = createAssetVersion(f.db, f.actor, asset.id, {
      operationId: randomUUID(),
      recipe: {
        rotation: 90,
        crop: { left: 0, top: 0, width: 300, height: 200 },
        widths: [160],
        quality: 75,
      },
    });
    await runAssetJob(f.db, { storage: f.storage, jobId: created.jobId });
    const edited = getAsset(f.db, f.actor, asset.id);
    assert.equal(edited.versions.length, 2);
    assert.equal(edited.versions[0]!.state, 'ready');
    assert.notEqual(edited.versions[0]!.mediaId, old.mediaId);
    for (const [key, value] of before)
      assert.deepEqual(f.objects.get(key), value);
    const current = edited.versions[0]!.variants.find(
      (v) => v.role === 'original',
    )!;
    assert.equal(current.width, 300);
    assert.equal(current.height, 200);
    const manifest = assetMediaManifest(f.db);
    assert.equal(manifest.images.length, 2);
    assert.ok(!JSON.stringify(manifest).includes('PRIVATE-METADATA'));
    assert.ok(!JSON.stringify(manifest).includes('/sources/'));
    await verifyAssetBackupFiles(f.db, assetRoot(f.db));
    assert.equal(assetBackupFiles(f.db).length, 1 + f.objects.size);
  } finally {
    await f.close();
  }
});
test('parts resume by digest, reject tampering and revoked actor cannot commit received bytes', async () => {
  const f = await fixture();
  try {
    const bytes = await sharp({
        create: { width: 20, height: 10, channels: 3, background: 'red' },
      })
        .png()
        .toBuffer(),
      id = randomUUID();
    const input = {
      operationId: id,
      name: 'small.png',
      mime: 'image/png',
      size: bytes.length,
      sha256: hash(bytes),
    };
    await createAssetUpload(f.db, f.actor, input);
    await receiveAssetPart(
      f.db,
      f.actor,
      id,
      0,
      hash(bytes),
      new Blob([new Uint8Array(bytes)]).stream(),
    );
    assert.equal(
      (await createAssetUpload(f.db, f.actor, input)).receivedParts.length,
      1,
    );
    await assert.rejects(
      receiveAssetPart(
        f.db,
        f.actor,
        id,
        0,
        'a'.repeat(64),
        new Blob([new Uint8Array(bytes)]).stream(),
      ),
      /不同/,
    );
    await assert.rejects(
      createAssetUpload(f.db, f.actor, { ...input, name: 'other.png' }),
      /其他文件/,
    );
    const next = randomUUID();
    await createAssetUpload(f.db, f.actor, { ...input, operationId: next });
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(bytes);
        f.db
          .prepare(
            'UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?',
          )
          .run(f.actor.accountId);
        controller.close();
      },
    });
    await assert.rejects(
      receiveAssetPart(f.db, f.actor, next, 0, hash(bytes), stream),
      /权限已更新/,
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM asset_parts WHERE upload_id=?')
          .get(next) as any
      ).n,
      0,
    );
  } finally {
    await f.close();
  }
});
test('unknown asset uploads are reconciled read-only and only missing immutable files are retried', async () => {
  const f = await fixture();
  try {
    const bytes = await sharp({
        create: { width: 640, height: 300, channels: 3, background: 'blue' },
      })
        .png()
        .toBuffer(),
      receipt = await upload(f, bytes);
    f.lose();
    await runAssetJob(f.db, { storage: f.storage });
    let job = getAssetJob(f.db, f.actor, receipt.jobId!);
    assert.equal(job.state, 'unknown');
    const sent = f.writes();
    await runAssetJob(f.db, { storage: f.storage });
    assert.equal(f.writes(), sent);
    assert.throws(() => retryAssetJob(f.db, f.actor, job.id), /不能执行/);
    retryAssetJob(f.db, f.actor, job.id, true);
    await runAssetJob(f.db, { storage: f.storage });
    job = getAssetJob(f.db, f.actor, job.id);
    assert.equal(job.state, 'failed');
    assert.equal(f.writes(), sent);
    retryAssetJob(f.db, f.actor, job.id);
    await runAssetJob(f.db, { storage: f.storage });
    assert.equal(getAssetJob(f.db, f.actor, job.id).state, 'ready');
    assert.equal(f.objects.size, f.writes());
  } finally {
    await f.close();
  }
});
test('attachment scanner unavailability and rejection never publish bytes; actual scan adapter does not fall back to clean', async () => {
  const f = await fixture(),
    originalCommand = process.env.SEDGE_ASSET_CLAMSCAN,
    originalDatabase = process.env.SEDGE_ASSET_SCAN_DATABASE;
  process.env.SEDGE_ASSET_CLAMSCAN = '/usr/bin/true';
  process.env.SEDGE_ASSET_SCAN_DATABASE = f.root;
  try {
    const pdf = Buffer.from(
        '%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n',
      ),
      receipt = await upload(f, pdf, 'document.pdf', 'application/pdf');
    await runAssetJob(f.db, {
      storage: f.storage,
      scan: async () => ({
        state: 'unavailable',
        version: 'test-adapter',
        message: '扫描不可用',
      }),
    });
    let job = getAssetJob(f.db, f.actor, receipt.jobId!);
    assert.equal(job.state, 'scanning');
    assert.equal(f.writes(), 0);
    retryAssetJob(f.db, f.actor, job.id);
    await runAssetJob(f.db, {
      storage: f.storage,
      scan: async () => ({
        state: 'rejected',
        version: 'test-adapter',
        message: '未通过检查',
      }),
    });
    job = getAssetJob(f.db, f.actor, job.id);
    assert.equal(job.state, 'failed');
    assert.equal(f.writes(), 0);
    const source = (f.db.prepare('SELECT path FROM asset_sources').get() as any)
      .path;
    assert.equal(
      (await scanAsset(join(assetRoot(f.db), source))).state,
      'unavailable',
    );
  } finally {
    if (originalCommand === undefined) delete process.env.SEDGE_ASSET_CLAMSCAN;
    else process.env.SEDGE_ASSET_CLAMSCAN = originalCommand;
    if (originalDatabase === undefined)
      delete process.env.SEDGE_ASSET_SCAN_DATABASE;
    else process.env.SEDGE_ASSET_SCAN_DATABASE = originalDatabase;
    await f.close();
  }
});
test('source sharing grants read only; restore keeps ready bytes and cancels pending work', async () => {
  const f = await fixture();
  try {
    f.db.prepare('INSERT INTO admins VALUES(?,?)').run('writer', 'unused');
    initAuthorization(f.db);
    const writerId = (
      f.db
        .prepare("SELECT id FROM account_ids WHERE username='writer'")
        .get() as any
    ).id;
    f.db
      .prepare("UPDATE account_profiles SET role='author' WHERE account_id=?")
      .run(writerId);
    const writer = resolveActor(f.db, 'writer');
    const bytes = await sharp({
        create: { width: 10, height: 10, channels: 3, background: 'green' },
      })
        .png()
        .toBuffer(),
      receipt = await upload(f, bytes);
    await runAssetJob(f.db, { storage: f.storage });
    let asset = getAsset(f.db, f.actor, receipt.sourceId!);
    assert.throws(() => getAsset(f.db, writer, asset.id), /无权/);
    shareAsset(f.db, f.actor, asset.id, {
      baseRevision: asset.revision,
      shared: true,
    });
    asset = getAsset(f.db, writer, asset.id);
    assert.equal(asset.canEdit, false);
    assert.throws(
      () =>
        createAssetVersion(f.db, writer, asset.id, {
          operationId: randomUUID(),
          recipe: {},
        }),
      /无权/,
    );
    assert.equal((await listAssets(f.db, writer)).items.length, 1);
    createAssetVersion(f.db, f.actor, asset.id, {
      operationId: randomUUID(),
      recipe: { widths: [64], quality: 60 },
    });
    resetAssetsAfterRestore(f.db);
    assert.equal(
      (
        f.db
          .prepare("SELECT count(*) n FROM asset_jobs WHERE state='processing'")
          .get() as any
      ).n,
      0,
    );
    assert.equal(assetMediaManifest(f.db).images.length, 1);
    await verifyAssetBackupFiles(f.db, assetRoot(f.db));
  } finally {
    await f.close();
  }
});
test('strict image decoder rejects false signatures and unreasonable dimensions without output', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-image-limits-'));
  try {
    const source = join(root, 'fake.png');
    await writeFile(
      source,
      Buffer.concat([
        Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
        Buffer.from('not-an-image'),
      ]),
    );
    await assert.rejects(
      processAssetImage(source, join(root, 'out'), ImageRecipeSchema.parse({})),
      /无法解码/,
    );
    const html = join(root, 'fake.pdf');
    await writeFile(html, '<html>not pdf</html>');
    await assert.rejects(
      validateAssetType(
        html,
        'fake.pdf',
        'application/pdf',
        (await readFile(html)).length,
      ),
      /内容与/,
    );
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
test('animated GIF and WebP retain frames and static preview without replacing animation', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-animation-'));
  try {
    const raw = Buffer.concat([
      Buffer.alloc(10 * 10 * 3, 30),
      Buffer.alloc(10 * 10 * 3, 220),
    ]);
    for (const format of ['gif', 'webp'] as const) {
      const source = join(root, `source.${format}`);
      await sharp(raw, {
        raw: { width: 10, height: 20, channels: 3, pageHeight: 10 },
      })[format]({ loop: 0, delay: [80, 120] })
        .toFile(source);
      const processed = await processAssetImage(
        source,
        join(root, format),
        ImageRecipeSchema.parse({}),
      );
      assert.equal(processed.animated, true);
      const original = processed.files.find((f) => f.role === 'original')!,
        preview = processed.files.find((f) => f.role === 'preview')!;
      assert.equal(original.mime, `image/${format}`);
      assert.equal(
        (
          await sharp(join(root, format, original.name), {
            animated: true,
          }).metadata()
        ).pages,
        2,
      );
      assert.equal(
        (await sharp(join(root, format, preview.name)).metadata()).pages || 1,
        1,
      );
      assert.equal(
        processed.files.some((f) => f.role.startsWith('responsive')),
        false,
      );
      await assert.rejects(
        processAssetImage(
          source,
          join(root, format + '-edit'),
          ImageRecipeSchema.parse({ rotation: 90 }),
        ),
        /动图/,
      );
    }
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
test('image bounds and rotation-before-crop are enforced by actual child processing', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-image-boundary-'));
  try {
    const source = join(root, 'wide.png');
    await sharp({
      create: { width: 16385, height: 1, channels: 3, background: 'red' },
    })
      .png()
      .toFile(source);
    await assert.rejects(
      processAssetImage(
        source,
        join(root, 'wide'),
        ImageRecipeSchema.parse({}),
      ),
      /上限/,
    );
    const large = join(root, 'large.png');
    await sharp({
      create: { width: 8001, height: 5000, channels: 3, background: 'blue' },
    })
      .png()
      .toFile(large);
    await assert.rejects(
      processAssetImage(
        large,
        join(root, 'large'),
        ImageRecipeSchema.parse({}),
      ),
      /上限|解码/,
    );
    const oriented = join(root, 'oriented.jpg');
    await sharp({
      create: { width: 600, height: 400, channels: 3, background: 'orange' },
    })
      .jpeg()
      .withMetadata({ orientation: 6 })
      .toFile(oriented);
    const combined = await processAssetImage(
      oriented,
      join(root, 'oriented-rotated'),
      ImageRecipeSchema.parse({
        rotation: 90,
        crop: { left: 400, top: 0, width: 200, height: 400 },
      }),
    );
    assert.equal(combined.width, 200);
    assert.equal(combined.height, 400);
    const rotate = join(root, 'rotate.png');
    await sharp({
      create: { width: 40, height: 20, channels: 3, background: 'green' },
    })
      .png()
      .toFile(rotate);
    const result = await processAssetImage(
      rotate,
      join(root, 'rotate'),
      ImageRecipeSchema.parse({
        rotation: 90,
        crop: { left: 0, top: 20, width: 20, height: 20 },
      }),
    );
    assert.equal(result.width, 20);
    assert.equal(result.height, 20);
    await assert.rejects(
      processAssetImage(
        rotate,
        join(root, 'invalid'),
        ImageRecipeSchema.parse({
          rotation: 90,
          crop: { left: 20, top: 0, width: 20, height: 20 },
        }),
      ),
      /范围/,
    );
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
test('multi-part uploads resume across database reopen and expired uploads release quota', async () => {
  const f = await fixture();
  try {
    const bytes = Buffer.concat([
      Buffer.from('%PDF-1.7\n'),
      Buffer.alloc(ASSET_PART_BYTES + 100, 32),
      Buffer.from('\n%%EOF'),
    ]);
    const priorCommand = process.env.SEDGE_ASSET_CLAMSCAN,
      priorDb = process.env.SEDGE_ASSET_SCAN_DATABASE;
    process.env.SEDGE_ASSET_CLAMSCAN = '/usr/bin/true';
    process.env.SEDGE_ASSET_SCAN_DATABASE = f.root;
    try {
      const id = randomUUID(),
        input = {
          operationId: id,
          name: 'large.pdf',
          mime: 'application/pdf',
          size: bytes.length,
          sha256: hash(bytes),
        };
      const created = await createAssetUpload(f.db, f.actor, input);
      assert.equal(created.partCount, 2);
      const first = bytes.subarray(0, ASSET_PART_BYTES);
      await receiveAssetPart(
        f.db,
        f.actor,
        id,
        0,
        hash(first),
        new Blob([new Uint8Array(first)]).stream(),
      );
      const reopened = openDb(join(f.root, 'blog.sqlite'));
      try {
        assert.equal(
          assetUploadReceipt(reopened, resolveActor(reopened, 'owner'), id)
            .receivedParts.length,
          1,
        );
      } finally {
        reopened.close();
      }
      const second = bytes.subarray(ASSET_PART_BYTES);
      await receiveAssetPart(
        f.db,
        f.actor,
        id,
        1,
        hash(second),
        new Blob([new Uint8Array(second)]).stream(),
      );
      const completed = await completeAssetUpload(f.db, f.actor, id);
      assert.equal(completed.state, 'processing');
      const source = (
        f.db
          .prepare('SELECT path FROM asset_sources WHERE id=?')
          .get(completed.sourceId) as any
      ).path;
      assert.equal(
        hash(await readFile(join(assetRoot(f.db), source))),
        hash(bytes),
      );
      const expired = randomUUID();
      await createAssetUpload(f.db, f.actor, {
        ...input,
        operationId: expired,
      });
      await receiveAssetPart(
        f.db,
        f.actor,
        expired,
        0,
        hash(first),
        new Blob([new Uint8Array(first)]).stream(),
      );
      f.db
        .prepare(
          "UPDATE asset_uploads SET expires_at='2000-01-01T00:00:00.000Z' WHERE id=?",
        )
        .run(expired);
      await cleanupAssetUploads(f.db);
      assert.equal(
        assetUploadReceipt(f.db, f.actor, expired).state,
        'cancelled',
      );
      assert.equal(
        (
          f.db
            .prepare('SELECT count(*) n FROM asset_parts WHERE upload_id=?')
            .get(expired) as any
        ).n,
        0,
      );
      await assert.rejects(
        readFile(join(assetRoot(f.db), 'uploads', expired, 'part-0')),
        /ENOENT/,
      );
    } finally {
      if (priorCommand === undefined) delete process.env.SEDGE_ASSET_CLAMSCAN;
      else process.env.SEDGE_ASSET_CLAMSCAN = priorCommand;
      if (priorDb === undefined) delete process.env.SEDGE_ASSET_SCAN_DATABASE;
      else process.env.SEDGE_ASSET_SCAN_DATABASE = priorDb;
    }
  } finally {
    await f.close();
  }
});
test('cancelling account work during remote read prevents any subsequent write', async () => {
  const f = await fixture();
  try {
    const bytes = await sharp({
      create: { width: 30, height: 20, channels: 3, background: 'red' },
    })
      .png()
      .toBuffer();
    const receipt = await upload(f, bytes);
    const storage = {
      ...f.storage,
      async inspect() {
        cancelAccountAssetWork(f.db, f.actor.accountId);
        return false;
      },
    };
    await runAssetJob(f.db, { storage });
    assert.equal(f.writes(), 0);
    assert.equal(getAssetJob(f.db, f.actor, receipt.jobId!).state, 'failed');
  } finally {
    await f.close();
  }
});
test('session revocation during body streaming cannot commit a part', async () => {
  const f = await fixture();
  try {
    const session = newSession(f.db, 'owner'),
      actor = requestActor(f.db, session),
      bytes = await sharp({
        create: { width: 8, height: 8, channels: 3, background: 'white' },
      })
        .png()
        .toBuffer(),
      id = randomUUID();
    await createAssetUpload(f.db, actor, {
      operationId: id,
      name: 'small.png',
      mime: 'image/png',
      size: bytes.length,
      sha256: hash(bytes),
    });
    const body = new ReadableStream<Uint8Array>({
      pull(controller) {
        f.db
          .prepare('DELETE FROM sessions WHERE token_hash=?')
          .run(session.tokenHash);
        controller.enqueue(new Uint8Array(bytes));
        controller.close();
      },
    });
    await assert.rejects(
      receiveAssetPart(f.db, actor, id, 0, hash(bytes), body),
      /会话/,
    );
    assert.equal(
      (
        f.db
          .prepare('SELECT count(*) n FROM asset_parts WHERE upload_id=?')
          .get(id) as any
      ).n,
      0,
    );
    assert.equal(
      (f.db.prepare('SELECT count(*) n FROM asset_part_leases').get() as any).n,
      0,
    );
  } finally {
    await f.close();
  }
});
test('same part cannot be received concurrently, and metadata edits stay consistent with legacy batch manager', async () => {
  const f = await fixture();
  try {
    const bytes = await sharp({
        create: { width: 80, height: 40, channels: 3, background: 'red' },
      })
        .png()
        .toBuffer(),
      id = randomUUID();
    await createAssetUpload(f.db, f.actor, {
      operationId: id,
      name: 'image.png',
      mime: 'image/png',
      size: bytes.length,
      sha256: hash(bytes),
    });
    let control: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        control = c;
      },
    });
    const first = receiveAssetPart(f.db, f.actor, id, 0, hash(bytes), body);
    await assert.rejects(
      receiveAssetPart(
        f.db,
        f.actor,
        id,
        0,
        hash(bytes),
        new Blob([new Uint8Array(bytes)]).stream(),
      ),
      /正在接收/,
    );
    control!.enqueue(new Uint8Array(bytes));
    control!.close();
    await first;
    const receipt = await completeAssetUpload(f.db, f.actor, id);
    await runAssetJob(f.db, { storage: f.storage });
    let asset = getAsset(f.db, f.actor, receipt.sourceId!);
    assert.equal(asset.versions[0]!.jobId, receipt.jobId);
    const mediaId = asset.versions[0]!.mediaId!;
    asset = patchAsset(f.db, f.actor, asset.id, {
      baseRevision: asset.revision,
      alt: '写作说明',
      group: '旅行',
    });
    let media = getMedia(f.db, mediaId);
    assert.equal(media.alt, '写作说明');
    batchMedia(
      f.db,
      {
        action: 'archive',
        selections: [{ id: media.id, revision: media.revision }],
      },
      f.actor,
    );
    asset = getAsset(f.db, f.actor, asset.id);
    assert.equal(asset.archived, true);
    patchAsset(f.db, f.actor, asset.id, {
      baseRevision: asset.revision,
      archived: false,
    });
    media = getMedia(f.db, mediaId);
    assert.equal(media.archivedAt, null);
  } finally {
    await f.close();
  }
});
test('full backup restores exact private sources and every immutable output, cancels unfinished jobs and excludes keyring', async () => {
  const f = await fixture(),
    priorKeyring = process.env.SEDGE_SECURITY_KEYRING_FILE;
  const marker = 'asset-backup-keyring-should-stay-outside';
  try {
    const keyring = join(f.root, 'security-keyring.json');
    await writeFile(
      keyring,
      JSON.stringify({
        active: marker,
        keys: { [marker]: Buffer.alloc(32, 7).toString('base64') },
      }),
    );
    process.env.SEDGE_SECURITY_KEYRING_FILE = keyring;
    const bytes = await sharp({
        create: {
          width: 1024,
          height: 720,
          channels: 4,
          background: { r: 20, g: 50, b: 100, alpha: 0.5 },
        },
      })
        .png()
        .toBuffer(),
      receipt = await upload(f, bytes);
    await runAssetJob(f.db, { storage: f.storage });
    const asset = getAsset(f.db, f.actor, receipt.sourceId!);
    createAssetVersion(f.db, f.actor, asset.id, {
      operationId: randomUUID(),
      recipe: { widths: [480], rotation: 90 },
    });
    await runAssetJob(f.db, { storage: f.storage });
    const pending = createAssetVersion(f.db, f.actor, asset.id, {
      operationId: randomUUID(),
      recipe: { widths: [960], quality: 75 },
    });
    f.db
      .prepare(
        "UPDATE asset_jobs SET state='scanning',lease_owner='interrupted',lease_until=? WHERE id=?",
      )
      .run(Date.now() + 120000, pending.jobId);
    f.db
      .prepare("UPDATE asset_versions SET state='scanning' WHERE id=?")
      .run(pending.versionId);
    const pendingUpload = randomUUID();
    await createAssetUpload(f.db, f.actor, {
      operationId: pendingUpload,
      name: 'uncompleted.png',
      mime: 'image/png',
      size: bytes.length,
      sha256: hash(bytes),
    });
    await receiveAssetPart(
      f.db,
      f.actor,
      pendingUpload,
      0,
      hash(bytes),
      new Blob([new Uint8Array(bytes)]).stream(),
    );
    const expected = assetBackupFiles(f.db).map((v) => ({ ...v }));
    const { createFullBackup, restoreFullBackup } =
      await import('../apps/server/src/archive.ts');
    const backup = await createFullBackup(f.db, f.root, {
      getMedia: async () => {
        throw Error(
          'Registered image backups must use local exact output bytes',
        );
      },
    });
    const destination = join(f.root, 'restored');
    await restoreFullBackup(
      join(f.root, 'backups', backup.id + '.tar.gz'),
      destination,
    );
    const manifest = JSON.parse(
      await readFile(join(destination, 'manifest.json'), 'utf8'),
    );
    assert.equal(
      manifest.files.filter((v: any) => v.path.startsWith('assets/')).length,
      expected.length,
    );
    assert.ok(!JSON.stringify(manifest).includes(marker));
    assert.ok(!manifest.files.some((v: any) => v.path.includes('keyring')));
    await assert.rejects(
      readFile(join(destination, 'security-keyring.json')),
      /ENOENT/,
    );
    const restored = openDb(join(destination, 'blog.sqlite'));
    try {
      await verifyAssetBackupFiles(restored, assetRoot(restored));
      for (const file of expected) {
        const content = await readFile(join(assetRoot(restored), file.path));
        assert.equal(content.length, file.size);
        assert.equal(hash(content), file.sha256);
      }
      assert.equal(assetMediaManifest(restored).images.length, 2);
      assert.equal(
        (
          restored
            .prepare(
              "SELECT count(*) n FROM asset_jobs WHERE state IN ('processing','scanning','uploading')",
            )
            .get() as any
        ).n,
        0,
      );
      assert.equal(
        (
          restored
            .prepare('SELECT state FROM asset_jobs WHERE id=?')
            .get(pending.jobId) as any
        ).state,
        'cancelled',
      );
      assert.equal(
        (
          restored
            .prepare('SELECT state FROM asset_uploads WHERE id=?')
            .get(pendingUpload) as any
        ).state,
        'cancelled',
      );
      assert.equal(await runAssetJob(restored, { storage: f.storage }), false);
      assert.ok(
        !(await readFile(join(destination, 'blog.sqlite'))).includes(
          Buffer.from(marker),
        ),
      );
    } finally {
      restored.close();
    }
  } finally {
    if (priorKeyring === undefined)
      delete process.env.SEDGE_SECURITY_KEYRING_FILE;
    else process.env.SEDGE_SECURITY_KEYRING_FILE = priorKeyring;
    await f.close();
  }
});
test('attachment capability stays disabled for empty signatures and accepts configured custom signature files', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sedge-signature-caps-')),
    command = process.env.SEDGE_ASSET_CLAMSCAN,
    database = process.env.SEDGE_ASSET_SCAN_DATABASE;
  process.env.SEDGE_ASSET_CLAMSCAN = '/usr/bin/true';
  process.env.SEDGE_ASSET_SCAN_DATABASE = root;
  try {
    assert.equal((await assetCapabilities()).attachments, false);
    await writeFile(join(root, 'main.cvd'), '');
    assert.equal((await assetCapabilities()).scannerConfigured, false);
    await writeFile(
      join(root, 'acceptance.ndb'),
      'SyntheticFixture:0:*:414243444546',
    );
    assert.equal((await assetCapabilities()).attachments, true);
    assert.equal(
      (await scanAsset(join(root, 'acceptance.ndb'))).state,
      'unavailable',
    );
  } finally {
    if (command === undefined) delete process.env.SEDGE_ASSET_CLAMSCAN;
    else process.env.SEDGE_ASSET_CLAMSCAN = command;
    if (database === undefined) delete process.env.SEDGE_ASSET_SCAN_DATABASE;
    else process.env.SEDGE_ASSET_SCAN_DATABASE = database;
    await rm(root, { recursive: true, force: true });
  }
});

async function legacyRow(
  db: ReturnType<typeof openDb>,
  accountId: string,
  name: string,
  stamp: string,
  archived = false,
) {
  const id = randomUUID(),
    url = `https://legacy.invalid/${name}`;
  db.prepare('INSERT INTO media VALUES(?,?,?,?,?,?,?,?,?)').run(
    id,
    `legacy/${name}`,
    url,
    url,
    name,
    'image/png',
    4,
    'd'.repeat(64),
    stamp,
  );
  db.prepare('INSERT INTO media_details VALUES(?,?,?,?,1,?)').run(
    id,
    '',
    '',
    archived ? stamp : null,
    stamp,
  );
  db.prepare('INSERT INTO media_ownership VALUES(?,?,0)').run(id, accountId);
  return id;
}
test('素材列表在 SQL 层过滤分页，合并顺序与总数和逐条读取一致', async () => {
  const f = await fixture();
  try {
    const base = Date.parse('2026-03-01T00:00:00.000Z');
    const ids: string[] = [];
    for (let i = 0; i < 3; i++) {
      const bytes = await sharp({
        create: { width: 8 + i, height: 8, channels: 3, background: '#224466' },
      })
        .png()
        .toBuffer();
      const receipt = await upload(f, bytes, `asset-${i}.png`, 'image/png');
      f.db
        .prepare(
          'UPDATE asset_sources SET created_at=?,name=?,alt=?,group_name=? WHERE id=?',
        )
        .run(
          new Date(base + i * 1000).toISOString(),
          `照片 ${i}`,
          i === 1 ? '海边' : '',
          i === 2 ? '旅行' : '',
          receipt.sourceId,
        );
      await runAssetJob(f.db, { storage: f.storage });
      ids.push(receipt.sourceId!);
    }
    const legacy = [
      await legacyRow(
        f.db,
        f.actor.accountId,
        'old-a.png',
        new Date(base + 10_000).toISOString(),
      ),
      await legacyRow(
        f.db,
        f.actor.accountId,
        'old-b.png',
        new Date(base + 11_000).toISOString(),
        true,
      ),
    ];
    const collect = async (input: Record<string, string> = {}) => {
      const all: string[] = [];
      let page = 1,
        total: number,
        totalPages: number;
      for (;;) {
        const result = await listAssets(f.db, f.actor, {
          page: String(page),
          pageSize: '2',
          ...input,
        });
        total = result.total;
        totalPages = result.totalPages;
        all.push(...result.items.map((item) => item.id));
        if (page >= totalPages) break;
        page++;
      }
      return { all, total, totalPages };
    };
    const paged = await collect();
    // New assets stay ahead of legacy media; media already claimed by a ready
    // asset version never appears twice.
    assert.deepEqual(paged.all, [ids[2], ids[1], ids[0], legacy[0]]);
    assert.equal(paged.total, 4);
    assert.equal(paged.totalPages, 2);
    const single = await listAssets(f.db, f.actor, { pageSize: '100' });
    assert.equal(single.items.length, 4);
    assert.equal(single.total, 4);
    // Every hydrated page item keeps the same shape as a direct read.
    const first = single.items.find((item) => item.id === ids[1])!;
    assert.deepEqual(first, getAsset(f.db, f.actor, ids[1]));
    assert.deepEqual((await collect({ q: '海边' })).all, [ids[1]]);
    assert.deepEqual((await collect({ q: '旅行' })).all, [ids[2]]);
    assert.deepEqual((await collect({ q: 'old' })).all, [legacy[0]]);
    assert.deepEqual((await collect({ state: 'archived' })).all, [legacy[1]]);
    assert.equal((await collect({ kind: 'image' })).total, 4);
    assert.equal((await collect({ kind: 'pdf,audio' })).total, 0);
    // The version filter narrows the asset side only; legacy media is listed by
    // its own rules, exactly as before.
    assert.deepEqual(
      (
        await collect({
          versionId: getAsset(f.db, f.actor, ids[2]!).versions[0]!.id,
        })
      ).all,
      [ids[2], legacy[0]],
    );
    assert.deepEqual((await collect({ versionId: randomUUID() })).all, [
      legacy[0],
    ]);
  } finally {
    await f.close();
  }
});
test('素材列表只返回本人或共享素材，未归档与归档互斥', async () => {
  const f = await fixture();
  try {
    f.db.prepare('INSERT INTO admins VALUES(?,?)').run('writer', 'unused');
    initAuthorization(f.db);
    const writerId = (
      f.db
        .prepare("SELECT id FROM account_ids WHERE username='writer'")
        .get() as any
    ).id;
    f.db
      .prepare("UPDATE account_profiles SET role='author' WHERE account_id=?")
      .run(writerId);
    const writer = resolveActor(f.db, 'writer');
    const make = async (name: string) => {
      const bytes = await sharp({
        create: { width: 6, height: 6, channels: 3, background: '#556677' },
      })
        .png()
        .toBuffer();
      const receipt = await upload(f, bytes, name, 'image/png');
      await runAssetJob(f.db, { storage: f.storage });
      return receipt.sourceId!;
    };
    const privateId = await make('private.png'),
      sharedId = await make('shared.png');
    shareAsset(f.db, f.actor, sharedId, {
      baseRevision: getAsset(f.db, f.actor, sharedId).revision,
      shared: true,
    });
    const writerLegacy = await legacyRow(
      f.db,
      writer.accountId,
      'writer-only.png',
      new Date().toISOString(),
    );
    // The author sees the shared asset and its own legacy media, never the
    // private asset of the owner.
    assert.deepEqual(
      (await listAssets(f.db, writer)).items.map((item) => item.id),
      [sharedId, writerLegacy],
    );
    assert.equal((await listAssets(f.db, f.actor)).total, 3);
    patchAsset(f.db, f.actor, sharedId, {
      baseRevision: getAsset(f.db, f.actor, sharedId).revision,
      archived: true,
    });
    const writerView = await listAssets(f.db, writer);
    assert.deepEqual(
      writerView.items.map((item) => item.id),
      [writerLegacy],
    );
    assert.equal(writerView.total, 1);
    assert.deepEqual(
      (await listAssets(f.db, f.actor, { state: 'archived' })).items.map(
        (item) => item.id,
      ),
      [sharedId],
    );
    assert.equal(
      (await listAssets(f.db, f.actor, { state: 'archived' })).items[0]!
        .canEdit,
      true,
    );
    assert.ok(!writerView.items.some((item) => item.id === privateId));
  } finally {
    await f.close();
  }
});
test('素材打包清单一次性读取版本文件，未核验的远端文件不进入产物', async () => {
  const f = await fixture();
  try {
    const ids: string[] = [];
    for (let i = 0; i < 3; i++) {
      const bytes = await sharp({
        create: {
          width: 200 + i,
          height: 150,
          channels: 3,
          background: '#778899',
        },
      })
        .png()
        .toBuffer();
      ids.push(
        (await upload(f, bytes, `batch-${i}.png`, 'image/png')).sourceId!,
      );
      await runAssetJob(f.db, { storage: f.storage });
    }
    createAssetVersion(f.db, f.actor, ids[1]!, {
      operationId: randomUUID(),
      recipe: { widths: [64], quality: 70 },
    });
    await runAssetJob(f.db, { storage: f.storage });
    const edited = getAsset(f.db, f.actor, ids[1]!);
    assert.equal(edited.versions.length, 2);
    const manifest = assetMediaManifest(f.db);
    assert.equal(manifest.images.length, 4);
    const packaged = manifest.images.find(
      (i) => i.versionId === edited.versions[0]!.id,
    )!;
    assert.deepEqual(
      packaged.variants.map((v) => [v.width, v.height, v.sha256]),
      edited.versions[0]!.variants.filter((v) =>
        v.role.startsWith('responsive-'),
      ).map((v) => [v.width, v.height, v.sha256]),
    );
    // An output that never reached its storage is neither published nor packaged.
    const unverified = edited.versions[0]!.variants.find(
      (v) => v.role === 'original',
    )!;
    f.db
      .prepare('UPDATE asset_files SET remote_verified=0 WHERE id=?')
      .run(unverified.id);
    const after = assetMediaManifest(f.db);
    assert.equal(after.images.length, 3);
    assert.ok(!JSON.stringify(after).includes(unverified.url!));
  } finally {
    await f.close();
  }
});

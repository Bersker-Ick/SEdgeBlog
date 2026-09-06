import test from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  mkdir,
  writeFile,
  readFile,
  rm,
  symlink,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import {
  mergeBundledAssets,
  publicBuildBundle,
  writeDeliveryHeaders,
} from '../packages/publisher/src/bundled-assets.ts';
import {
  preflightArtifact,
  inventory,
  sha256,
} from '../packages/publisher/src/index.ts';
import { validateArtifactFiles } from '../packages/theme-tools/src/build.ts';
import type { ContentBundle } from '../packages/contracts/src/index.ts';

async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-storage-publisher-'));
  const assets = join(root, 'assets'),
    dist = join(root, 'dist');
  await mkdir(join(assets, 'versions/v1'), { recursive: true });
  await mkdir(dist);
  const body = Buffer.from('immutable checked media');
  const file = {
    path: '/_media/v1/f1.mp4',
    sourcePath: 'versions/v1/f1.mp4',
    sha256: sha256(body),
    size: body.length,
    mime: 'video/mp4',
    sourceId: 'a1',
    versionId: 'v1',
    fileId: 'f1',
  };
  await writeFile(join(assets, file.sourcePath), body);
  return {
    root,
    assets,
    dist,
    body,
    file,
    close: () => rm(root, { recursive: true, force: true }),
  };
}
test('可信合并只复制冻结白名单并校验大小摘要；构建输入去除私有来源', async () => {
  const f = await fixture();
  try {
    await writeFile(join(f.assets, 'unselected.pdf'), 'private');
    const bundle = { localAssets: [f.file] } as ContentBundle;
    assert.equal(
      publicBuildBundle(bundle).localAssets?.[0].sourcePath,
      undefined,
    );
    assert.equal(bundle.localAssets?.[0].sourcePath, f.file.sourcePath);
    await mergeBundledAssets(f.dist, [f.file, f.file], f.assets);
    assert.deepEqual(await readFile(join(f.dist, '_media/v1/f1.mp4')), f.body);
    assert.deepEqual(
      (await inventory(f.dist)).map((f) => f.path),
      ['_media/v1/f1.mp4'],
    );
    await assert.rejects(() => mergeBundledAssets(f.dist, [f.file]), /目录/);
  } finally {
    await f.close();
  }
});
test('来源穿越、符号链接、摘要变化与目标冲突拒绝进入发布包', async () => {
  for (const scenario of [
    'traversal',
    'symlink',
    'digest',
    'collision',
    'identity',
  ]) {
    const f = await fixture();
    try {
      if (scenario === 'traversal') f.file.sourcePath = 'versions/../../secret';
      if (scenario === 'symlink') {
        await rm(join(f.assets, f.file.sourcePath));
        await symlink('/etc/hosts', join(f.assets, f.file.sourcePath));
      }
      if (scenario === 'digest') f.file.sha256 = '0'.repeat(64);
      if (scenario === 'collision') {
        await mkdir(join(f.dist, '_media/v1'), { recursive: true });
        await writeFile(join(f.dist, '_media/v1/f1.mp4'), 'theme');
      }
      if (scenario === 'identity') f.file.versionId = 'another';
      await assert.rejects(() =>
        mergeBundledAssets(f.dist, [f.file], f.assets),
      );
    } finally {
      await f.close();
    }
  }
});
test('主题不能占用媒体命名空间或平台响应头配置', () => {
  for (const name of [
    '_media/x.jpg',
    '_headers',
    '_redirects',
    '_worker.js',
    '_routes.json',
    'edgeone.json',
  ])
    assert.throws(
      () =>
        validateArtifactFiles(
          new Map([[name, Buffer.from('x')]]),
          {} as ContentBundle,
        ),
      /保留/,
    );
});
test('双平台响应头配置含 MIME、PDF 下载和安全头，规则数量有界', async () => {
  const f = await fixture();
  try {
    await writeDeliveryHeaders(f.dist);
    const cf = await readFile(join(f.dist, '_headers'), 'utf8');
    assert.match(cf, /_media\/\*\.pdf/);
    assert.match(cf, /attachment; filename="document.pdf"/);
    assert.match(cf, /video\/mp4/);
    const blocks = cf.trim().split('\n\n'),
      sources = blocks.map((block) => block.split('\n')[0]);
    assert.equal(new Set(sources).size, sources.length);
    const pdfBlock = blocks.find((block) =>
      block.startsWith('/_media/*.pdf\n'),
    )!;
    assert.match(pdfBlock, /Content-Disposition: attachment;/);
    assert.match(
      pdfBlock,
      /Content-Security-Policy: default-src 'none'; sandbox/,
    );
    assert.match(pdfBlock, /Content-Type: application\/pdf/);

    const eo = JSON.parse(await readFile(join(f.dist, 'edgeone.json'), 'utf8'));
    assert.ok(eo.headers.flatMap((x: any) => x.headers).length <= 30);
    assert.ok(
      eo.headers.every((r: any) => (r.source.match(/\*/g) || []).length === 1),
    );
    assert.ok(
      eo.headers.some((r: any) =>
        r.headers.some(
          (h: any) =>
            h.key === 'X-Content-Type-Options' && h.value === 'nosniff',
        ),
      ),
    );
  } finally {
    await f.close();
  }
});
test('容量预检覆盖完整产物，EO未知余量可确认且指纹仅随产物或政策变化', async () => {
  const f = await fixture();
  try {
    await mergeBundledAssets(f.dist, [f.file], f.assets);
    await writeFile(join(f.dist, 'index.html'), 'html');
    await writeDeliveryHeaders(f.dist);
    async function freeze() {
      const files = await inventory(f.dist);
      await writeFile(
        f.dist + '.manifest.json',
        JSON.stringify({
          releaseId: 'r1',
          files,
          sha256: sha256(JSON.stringify(files)),
        }),
      );
      return files;
    }
    const files = await freeze();
    const targets = [
      {
        id: 'cf',
        provider: 'cloudflare-pages' as const,
        projectName: 'test',
        environment: 'preview' as const,
      },
      {
        id: 'eo',
        provider: 'edgeone' as const,
        projectName: 'test',
        environment: 'preview' as const,
      },
    ];
    const a = await preflightArtifact(f.dist, targets),
      b = await preflightArtifact(f.dist, targets);
    assert.equal(a[0].fileCount, files.length);
    assert.equal(
      a[0].totalBytes,
      files.reduce((n, f) => n + f.bytes, 0),
    );
    assert.equal(a[0].needsAcknowledgement, true);
    assert.ok(
      a[0].issues.some(
        (issue) => issue.code === 'PROVIDER_MEDIA_RANGE_UNAVAILABLE',
      ),
    );
    assert.equal(a[1].needsAcknowledgement, true);
    assert.equal(a[1].blocked, false);
    assert.equal(a[1].fingerprint, b[1].fingerprint);
    await writeFile(join(f.dist, 'index.html'), 'changed');
    await freeze();
    assert.notEqual(
      (await preflightArtifact(f.dist, targets))[1].fingerprint,
      a[1].fingerprint,
    );
    // EO decimal limit is stricter than the local/CF 25 MiB budget.
    await writeFile(join(f.dist, 'large.mp4'), Buffer.alloc(25_000_001));
    await freeze();
    const large = await preflightArtifact(f.dist, targets);
    assert.equal(large[0].blocked, false);
    assert.equal(large[1].blocked, true);
    assert.ok(
      large[1].issues.some(
        (i) => i.code === 'PROVIDER_FILE_BYTES' && i.path === 'large.mp4',
      ),
    );
  } finally {
    await f.close();
  }
});

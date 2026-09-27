import test from 'node:test';
import assert from 'node:assert/strict';
import { renderContent } from '../packages/render/src/index.ts';
import type { AssetMediaManifest } from '../packages/contracts/src/assets.ts';

const siteUrl = 'https://blog.example.com';
const manifest = (
  variants: { url: string; width: number }[],
  width = 1600,
  height = 900,
): AssetMediaManifest => ({
  schemaVersion: 1,
  images: [
    {
      mediaId: 'media-a',
      sourceId: 'source-a',
      versionId: 'version-a',
      url: `${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000.png`,
      originalUrl: '',
      width,
      height,
      variants: variants.map((variant) => ({
        ...variant,
        height: Math.round((variant.width / width) * height),
        mime: 'image/webp',
        sha256: 'a'.repeat(64),
      })),
    },
  ],
  attachments: [],
});
const body = `## 媒体标题

![图](${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000.png)`;

test('相同输入命中缓存并返回等价副本', async () => {
  const input = {
    mediaManifest: manifest([
      {
        url: `${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000-480.webp`,
        width: 480,
      },
      {
        url: `${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000-960.webp`,
        width: 960,
      },
    ]),
    siteUrl,
  };
  const heavy = `## 媒体标题\n\n\`\`\`ts\nconst answer = 42;\n\`\`\`\n\n${'正文段落。'.repeat(500)}\n\n![图](${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000.png)`;
  const started = process.hrtime.bigint();
  const first = await renderContent('markdown', heavy, input);
  const cold = Number(process.hrtime.bigint() - started) / 1e6;
  const repeated = process.hrtime.bigint();
  const second = await renderContent('markdown', heavy, input);
  const warm = Number(process.hrtime.bigint() - repeated) / 1e6;
  assert.deepEqual(second, first);
  // A cached lookup must not repeat parsing and highlighting.
  assert.ok(warm * 4 < cold, `cold=${cold}ms warm=${warm}ms`);
  // Callers get their own copy; a mutated result must not poison later renders.
  second.toc[0]!.id = 'mutated';
  second.warnings.push('mutated');
  const third = await renderContent('markdown', heavy, input);
  assert.deepEqual(third, first);
  assert.notEqual(third, first);
});

test('正文、媒体清单或站点地址变化后重新渲染', async () => {
  const base = manifest([
    {
      url: `${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000-480.webp`,
      width: 480,
    },
  ]);
  const first = await renderContent('markdown', body, {
    mediaManifest: base,
    siteUrl,
  });
  assert.match(first.html, /-480\.webp 480w/);
  const repeated = await renderContent('markdown', body, {
    mediaManifest: base,
    siteUrl,
  });
  assert.equal(repeated.html, first.html);
  // Same manifest, changed dimensions: the cached srcset must not be reused.
  const resized = await renderContent('markdown', body, {
    mediaManifest: {
      ...base,
      images: [{ ...base.images[0]!, width: 800, height: 600 }],
    },
    siteUrl,
  });
  assert.notEqual(resized.html, first.html);
  assert.match(resized.html, /width="800"/);
  assert.match(resized.html, /height="600"/);
  // A new variant width changes the responsive candidates.
  const variants = await renderContent('markdown', body, {
    mediaManifest: manifest(
      [
        {
          url: `${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000-1600.webp`,
          width: 1600,
        },
      ],
      1600,
      900,
    ),
    siteUrl,
  });
  assert.match(variants.html, /-1600\.webp 1600w/);
  // The site URL decides whether a bundled reference resolves to this site, so
  // a different site address must not reuse the cached match.
  const queried: AssetMediaManifest = {
    ...base,
    images: [
      {
        ...base.images[0]!,
        url: `${base.images[0]!.url}?v=1#view`,
      },
    ],
  };
  assert.match(
    (await renderContent('markdown', body, { mediaManifest: queried, siteUrl }))
      .html,
    /srcset=/,
  );
  const other = await renderContent('markdown', body, {
    mediaManifest: queried,
    siteUrl: 'https://other.example.com',
  });
  assert.doesNotMatch(other.html, /srcset=/);
  // A changed body never reuses another body result.
  const edited = await renderContent('markdown', `${body}\n\n新增段落`, {
    mediaManifest: base,
    siteUrl,
  });
  assert.match(edited.html, /新增段落/);
  assert.notEqual(edited.html, first.html);
  const restored = await renderContent('markdown', body, {
    mediaManifest: base,
    siteUrl,
  });
  assert.equal(restored.html, first.html);
});

test('缓存有界：超出上限的旧条目被淘汰且结果不变', async () => {
  const bodies = Array.from(
    { length: 64 },
    (_, index) => `## 标题 ${index}\n\n段落 ${index}`,
  );
  const rendered: string[] = [];
  for (const value of bodies)
    rendered.push((await renderContent('markdown', value)).html);
  for (const [index, value] of bodies.entries())
    assert.equal(
      (await renderContent('markdown', value)).html,
      rendered[index],
    );
  // A body far larger than the byte budget is rendered correctly but not kept.
  const huge = `${'长段落 '.repeat(200_000)}\n\n![图](${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000.png)`;
  const options = {
    mediaManifest: manifest([
      {
        url: `${siteUrl}/_media/00000000-0000-0000-0000-000000000000/00000000-0000-0000-0000-000000000000-480.webp`,
        width: 480,
      },
    ]),
    siteUrl,
  };
  const first = await renderContent('markdown', huge, options);
  assert.match(first.html, /srcset=/);
  assert.deepEqual(await renderContent('markdown', huge, options), first);
});

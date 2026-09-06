import { createReadStream, createWriteStream } from 'node:fs';
import { lstat, mkdir, realpath, writeFile } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { dirname, join, resolve, sep } from 'node:path';
import { Transform } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import type { ContentBundle } from '../../contracts/src/index.ts';
import type { BundledAssetFile } from '../../contracts/src/storage.ts';
import { ARTIFACT_LIMITS } from '../../theme-tools/src/zip.ts';
import { DeploymentError } from './build.ts';

const mimeExtensions: Record<string, string> = {
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  png: 'image/png',
  webp: 'image/webp',
  gif: 'image/gif',
  avif: 'image/avif',
  mp3: 'audio/mpeg',
  m4a: 'audio/mp4',
  ogg: 'audio/ogg',
  oga: 'audio/ogg',
  opus: 'audio/ogg',
  wav: 'audio/wav',
  mp4: 'video/mp4',
  webm: 'video/webm',
  pdf: 'application/pdf',
};
export function publicBuildBundle(bundle: ContentBundle): ContentBundle {
  return {
    ...bundle,
    ...(bundle.localAssets
      ? {
          localAssets: bundle.localAssets.map(
            ({ sourcePath: _private, ...file }) => file,
          ),
        }
      : {}),
  };
}
export function bundledAssetPath(file: BundledAssetFile) {
  const path = file.path.replace(/^\//, '');
  const match =
    /^_media\/([A-Za-z0-9_-]{1,100})\/(pdf\/)?([A-Za-z0-9_-]{1,100})\.([a-z0-9]+)$/.exec(
      path,
    );
  if (
    !match ||
    match[1] !== file.versionId ||
    match[3] !== file.fileId ||
    (match[4] === 'pdf') !== !!match[2] ||
    mimeExtensions[match[4]] !== file.mime ||
    !/^[a-f0-9]{64}$/.test(file.sha256) ||
    !Number.isSafeInteger(file.size) ||
    file.size < 0
  )
    throw new DeploymentError(
      'BUNDLED_ASSET_INVALID',
      '随站素材清单无效，请重新检查素材版本',
    );
  return path;
}
export async function mergeBundledAssets(
  directory: string,
  files: BundledAssetFile[] = [],
  assetRoot?: string,
) {
  if (!files.length) return;
  if (!assetRoot)
    throw new DeploymentError('BUNDLED_ASSET_ROOT', '随站素材存储目录未配置');
  const root = await realpath(assetRoot);
  const unique = new Map<string, BundledAssetFile>();
  const folded = new Map<string, string>();
  let bytes = 0;
  for (const file of files) {
    const path = bundledAssetPath(file),
      prior = unique.get(path);
    if (
      folded.has(path.toLowerCase()) &&
      folded.get(path.toLowerCase()) !== path
    )
      throw new DeploymentError(
        'BUNDLED_ASSET_CONFLICT',
        '随站素材路径存在大小写冲突',
      );
    folded.set(path.toLowerCase(), path);
    if (prior && JSON.stringify(prior) !== JSON.stringify(file))
      throw new DeploymentError(
        'BUNDLED_ASSET_CONFLICT',
        '随站素材路径对应不同版本',
      );
    if (!prior) {
      unique.set(path, file);
      bytes += file.size;
    }
    if (
      file.size > ARTIFACT_LIMITS.file ||
      bytes > ARTIFACT_LIMITS.expanded ||
      unique.size > ARTIFACT_LIMITS.count
    )
      throw new DeploymentError(
        'BUNDLED_ASSET_SIZE',
        '随站素材超过当前部署包处理预算，请转存到对象存储',
      );
  }
  for (const [path, file] of unique) {
    if (
      !file.sourcePath ||
      !/^versions\/[A-Za-z0-9_./-]+$/.test(file.sourcePath) ||
      file.sourcePath.split('/').some((p) => !p || p === '.' || p === '..')
    )
      throw new DeploymentError('BUNDLED_ASSET_SOURCE', '随站素材来源路径无效');
    let cursor = root;
    for (const component of file.sourcePath.split('/')) {
      cursor = join(cursor, component);
      if ((await lstat(cursor)).isSymbolicLink())
        throw new DeploymentError(
          'BUNDLED_ASSET_SOURCE',
          '随站素材来源不能包含符号链接',
        );
    }
    const source = await realpath(cursor),
      info = await lstat(source);
    if (
      !source.startsWith(root + sep) ||
      !info.isFile() ||
      info.size !== file.size
    )
      throw new DeploymentError(
        'BUNDLED_ASSET_CHANGED',
        '随站素材文件已改变，请检查保存的版本',
      );
    const destination = resolve(directory, path);
    await mkdir(dirname(destination), { recursive: true, mode: 0o700 });
    let count = 0;
    const hash = createHash('sha256');
    await pipeline(
      createReadStream(source),
      new Transform({
        transform(chunk, _encoding, done) {
          count += chunk.length;
          if (count > file.size)
            return done(
              new DeploymentError(
                'BUNDLED_ASSET_CHANGED',
                '随站素材大小已改变',
              ),
            );
          hash.update(chunk);
          done(null, chunk);
        },
      }),
      createWriteStream(destination, { flags: 'wx', mode: 0o600 }),
    );
    if (count !== file.size || hash.digest('hex') !== file.sha256)
      throw new DeploymentError(
        'BUNDLED_ASSET_CHANGED',
        '随站素材摘要不匹配，请检查保存的版本',
      );
  }
}
/** Platform-owned policy files are generated after the theme has exited. */
export async function writeDeliveryHeaders(directory: string) {
  const rules = [
    {
      source: '/*',
      headers: [
        { key: 'X-Content-Type-Options', value: 'nosniff' },
        { key: 'Referrer-Policy', value: 'strict-origin-when-cross-origin' },
        { key: 'X-Frame-Options', value: 'DENY' },
      ],
    },
    {
      source: '/_media/*',
      headers: [
        { key: 'Cache-Control', value: 'public, max-age=31536000, immutable' },
      ],
    },
    {
      source: '/_media/*.pdf',
      headers: [
        {
          key: 'Content-Disposition',
          value: 'attachment; filename="document.pdf"',
        },
        {
          key: 'Content-Security-Policy',
          value: "default-src 'none'; sandbox",
        },
      ],
    },
    ...Object.entries(mimeExtensions).map(([ext, value]) => ({
      source: `/_media/*.${ext}`,
      headers: [{ key: 'Content-Type', value }],
    })),
  ];
  // Cloudflare parses rules into a path-keyed map; repeating a source would
  // overwrite its earlier block (notably the PDF disposition and CSP).
  const combined = [
    ...new Map(
      rules.map((rule) => [
        rule.source,
        {
          source: rule.source,
          headers: rules
            .filter((other) => other.source === rule.source)
            .flatMap((other) => other.headers),
        },
      ]),
    ).values(),
  ];
  // These two files belong to the trusted publisher. Theme-provided configuration
  // is rejected during output validation, so it cannot weaken this policy.
  await writeFile(
    join(directory, '_headers'),
    combined
      .map(
        (rule) =>
          `${rule.source}\n${rule.headers.map((h) => `  ${h.key}: ${h.value}`).join('\n')}`,
      )
      .join('\n\n') + '\n',
  );
  await writeFile(
    join(directory, 'edgeone.json'),
    JSON.stringify({ headers: combined }, null, 2) + '\n',
  );
}

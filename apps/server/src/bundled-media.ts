import { bodyMediaReferences } from '../../../packages/render/src/media-references.ts';
export { bodyMediaReferences } from '../../../packages/render/src/media-references.ts';
import {
  bundledMediaReferencePath,
  type ContentBundle,
  type BundledAssetFile,
} from '@sedge/contracts';
import type { Db } from './db.ts';
import { assertAssetScanAccepted, assetMediaManifest } from './assets.ts';
import { fail } from './errors.ts';

export function freezeBundleMedia(db: Db, bundle: ContentBundle) {
  const urls = new Set<string>();
  const reference = (value: string) => {
    const local = bundledMediaReferencePath(value, bundle.settings.siteUrl);
    if (local) return local;
    try {
      const url = new URL(value);
      url.search = '';
      url.hash = '';
      return url.toString();
    } catch {
      return value;
    }
  };
  const structured = (value: unknown) => {
    if (typeof value === 'string') {
      if (
        bundledMediaReferencePath(value, bundle.settings.siteUrl) ||
        /^https?:\/\//.test(value)
      )
        urls.add(reference(value));
    } else if (Array.isArray(value)) value.forEach(structured);
    else if (value && typeof value === 'object')
      Object.values(value).forEach(structured);
  };
  for (const content of bundle.contents) {
    for (const url of bodyMediaReferences(content.format, content.body))
      urls.add(reference(url));
    const { body, ...fields } = content;
    structured(fields);
  }
  structured(bundle.settings);
  structured(bundle.theme?.options);
  structured(bundle.extensions);
  for (const file of db
    .prepare(
      "SELECT f.url FROM asset_files f JOIN asset_versions v ON v.id=f.version_id JOIN asset_sources s ON s.id=v.source_id WHERE s.scan_state='rejected' AND f.url IS NOT NULL",
    )
    .all() as { url: string }[])
    if (urls.has(reference(file.url)))
      fail(
        422,
        'ASSET_SCAN_REJECTED',
        '内容引用的附件未通过检查，请移除或使用可信来源重新导出',
      );
  const all = assetMediaManifest(db);
  // Referencing an image variant retains its version's complete responsive set.
  let changed = true;
  const versions = new Set<string>();
  while (changed) {
    changed = false;
    for (const item of [...all.images, ...all.attachments]) {
      const candidates = [
        item.url,
        ...('variants' in item ? item.variants.map((v) => v.url) : []),
      ];
      if (
        !versions.has(item.versionId) &&
        candidates.some((url) => urls.has(reference(url)))
      ) {
        versions.add(item.versionId);
        candidates.forEach((url) => urls.add(reference(url)));
        if ('posterUrl' in item && item.posterUrl)
          urls.add(reference(item.posterUrl));
        changed = true;
      }
    }
  }
  const files: BundledAssetFile[] = [];
  for (const id of versions)
    for (const file of db
      .prepare(
        'SELECT f.*,v.source_id FROM asset_files f JOIN asset_versions v ON v.id=f.version_id WHERE f.version_id=? AND f.remote_verified=1',
      )
      .all(id) as any[]) {
      if (!file.url?.startsWith('/_media/')) continue;
      files.push({
        path: file.url.slice(1),
        sourcePath: file.path,
        sha256: file.sha256,
        size: file.size,
        mime: file.mime,
        sourceId: file.source_id,
        versionId: id,
        fileId: file.id,
      });
    }
  const known = new Set(files.map((f) => '/' + f.path));
  for (const url of urls)
    if (url.startsWith('/_media/') && !known.has(url))
      fail(
        409,
        'LOCAL_MEDIA_MISSING',
        '内容引用的本地素材尚未就绪或已丢失，请重新选择素材',
      );
  bundle.mediaManifest = {
    schemaVersion: 1,
    images: all.images.filter((i) => versions.has(i.versionId)),
    attachments: all.attachments.filter((i) => versions.has(i.versionId)),
  };
  bundle.localAssets = files.sort((a, b) => a.path.localeCompare(b.path));
}

export function assertBundleScanAccepted(db: Db, bundle: ContentBundle) {
  const sourceIds = new Set([
    ...(bundle.mediaManifest?.images ?? []).map((item) => item.sourceId),
    ...(bundle.mediaManifest?.attachments ?? []).map((item) => item.sourceId),
    ...(bundle.localAssets ?? []).map((item) => item.sourceId),
  ]);
  for (const sourceId of sourceIds) assertAssetScanAccepted(db, sourceId);
}

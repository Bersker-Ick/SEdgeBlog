import { unified } from 'unified';
import remarkParse from 'remark-parse';
import rehypeParse from 'rehype-parse';
import {
  bundledMediaReferencePath,
  type ContentBundle,
  type BundledAssetFile,
} from '@sedge/contracts';
import type { Db } from './db.ts';
import { assetMediaManifest } from './assets.ts';
import { fail } from './errors.ts';

// Parse only renderable media/link nodes; code examples and prose are not dependencies.
export function bodyMediaReferences(format: string, body: string): Set<string> {
  const urls = new Set<string>();
  const html = (value: string) => {
    const tree = unified().use(rehypeParse, { fragment: true }).parse(value);
    const visit = (n: any) => {
      if (n.type === 'element') {
        const fields: Record<string, string[]> = {
          img: ['src'],
          a: ['href'],
          video: ['src', 'poster'],
          audio: ['src'],
          source: ['src'],
        };
        for (const key of fields[n.tagName] || [])
          if (typeof n.properties?.[key] === 'string')
            urls.add(n.properties[key]);
      }
      for (const c of n.children || []) visit(c);
    };
    visit(tree);
  };
  if (format === 'html') html(body);
  else {
    const tree = unified().use(remarkParse).parse(body),
      definitions = new Map<string, string>(),
      references: string[] = [];
    const visit = (n: any) => {
      if (['image', 'link'].includes(n.type)) urls.add(n.url);
      if (n.type === 'definition') definitions.set(n.identifier, n.url);
      if (['imageReference', 'linkReference'].includes(n.type))
        references.push(n.identifier);
      if (n.type === 'html') html(n.value);
      for (const c of n.children || []) visit(c);
    };
    visit(tree);
    for (const id of references)
      if (definitions.has(id)) urls.add(definitions.get(id)!);
  }
  return urls;
}
export function freezeBundleMedia(db: Db, bundle: ContentBundle) {
  const urls = new Set<string>();
  const reference = (value: string) =>
    bundledMediaReferencePath(value, bundle.settings.siteUrl) ?? value;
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

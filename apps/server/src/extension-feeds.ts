import { XMLParser, XMLValidator } from 'fast-xml-parser';
import { z } from 'zod';
import {
  PublicUrlSchema,
  type FeedSource,
  type FeedEntry,
} from '@sedge/contracts';
import { type Db, uid, now, audit } from './db.ts';
import { hash } from './auth.ts';
import { requirePlugin, invalidateExtensionPreviews } from './extensions.ts';
import { fail } from './errors.ts';

export function listFeeds(db: Db): FeedSource[] {
  return db
    .prepare(
      'SELECT s.id,s.title,s.url,s.enabled,s.revision,s.last_fetched_at lastFetchedAt,s.next_fetch_at nextFetchAt,s.error,(SELECT count(*) FROM feed_entries e WHERE e.source_id=s.id) entryCount FROM feed_sources s ORDER BY s.title,s.id',
    )
    .all()
    .map((r: any) => ({ ...r, enabled: !!r.enabled }));
}
export function feedOf(db: Db, id: string) {
  const row = listFeeds(db).find((s) => s.id === id);
  return row || fail(404, 'FEED_NOT_FOUND', '订阅源不存在');
}
export function saveFeed(db: Db, raw: unknown, id?: string): FeedSource {
  requirePlugin(db, 'feeds');
  const input = z
    .object({
      baseRevision: z.number().int().positive().optional(),
      title: z.string().trim().min(1).max(200),
      url: PublicUrlSchema.refine(Boolean),
      enabled: z.boolean(),
    })
    .parse(raw);
  return db.transaction(() => {
    if (id) {
      const before = feedOf(db, id);
      if (input.baseRevision !== before.revision)
        fail(409, 'REVISION_CONFLICT', '订阅源已改变，请重新读取');
      db.prepare(
        'UPDATE feed_sources SET title=?,url=?,enabled=?,revision=revision+1,next_fetch_at=?,error=NULL WHERE id=?',
      ).run(input.title, input.url, Number(input.enabled), now(), id);
      if (input.url !== before.url)
        db.prepare('DELETE FROM feed_entries WHERE source_id=?').run(id);
    } else {
      id = uid();
      db.prepare(
        'INSERT INTO feed_sources(id,title,url,enabled,revision,next_fetch_at) VALUES(?,?,?,?,1,?)',
      ).run(id, input.title, input.url, Number(input.enabled), now());
    }
    invalidateExtensionPreviews(db);
    audit(db, 'feed.save', id);
    return feedOf(db, id);
  })();
}
export function deleteFeed(db: Db, id: string) {
  requirePlugin(db, 'feeds');
  feedOf(db, id);
  db.transaction(() => {
    db.prepare('DELETE FROM feed_sources WHERE id=?').run(id);
    db.prepare(
      "UPDATE extension_jobs SET state='failed',error='订阅源已删除' WHERE kind='feed.refresh' AND json_extract(payload,'$.sourceId')=? AND state='queued'",
    ).run(id);
    invalidateExtensionPreviews(db);
    audit(db, 'feed.delete', id);
  })();
}
const list = (x: any): any[] => (x == null ? [] : Array.isArray(x) ? x : [x]);
const text = (x: any): string =>
  typeof x === 'string' || typeof x === 'number'
    ? String(x)
    : x?.['#text']
      ? String(x['#text'])
      : '';
const plain = (value: any, max: number) =>
  text(value)
    .replace(/<[^>]*>/g, ' ')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, max);
function entryUrl(value: string, base: string) {
  if (!value.trim()) return '';
  try {
    const url = new URL(value, base);
    return ['http:', 'https:'].includes(url.protocol) &&
      !url.username &&
      !url.password
      ? url.href
      : '';
  } catch {
    return '';
  }
}
export function parseFeed(xml: string, source: FeedSource): FeedEntry[] {
  if (
    Buffer.byteLength(xml) > 2 * 1024 * 1024 ||
    /<!DOCTYPE|<!ENTITY/i.test(xml) ||
    XMLValidator.validate(xml) !== true
  )
    fail(502, 'FEED_INVALID', '订阅源不是有效的 RSS 或 Atom');
  const doc = new XMLParser({
    ignoreAttributes: false,
    processEntities: true,
    parseTagValue: false,
    trimValues: true,
  }).parse(xml);
  const raw = doc.rss?.channel?.item ?? doc.feed?.entry ?? doc['rdf:RDF']?.item;
  if (!doc.rss && !doc.feed && !doc['rdf:RDF'])
    fail(502, 'FEED_INVALID', '未找到 RSS 或 Atom 条目');
  const seen = new Set<string>(),
    entries: FeedEntry[] = [];
  for (const item of list(raw).slice(0, 500)) {
    const link = list(item.link).find(
      (v) => typeof v === 'string' || !v['@_rel'] || v['@_rel'] === 'alternate',
    );
    const url = entryUrl(
        typeof link === 'string' ? link : String(link?.['@_href'] || ''),
        source.url,
      ),
      title = plain(item.title, 300);
    if (!url || !title) continue;
    const externalKey = text(item.guid) || text(item.id) || url,
      id = hash(source.id + '\n' + externalKey);
    if (seen.has(id)) continue;
    seen.add(id);
    const date = Date.parse(
      text(item.pubDate) ||
        text(item.published) ||
        text(item.updated) ||
        text(item['dc:date']),
    );
    entries.push({
      id,
      sourceId: source.id,
      sourceTitle: source.title,
      title,
      url,
      excerpt: plain(item.description ?? item.summary, 500),
      publishedAt:
        Number.isFinite(date) && date <= Date.now()
          ? new Date(date).toISOString()
          : now(),
    });
  }
  return entries;
}

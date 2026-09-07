import { writeFile } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import {
  validatePublicPaths, categoryEntries, collectionDefinitions, taxonomyPath,
} from '../../packages/contracts/src/index.ts';

const post = (path: string, extra: any = {}) => ({ kind: 'post', path, title: path, tags: [], categories: [], features: {}, ...extra });
const page = (path: string, template = 'default') => ({ ...post(path), kind: 'page', features: { template } });
const bundle = (contents: any[], extra: any = {}) => ({ contents, settings: { pageSize: 2, ...extra.settings }, redirects: [], ...extra });
const cases: Record<string, any> = {
  empty: bundle([]),
  articles: bundle([post('/a'), page('/ly')]),
  caseConflict: bundle([post('/Hello'), post('/hello/')]),
  normalizedConflict: bundle([post('/café'), post('/cafe\u0301')]),
  greekCase: bundle([post('/ΟΣ'), post('/ος')]),
  malformedEncoding: bundle([post('/bad%ZZ')]),
  reserved: bundle([post('/rss.xml')]),
  paginationConflict: bundle([post('/a'), post('/b'), post('/page/2')]),
  hiddenPaginationConflict: bundle([post('/a'), post('/b'), post('/index/page/2')]),
  encodedTags: bundle([post('/a', { tags: ['Go 开发', '空 格', 'A/B', '🍉', '空~20~格'] })]),
  taxonomyCollision: bundle([post('/a', { tags: ['Go'] }), page('/tags/Go')]),
  categoryHierarchy: bundle([post('/a', { categories: ['底层'] }), post('/b', { categories: ['其他'] })], { settings: { pageSize: 2, categoryDefinitions: [{ name: '技术' }, { name: '底层', parent: '技术' }, { name: '空类' }] } }),
  cyclicCategories: bundle([post('/a', { categories: ['A'] })], { settings: { pageSize: 2, categoryDefinitions: [{ name: 'A', parent: 'B' }, { name: 'B', parent: 'A' }] } }),
  categoriesSort: bundle([post('/a', { categories: ['中文', '测试', '阿', 'z', 'A', 'ä', '重', '重庆', '厦门'] })]),
  collectionAlias: bundle([page('/friends', 'feeds'), page('/custom', 'feeds')], { extensions: { plugins: [{ id: 'feeds' }], feeds: [1, 2, 3], collections: { feeds: { title: '友邻', pageSize: 2 } } } }),
  collectionContainerTitle: bundle([{ ...page('/links', 'links'), title: '朋友网站' }], { extensions: { plugins: [{ id: 'links' }], feeds: [], collections: {} } }),
  collectionConflict: bundle([page('/links')], { extensions: { plugins: [{ id: 'links' }], feeds: [] } }),
  collectionPagination: bundle([page('/links', 'links'), post('/x', { kind: 'link' }), post('/y', { kind: 'link' }), post('/links/page/2', { kind: 'link' })], { extensions: { plugins: [{ id: 'links' }], feeds: [], collections: { links: { pageSize: 2 } } } }),
  pwaCollision: bundle([page('/sw.js')], { settings: { pageSize: 2, enhancements: { pwa: true } } }),
  safeLinkCollision: bundle([page('/out')], { settings: { pageSize: 2, enhancements: { safeLinks: true } } }),
  redirect: bundle([post('/a')], { redirects: [{ from: '/old', to: '/a' }, { from: '/older', to: '/old' }] }),
  redirectForwardReference: bundle([post('/a')], { redirects: [{ from: '/older', to: '/old' }, { from: '/old', to: '/a' }] }),
  redirectSelf: bundle([post('/a')], { redirects: [{ from: '/A/', to: '/a' }] }),
  redirectCollision: bundle([post('/a')], { redirects: [{ from: '/search', to: '/a' }] }),
};
const vectors = Object.entries(cases).map(([id, b]) => {
  let error: string | null = null;
  try { validatePublicPaths(b.contents, b.redirects, b.settings.pageSize, b.extensions, b.settings.enhancements, b.settings.categoryDefinitions); }
  catch (e: any) { error = e.message; }
  return { id, bundle: b, error, categories: categoryEntries(b.contents, b.settings.categoryDefinitions), collections: collectionDefinitions(b.contents, b.extensions, b.settings.pageSize) };
});
const taxonomy = ['中文', 'A/B', 'Go 开发', '🍉', '空~20~格', 'a.b', 'e\u0301'].map(name => ({ name, path: taxonomyPath('tags', name) }));
const sourceDigest = createHash('sha256').update([validatePublicPaths, categoryEntries, collectionDefinitions, taxonomyPath].map(fn => fn.toString()).join('\n')).digest('hex');
await writeFile('tests/fixtures/migration/path-vectors.json', JSON.stringify({ sourceDigest, vectors, taxonomy }, null, 2) + '\n');
console.log(JSON.stringify({ vectors: vectors.length, taxonomy: taxonomy.length, sourceDigest }));

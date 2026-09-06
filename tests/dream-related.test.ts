import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { relatedPosts } from '../apps/site/src/lib/related-posts.ts';
import type { PublicContent } from '../packages/contracts/src/index.ts';
import { legacyHomeRedirects } from '../packages/contracts/src/index.ts';
const original = JSON.parse(
  readFileSync('tests/fixtures/content/bundle.json', 'utf8'),
).contents[0] as PublicContent;
const post = (
  id: string,
  tags: string[],
  categories: string[] = [],
): PublicContent => ({
  ...structuredClone(original),
  id,
  path: `/archives/${id}`,
  tags,
  categories,
});

test('related reading ranks shared tags, excludes itself/pages/unrelated and preserves input', () => {
  const current = post('250', ['Astro'], ['技术']);
  const category = post('category', [], ['技术']);
  const tag = post('tag', ['Astro']);
  const page = { ...post('page', ['Astro']), kind: 'page' as const };
  const input = [category, current, post('other', ['Photo']), page, tag, tag];
  const before = structuredClone(input);
  assert.deepEqual(
    relatedPosts(current, input).map((p) => p.id),
    ['tag', 'category'],
  );
  assert.deepEqual(input, before);
  assert.deepEqual(relatedPosts(page, input), []);
  assert.deepEqual(relatedPosts(undefined, input), []);
});

test('related reading is bounded and deterministic across bundle order', () => {
  const current = post('250', ['Astro']);
  const input = Array.from({ length: 10 }, (_, i) =>
    post(`post${i}`, ['Astro']),
  );
  assert.equal(relatedPosts(current, input).length, 6);
  assert.deepEqual(
    relatedPosts(current, input),
    relatedPosts(current, [...input].reverse()),
  );
  assert.deepEqual(relatedPosts(post('none', []), input), []);
});

test('Halo first page compatibility preserves explicit migrated paths', () => {
  assert.deepEqual(legacyHomeRedirects([], []), [
    { from: '/index/page/1', to: '/' },
  ]);
  assert.deepEqual(legacyHomeRedirects([{ path: '/index/page/1/' }], []), []);
  assert.deepEqual(legacyHomeRedirects([], [{ from: '/index/page/%31' }]), []);
});

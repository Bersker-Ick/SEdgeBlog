import type { PublicContent } from '../../../../packages/contracts/src/index.ts';

/** Deterministic recommendations use only the frozen public bundle. */
export function relatedPosts(
  content: PublicContent | undefined,
  posts: readonly PublicContent[],
): PublicContent[] {
  if (!content || content.kind !== 'post') return [];
  const tags = new Set(content.tags);
  const categories = new Set(content.categories);
  const seen = new Set([content.id]);
  return posts
    .filter((post) => {
      if (post.kind !== 'post' || seen.has(post.id)) return false;
      seen.add(post.id);
      return true;
    })
    .map((post) => ({
      post,
      score:
        [...new Set(post.tags)].filter((tag) => tags.has(tag)).length * 3 +
        [...new Set(post.categories)].filter((category) =>
          categories.has(category),
        ).length,
    }))
    .filter(({ score }) => score > 0)
    .sort(
      (a, b) =>
        b.score - a.score ||
        Date.parse(b.post.publishedAt) - Date.parse(a.post.publishedAt) ||
        a.post.path.localeCompare(b.post.path, 'en'),
    )
    .slice(0, 6)
    .map(({ post }) => post);
}

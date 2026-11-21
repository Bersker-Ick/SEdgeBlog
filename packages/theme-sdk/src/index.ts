export type {
  ThemePageModel,
  ArticlePageModel,
  ThemeInteractionSubject,
  ThemeOptions,
  ThemeSnapshot,
  PublicContent,
} from '../../contracts/src/index.ts';
export { displayDate, taxonomyPath } from './utils.ts';
export { default as Prose } from './components/Prose.astro';
export { default as PostList } from './components/PostList.astro';
export { default as Interactions } from './components/Interactions.astro';
export { default as LikeButton } from './components/LikeButton.astro';
export { default as Search } from './components/Search.astro';
export { default as Pagination } from './components/Pagination.astro';
export { default as ColorModeToggle } from './components/ColorModeToggle.astro';
export { default as Enhancements } from './components/Enhancements.astro';
export { default as Comments } from './components/Comments.astro';

export { default as Navigation } from './components/Navigation.astro';
export { default as Collection } from './components/Collection.astro';
export { default as ContentExtras } from './components/ContentExtras.astro';
export { default as Aggregates } from './components/Aggregates.astro';
export { default as MusicPlayer } from './components/MusicPlayer.astro';
export { registerPageMount } from './scripts/lifecycle.ts';
export { default as ShareCode } from './components/ShareCode.astro';
export { default as ShareBar } from './components/ShareBar.astro';
export {
  SHARE_CHANNELS,
  SHARE_LABELS,
  normalizeShareChannels,
  shareHref,
} from './share-links.ts';
export type { ShareChannel } from './share-links.ts';
export { default as SafeLink } from './components/SafeLink.astro';
export { default as CategoryTree } from './components/CategoryTree.astro';
export { default as Subscription } from './components/Subscription.astro';
export { default as Metrics } from './components/Metrics.astro';
export { METRIC_KEYS, normalizeMetrics } from './metrics.ts';
export type { MetricKey } from './metrics.ts';
export { default as Breadcrumb } from './components/Breadcrumb.astro';
export { heat, formatHeat, HEAT_BASE } from './heat.ts';
export {
  renderPoster,
  posterBlob,
  posterFilename,
  shortUrl,
  wrapText,
  POSTER_WIDTH,
  POSTER_HEIGHT,
} from './share-poster.ts';
export type { PosterInput } from './share-poster.ts';
export {
  contentTypeLabel,
  htmlToText,
  searchStatus,
  toSearchResult,
} from './search-results.ts';
export type { PagefindHit, SearchResultItem } from './search-results.ts';
export { COMMENT_EMOJIS, insertAtCursor } from './emoji.ts';
export type { CommentEmoji, EmojiField } from './emoji.ts';

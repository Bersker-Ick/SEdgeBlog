/** 搜索结果的归一化：把 Pagefind 的原始命中转成可直接渲染的结构。 */

export type ContentKindLabel =
  'post' | 'page' | 'moment' | 'album' | 'link' | 'comment';

const TYPE_LABELS: Record<string, string> = {
  post: '文章',
  page: '页面',
  moment: '瞬间',
  moments: '瞬间',
  album: '相册',
  photos: '相册',
  link: '友链',
  links: '友链',
  feeds: '订阅',
};

/** 内容类型的中文名；未知类型返回空串，调用方据此不显示徽标。 */
export function contentTypeLabel(kind?: string): string {
  if (!kind) return '';
  return TYPE_LABELS[kind] ?? '';
}

const ENTITIES: Record<string, string> = {
  amp: '&',
  lt: '<',
  gt: '>',
  quot: '"',
  apos: "'",
  nbsp: ' ',
};

/**
 * 把 Pagefind 的高亮片段转成纯文本。
 * 段落只用于展示，保留标签没有意义，去掉后也不会引入注入风险。
 */
export function htmlToText(html: string): string {
  return (
    html
      .replace(/<[^>]*>/g, '')
      .replace(/&#(\d+);/g, (_, code) => String.fromCodePoint(Number(code)))
      .replace(/&#x([0-9a-f]+);/gi, (_, code) =>
        String.fromCodePoint(parseInt(code, 16)),
      )
      .replace(/&([a-z]+);/gi, (match, name) => ENTITIES[name] ?? match)
      .replace(/\s+/g, ' ')
      .trim()
      // 摘录从匹配处截断，常以标点开头；去掉后更像一句完整的话。
      .replace(/^[，。、；：！？）》」』”’\s]+/, '')
  );
}

export interface SearchResultItem {
  /** 同源路径（含锚点），直接用于 href。 */
  href: string;
  title: string;
  /** 中文类型名，空串表示不显示。 */
  type: string;
  excerpt: string;
}

export interface PagefindHit {
  url?: string;
  excerpt?: string;
  meta?: Record<string, string | undefined>;
  sub_results?: { url?: string; title?: string; excerpt?: string }[];
}

/**
 * 归一化一条命中。
 * 跨站地址直接丢弃：索引理论上只含本站，但拼错的绝对地址不该变成外链。
 */
export function toSearchResult(
  hit: PagefindHit,
  origin: string,
): SearchResultItem | null {
  if (!hit.url) return null;
  let destination: URL;
  try {
    destination = new URL(hit.url, origin);
  } catch {
    return null;
  }
  if (destination.origin !== origin) return null;
  const title = (hit.meta?.title || '').trim() || destination.pathname;
  return {
    href: destination.pathname + destination.hash,
    title,
    type: contentTypeLabel(hit.meta?.type),
    excerpt: htmlToText(hit.excerpt ?? ''),
  };
}

/** 状态行文案：区分“没有结果”和“截断显示”。 */
export function searchStatus(total: number, shown: number): string {
  if (!total) return '没有找到相关内容，试试更短的关键词。';
  if (total > shown) return `找到 ${total} 条结果，显示前 ${shown} 条。`;
  return `找到 ${total} 条结果。`;
}

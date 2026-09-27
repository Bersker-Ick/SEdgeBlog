import {
  isBundledMediaUrl,
  bundledMediaReferencePath,
} from '../../contracts/src/storage.ts';
import type { AssetMediaManifest } from '../../contracts/src/assets.ts';
import { unified } from 'unified';
import remarkParse from 'remark-parse';
import remarkGfm from 'remark-gfm';
import remarkMath from 'remark-math';
import remarkRehype from 'remark-rehype';
import rehypeRaw from 'rehype-raw';
import rehypeParse from 'rehype-parse';
import rehypeSanitize, {
  defaultSchema,
  type Options as SanitizeOptions,
} from 'rehype-sanitize';
import rehypeKatex from 'rehype-katex';
import rehypeStringify from 'rehype-stringify';
import { toText } from 'hast-util-to-text';
import { visit } from 'unist-util-visit';
import { bundledLanguages, codeToHtml } from 'shiki';
import type { Element, Root } from 'hast';

export interface RenderResult {
  html: string;
  toc: { id: string; text: string; depth: number }[];
  text: string;
  warnings: string[];
}

// Untrusted HTML is sanitized BEFORE trusted math/highlight renderers add their markup.
const schema: SanitizeOptions = {
  ...defaultSchema,
  tagNames: [
    ...(defaultSchema.tagNames ?? []),
    'details',
    'summary',
    'figure',
    'figcaption',
    'mark',
    'kbd',
    'sub',
    'sup',
    'u',
    'video',
    'audio',
    'source',
  ],
  attributes: {
    ...defaultSchema.attributes,
    '*': ['title', 'lang', 'id'],
    a: ['href', 'title'],
    code: [['className', /^language-[\w+-]+$/, 'math-inline', 'math-display']],
    div: [['className', 'math-display', 'math-inline']],
    span: [['className', 'math-display', 'math-inline']],
    img: ['src', 'alt', 'title', 'width', 'height'],
    th: ['align', 'colSpan', 'rowSpan'],
    td: ['align', 'colSpan', 'rowSpan'],
    ol: ['start'],
    input: ['type', 'checked', 'disabled'],
    video: ['src', 'controls', 'poster', 'width', 'height'],
    audio: ['src', 'controls'],
    source: ['src', 'type'],
  },
  protocols: {
    ...defaultSchema.protocols,
    href: ['http', 'https', 'mailto'],
    src: ['http', 'https'],
    poster: ['http', 'https'],
  },
};

// Live preview and static builds re-render the same bodies; keep a small
// in-process cache so identical input is not parsed and highlighted again.
// The key covers every input that can change the output, so an edited body or a
// changed media manifest never hits a stale entry. Nothing is persisted.
const renderCacheLimit = 32;
const renderCacheBytes = 16 * 1024 * 1024;
const renderCache = new Map<string, { bytes: number; result: RenderResult }>();
let renderCacheSize = 0;
function renderCacheKey(
  format: string,
  body: string,
  options: { mediaManifest?: AssetMediaManifest; siteUrl?: string },
) {
  // Only the manifest fields the renderer reads; extend this with the renderer.
  const media = JSON.stringify(
    (options.mediaManifest?.images ?? []).map((image) => [
      image.url,
      image.originalUrl,
      image.width,
      image.height,
      image.variants.map((variant) => [variant.url, variant.width]),
    ]),
  );
  const siteUrl = options.siteUrl ?? '';
  // Length prefixes keep the key unambiguous whatever the body contains.
  return `${format.length}:${format}${body.length}:${body}${siteUrl.length}:${siteUrl}${media.length}:${media}`;
}
function copyResult(result: RenderResult): RenderResult {
  return {
    html: result.html,
    toc: result.toc.map((heading) => ({ ...heading })),
    text: result.text,
    warnings: [...result.warnings],
  };
}
function storeRenderCache(key: string, result: RenderResult) {
  const bytes =
    2 *
      (key.length +
        result.html.length +
        result.text.length +
        result.warnings.reduce((total, warning) => total + warning.length, 0)) +
    128 * result.toc.length;
  if (bytes > renderCacheBytes) return;
  renderCache.set(key, { bytes, result });
  renderCacheSize += bytes;
  for (const [existing, entry] of renderCache) {
    if (
      renderCache.size <= renderCacheLimit &&
      renderCacheSize <= renderCacheBytes
    )
      break;
    if (existing === key) continue;
    renderCache.delete(existing);
    renderCacheSize -= entry.bytes;
  }
}

export async function renderContent(
  format: 'markdown' | 'html',
  body: string,
  options: { mediaManifest?: AssetMediaManifest; siteUrl?: string } = {},
): Promise<RenderResult> {
  if (format !== 'markdown' && format !== 'html')
    throw new Error('不支持的正文格式');
  const key = renderCacheKey(format, body, options);
  const cached = renderCache.get(key);
  if (cached) {
    // Refresh recency; body and media manifest are already part of the key.
    renderCache.delete(key);
    renderCache.set(key, cached);
    return copyResult(cached.result);
  }
  const result = await render(format, body, options);
  storeRenderCache(key, result);
  return copyResult(result);
}

async function render(
  format: 'markdown' | 'html',
  body: string,
  options: { mediaManifest?: AssetMediaManifest; siteUrl?: string },
): Promise<RenderResult> {
  const result: RenderResult = { html: '', toc: [], text: '', warnings: [] };
  const processor = unified();
  if (format === 'markdown')
    processor
      .use(remarkParse)
      .use(remarkGfm)
      .use(remarkMath)
      .use(remarkRehype, { allowDangerousHtml: true })
      .use(rehypeRaw);
  else processor.use(rehypeParse, { fragment: true });

  processor.use(() => (tree: Root) => {
    const unsupported = new Set<string>();
    let inlineStyles = false,
      executable = false;
    visit(tree, 'element', (node: Element) => {
      if (
        !schema.tagNames!.includes(node.tagName) &&
        !['script', 'style'].includes(node.tagName)
      )
        unsupported.add(node.tagName);
      if (node.properties.style) inlineStyles = true;
      if (
        node.tagName === 'script' ||
        Object.keys(node.properties).some((key) => /^on[A-Z]/.test(key))
      )
        executable = true;
    });
    if (unsupported.size)
      result.warnings.push(
        `已移除不支持的 HTML 元素：${[...unsupported].join('、')}`,
      );
    if (inlineStyles)
      result.warnings.push('已移除正文内联样式，使用统一排版。');
    if (executable) result.warnings.push('已移除正文中的脚本或事件属性。');
  });
  processor
    .use(rehypeSanitize, schema)
    .use(() => (tree: Root) => {
      const images = options.mediaManifest?.images ?? [];
      const reference = (url: string) =>
        bundledMediaReferencePath(url, options.siteUrl) ?? url;
      visit(tree, 'element', (node: Element) => {
        if (node.tagName !== 'img' || typeof node.properties.src !== 'string')
          return;
        const registered = images.find((image) =>
          [
            image.url,
            image.originalUrl,
            ...image.variants.map((v) => v.url),
          ].some(
            (url) => reference(url) === reference(String(node.properties.src)),
          ),
        );
        if (!registered) return;
        const safe = registered.variants.filter(
          (v) =>
            (/^https?:\/\//.test(v.url) || isBundledMediaUrl(v.url)) &&
            Number.isInteger(v.width) &&
            v.width > 0,
        );
        if (safe.length) {
          node.properties.srcSet = safe
            .map((v) => `${v.url} ${v.width}w`)
            .join(', ');
          node.properties.sizes = '(max-width: 760px) 100vw, 760px';
        }
        if (registered.width && registered.height) {
          node.properties.width = registered.width;
          node.properties.height = registered.height;
        }
      });
    })
    .use(() => (tree: Root) => {
      result.text = toText(tree as Root);
      const ids = new Map<string, number>();
      const usedIds = new Set<string>();
      const anchors = new Map<string, string>();
      const addAnchor = (legacy: string, current: string) => {
        const original = legacy.replace(/^user-content-/, '');
        anchors.set(original, current);
        try {
          anchors.set(decodeURIComponent(original), current);
        } catch {}
        return original;
      };
      visit(tree, 'element', (node: Element) => {
        if (/^h[1-6]$/.test(node.tagName)) {
          const text = toText(node);
          const base = `content-${
            text
              .normalize('NFKC')
              .toLowerCase()
              .replace(/[^\p{L}\p{N}_-]+/gu, '-')
              .replace(/^-|-$/g, '') || 'section'
          }`;
          let occurrence = (ids.get(base) ?? 0) + 1;
          let id = occurrence === 1 ? base : `${base}-${occurrence}`;
          while (usedIds.has(id)) {
            occurrence++;
            id = `${base}-${occurrence}`;
          }
          ids.set(base, occurrence);
          usedIds.add(id);
          if (node.properties.id)
            node.properties['data-legacy-id'] = addAnchor(
              String(node.properties.id),
              id,
            );
          node.properties.id = id;
          result.toc.push({ id, text, depth: Number(node.tagName[1]) });
        }
        if (
          node.tagName === 'a' &&
          /^https?:\/\//.test(String(node.properties.href ?? ''))
        )
          node.properties.rel = ['noopener', 'noreferrer'];
        if (node.tagName === 'img') {
          node.properties.loading = 'lazy';
          node.properties.decoding = 'async';
          node.properties.referrerPolicy = 'no-referrer';
        }
        if (node.tagName === 'video' || node.tagName === 'audio') {
          node.properties.controls = true;
          node.properties.preload = 'metadata';
        }
        if (node.properties.id && !/^h[1-6]$/.test(node.tagName))
          addAnchor(String(node.properties.id), String(node.properties.id));
      });
      visit(tree, 'element', (node: Element) => {
        const href = String(node.properties.href ?? '');
        if (node.tagName === 'a' && href.startsWith('#')) {
          let target = href.slice(1);
          try {
            target = decodeURIComponent(target);
          } catch {}
          if (anchors.has(target))
            node.properties.href = `#${anchors.get(target)}`;
        }
      });
    })
    .use(rehypeKatex, {
      strict: 'warn',
      trust: false,
      maxExpand: 1000,
      maxSize: 20,
    })
    .use(() => async (tree: Root) => {
      const blocks: { node: Element; code: Element }[] = [];
      visit(tree, 'element', (node: Element) => {
        if (
          node.tagName === 'pre' &&
          node.children.length === 1 &&
          node.children[0]?.type === 'element' &&
          node.children[0].tagName === 'code'
        )
          blocks.push({ node, code: node.children[0] });
      });
      for (const { node, code } of blocks) {
        const requested =
          (code.properties.className as string[] | undefined)
            ?.find((c) => c.startsWith('language-'))
            ?.slice(9) ?? 'text';
        const normalized = requested === 'dos' ? 'bat' : requested;
        const lang = Object.hasOwn(bundledLanguages, normalized)
          ? normalized
          : 'text';
        if (
          lang === 'text' &&
          requested !== 'text' &&
          requested !== 'plaintext'
        )
          result.warnings.push(`代码语言 ${requested} 以纯文本展示`);
        const html = await codeToHtml(toText(code), {
          lang,
          themes: { light: 'github-light', dark: 'github-dark' },
          defaultColor: 'light',
        });
        const parsed = unified()
          .use(rehypeParse, { fragment: true })
          .parse(html) as Root;
        const highlighted = parsed.children.find(
          (n) => n.type === 'element',
        ) as Element;
        node.properties = highlighted.properties;
        node.children = highlighted.children;
        node.properties.tabIndex = 0;
        node.properties['data-language'] = requested;
      }
    })
    .use(rehypeStringify);
  const file = await processor.process(body);
  result.html = String(file);
  result.warnings.push(...file.messages.map((m) => m.reason));
  return result;
}

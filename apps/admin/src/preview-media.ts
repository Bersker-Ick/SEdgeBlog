import {
  isBundledMediaUrl,
  bundledMediaReferencePath,
} from '../../../packages/contracts/src/storage';
const imageTypes = new Set([
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
  'image/avif',
]);
const maxImageBytes = 25 * 1024 * 1024;
const maxPreviewBytes = 64 * 1024 * 1024;
export interface PreparedPreview {
  html: string;
  dispose: () => void;
}
function localPath(value: string, origin: string, siteUrl?: string) {
  const path =
    bundledMediaReferencePath(value, siteUrl) ??
    bundledMediaReferencePath(value, origin);
  return path && isBundledMediaUrl(path) ? path : null;
}
export async function preparePreviewMedia(
  html: string,
  options: {
    signal?: AbortSignal;
    document?: Document;
    origin?: string;
    siteUrl?: string;
    fetch?: typeof fetch;
  } = {},
): Promise<PreparedPreview> {
  const doc = options.document || document,
    origin = options.origin || location.origin;
  const request = options.fetch || fetch;
  const template = doc.createElement('template');
  template.innerHTML = html;
  const cache = new Map<string, string>();
  let totalBytes = 0;
  let prepared: PreparedPreview | undefined;
  const dispose = () => {
    cache.clear();
    template.innerHTML = '';
    if (prepared) prepared.html = '';
  };
  // Opaque sandbox media cannot carry the management session. Large local clips
  // are played in the authenticated asset detail instead of buffered into this frame.
  for (const media of template.content.querySelectorAll('audio, video')) {
    const candidates = [
      media.getAttribute('src'),
      ...Array.from(media.querySelectorAll('source')).map((source) =>
        source.getAttribute('src'),
      ),
    ];
    const path = candidates
      .filter((value): value is string => !!value)
      .map((value) => localPath(value, origin, options.siteUrl))
      .find(Boolean);
    if (!path) continue;
    const version = path.split('/')[2]!;
    const replacement = doc.createElement('p'),
      link = doc.createElement('a');
    link.setAttribute(
      'href',
      `/admin/media?versionId=${encodeURIComponent(version)}`,
    );
    link.setAttribute('target', '_blank');
    link.setAttribute('rel', 'noopener noreferrer');
    link.textContent =
      media.tagName.toLowerCase() === 'video'
        ? '在素材详情中播放视频'
        : '在素材详情中播放音频';
    replacement.append(link);
    media.replaceWith(replacement);
  }
  async function imageUrl(value: string) {
    const path = localPath(value, origin, options.siteUrl);
    if (!path || !/\.(?:png|jpe?g|gif|webp|avif)$/.test(path)) return value;
    if (cache.has(path)) return cache.get(path)!;
    options.signal?.throwIfAborted();
    const response = await request(path, {
      credentials: 'same-origin',
      mode: 'same-origin',
      redirect: 'error',
      cache: 'no-store',
      signal: options.signal,
    });
    if (!response.ok)
      throw Error(
        response.status === 401
          ? '请重新登录后预览本地图片'
          : '本地图片暂时无法读取，请在素材库核对权限和处理状态',
      );
    const mime = (response.headers.get('content-type') || '')
      .split(';')[0]!
      .trim()
      .toLowerCase();
    if (!imageTypes.has(mime))
      throw Error('本地图片的文件类型不匹配，请在素材库重新处理');
    const declared = Number(response.headers.get('content-length'));
    if (declared > maxImageBytes || totalBytes + declared > maxPreviewBytes)
      throw Error('本次预览的图片较大，请减少图片或在素材详情中查看');
    const reader = response.body?.getReader(),
      chunks: Uint8Array[] = [];
    let size = 0;
    if (!reader) throw Error('本地图片未返回内容，请重试预览');
    try {
      for (;;) {
        options.signal?.throwIfAborted();
        const result = await reader.read();
        if (result.done) break;
        size += result.value.byteLength;
        if (size > maxImageBytes || totalBytes + size > maxPreviewBytes)
          throw Error('本次预览的图片较大，请减少图片或在素材详情中查看');
        chunks.push(new Uint8Array(result.value));
      }
    } catch (error) {
      await reader.cancel().catch(() => {});
      throw error;
    }
    options.signal?.throwIfAborted();
    totalBytes += size;
    // Parent-origin blob URLs remain inaccessible in an opaque sandbox. Embed
    // bounded, authenticated image bytes only in this disposable preview copy.
    const bytes = new Uint8Array(size);
    let offset = 0;
    for (const chunk of chunks) {
      bytes.set(chunk, offset);
      offset += chunk.length;
    }
    chunks.length = 0;
    const encoded: string[] = [];
    const blockBytes = 24 * 1024; // Divisible by three; only the final block pads.
    for (let start = 0; start < bytes.length; start += blockBytes) {
      options.signal?.throwIfAborted();
      encoded.push(
        btoa(String.fromCharCode(...bytes.subarray(start, start + blockBytes))),
      );
    }
    const url = `data:${mime};base64,${encoded.join('')}`;
    cache.set(path, url);
    return url;
  }
  try {
    for (const image of template.content.querySelectorAll('img')) {
      const src = image.getAttribute('src');
      if (src) image.setAttribute('src', await imageUrl(src));
    }
    for (const element of template.content.querySelectorAll(
      'img[srcset], picture source[srcset]',
    )) {
      const candidates = (element.getAttribute('srcset') || '').split(',');
      const replaced: string[] = [];
      for (const candidate of candidates) {
        const match = candidate.match(/^(\s*)(\S+)([\s\S]*)$/);
        replaced.push(
          match
            ? `${match[1]}${await imageUrl(match[2]!)}${match[3]}`
            : candidate,
        );
      }
      element.setAttribute('srcset', replaced.join(','));
    }
    for (const video of template.content.querySelectorAll('video[poster]'))
      video.setAttribute(
        'poster',
        await imageUrl(video.getAttribute('poster')!),
      );
    options.signal?.throwIfAborted();
    prepared = { html: template.innerHTML, dispose };
    return prepared;
  } catch (error) {
    dispose();
    throw error;
  }
}

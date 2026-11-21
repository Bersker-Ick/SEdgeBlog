/**
 * 分享海报：纯 Canvas 绘制，不依赖任何外部截图库。
 *
 * 设计取舍：
 * - 二维码来自构建期生成的 SVG，运行时转成 data URL 画进画布，避免客户端再打包一个二维码库。
 * - 封面图按 `crossorigin="anonymous"` 加载；拿不到或画布被污染时静默降级成无封面版，
 *   绝不因为一张跨域图片让整个按钮失效。
 * - 尺寸固定 1080×1440（3:4），微信、微博与相册预览都不会被裁。
 */

export interface PosterInput {
  title: string;
  site: string;
  url: string;
  /** 站点主色，形如 `#236957`。 */
  accent: string;
  date?: string;
  description?: string;
  cover?: string;
  /** 构建期二维码 SVG 源码。 */
  qrSvg: string;
}

export const POSTER_WIDTH = 1080;
export const POSTER_HEIGHT = 1440;

const PAD = 84;
const COVER_HEIGHT = 620;
const TITLE_SIZE = 60;
const TITLE_LINE = 84;
const TITLE_MAX_LINES = 3;

const SERIF = '"Songti SC", "Noto Serif CJK SC", "STSong", serif';
const SANS =
  '"PingFang SC", "Microsoft YaHei", "Noto Sans SC", system-ui, sans-serif';

/** 不许出现在行首的标点（行首禁则）。 */
const NO_LINE_START = /^[，。、；：！？）》」』”’·%]+/u;

/** 按可用宽度折行；超过行数上限时在末行加省略号。中英混排按 token 断，不硬切单词。 */
export function wrapText(
  measure: (text: string) => number,
  text: string,
  maxWidth: number,
  maxLines: number,
): { lines: string[]; truncated: boolean } {
  const tokens = text.match(/[A-Za-z0-9@._+#'-]+|\s+|[\s\S]/gu) ?? [];
  const lines: string[] = [];
  let line = '';
  let truncated = false;
  for (const token of tokens) {
    const next = line + token;
    if (!line || measure(next) <= maxWidth) {
      line = next;
      continue;
    }
    // 行首禁则：逗号、句号等不能落到下一行行首，宁可让上一行轻微溢出。
    const hanging = token.match(NO_LINE_START);
    lines.push(line.trimEnd() + (hanging ? hanging[0] : ''));
    line = hanging ? token.slice(hanging[0].length) : token.trimStart();
    if (lines.length === maxLines) {
      truncated = true;
      break;
    }
  }
  if (!truncated && line.trim()) lines.push(line.trimEnd());
  if (truncated && lines.length) {
    let last = lines[lines.length - 1];
    while (last && measure(`${last}…`) > maxWidth) last = last.slice(0, -1);
    lines[lines.length - 1] = `${last}…`;
  }
  return { lines, truncated };
}

/** 生成安全的文件名：去掉路径分隔符与控制字符，限制长度。 */
export function posterFilename(site: string, title: string): string {
  const clean = (value: string) =>
    value
      .replace(/[\u0000-\u001f\u007f/\\:*?"<>|]+/g, ' ')
      .replace(/\s+/g, ' ')
      .trim()
      .slice(0, 60);
  return `${clean(site) || 'poster'}-${clean(title) || 'poster'}.png`.replace(
    /^\s+/,
    '',
  );
}

/** 把站点 URL 缩成便于印在海报上的形式：去掉协议、末尾斜杠与过长的路径。 */
export function shortUrl(url: string): string {
  try {
    const parsed = new URL(url);
    const path = parsed.pathname === '/' ? '' : parsed.pathname;
    return `${parsed.host}${path}`;
  } catch {
    return url;
  }
}

function roundRect(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  width: number,
  height: number,
  radius: number,
) {
  ctx.beginPath();
  ctx.moveTo(x + radius, y);
  ctx.arcTo(x + width, y, x + width, y + height, radius);
  ctx.arcTo(x + width, y + height, x, y + height, radius);
  ctx.arcTo(x, y + height, x, y, radius);
  ctx.arcTo(x, y, x + width, y, radius);
  ctx.closePath();
}

function loadImage(
  src: string,
  crossOrigin: boolean,
): Promise<HTMLImageElement> {
  return new Promise((resolve, reject) => {
    const image = new Image();
    if (crossOrigin) image.crossOrigin = 'anonymous';
    image.decoding = 'async';
    image.referrerPolicy = 'no-referrer';
    image.onload = () => resolve(image);
    image.onerror = () => reject(new Error(`无法加载图片：${src}`));
    image.src = src;
  });
}

async function optionalImage(src?: string): Promise<HTMLImageElement | null> {
  if (!src) return null;
  try {
    return await loadImage(src, true);
  } catch {
    return null;
  }
}

function drawCover(
  ctx: CanvasRenderingContext2D,
  image: HTMLImageElement,
  width: number,
  height: number,
) {
  const scale = Math.max(width / image.width, height / image.height);
  const drawWidth = image.width * scale;
  const drawHeight = image.height * scale;
  ctx.drawImage(
    image,
    (width - drawWidth) / 2,
    (height - drawHeight) / 2,
    drawWidth,
    drawHeight,
  );
}

function paint(
  ctx: CanvasRenderingContext2D,
  input: PosterInput,
  qr: HTMLImageElement | null,
  cover: HTMLImageElement | null,
) {
  const W = POSTER_WIDTH;
  const H = POSTER_HEIGHT;
  const ink = '#1d2a33';
  const muted = '#6a7885';

  ctx.clearRect(0, 0, W, H);
  ctx.fillStyle = '#ffffff';
  ctx.fillRect(0, 0, W, H);

  if (cover) {
    ctx.save();
    ctx.beginPath();
    ctx.rect(0, 0, W, COVER_HEIGHT);
    ctx.clip();
    drawCover(ctx, cover, W, COVER_HEIGHT);
    const fade = ctx.createLinearGradient(
      0,
      COVER_HEIGHT - 220,
      0,
      COVER_HEIGHT,
    );
    fade.addColorStop(0, 'rgba(255,255,255,0)');
    fade.addColorStop(1, 'rgba(255,255,255,0.96)');
    ctx.fillStyle = fade;
    ctx.fillRect(0, COVER_HEIGHT - 220, W, 220);
    ctx.restore();
  } else {
    ctx.fillStyle = input.accent;
    ctx.fillRect(0, 0, W, 10);
  }

  const footerTop = H - PAD - 200;
  const dividerY = footerTop - 62;

  // 先测量：标题与摘要都按实际字体折行，得到内容块高度，
  // 无封面时据此把文字垂直居中，避免大片空白。
  ctx.font = `700 ${TITLE_SIZE}px ${SERIF}`;
  const title = wrapText(
    (text) => ctx.measureText(text).width,
    input.title,
    W - PAD * 2,
    TITLE_MAX_LINES,
  );
  ctx.font = `400 32px ${SANS}`;
  const summary = input.description
    ? wrapText(
        (text) => ctx.measureText(text).width,
        input.description,
        W - PAD * 2,
        2,
      )
    : { lines: [] as string[], truncated: false };
  const contentHeight =
    76 +
    title.lines.length * TITLE_LINE +
    (summary.lines.length ? 18 + summary.lines.length * 52 : 0);

  let y = cover
    ? COVER_HEIGHT + 96
    : Math.max(160, Math.round((dividerY - contentHeight) / 2));

  // 站点名与日期
  ctx.textBaseline = 'alphabetic';
  ctx.fillStyle = input.accent;
  ctx.font = `600 32px ${SANS}`;
  ctx.fillText(input.site, PAD, y);
  if (input.date) {
    ctx.fillStyle = muted;
    ctx.font = `400 28px ${SANS}`;
    ctx.textAlign = 'right';
    ctx.fillText(input.date, W - PAD, y);
    ctx.textAlign = 'left';
  }

  // 标题
  y += 76;
  ctx.fillStyle = ink;
  ctx.font = `700 ${TITLE_SIZE}px ${SERIF}`;
  for (const line of title.lines) {
    ctx.fillText(line, PAD, y);
    y += TITLE_LINE;
  }

  // 摘要
  if (summary.lines.length) {
    y += 18;
    ctx.fillStyle = muted;
    ctx.font = `400 32px ${SANS}`;
    for (const line of summary.lines) {
      ctx.fillText(line, PAD, y);
      y += 52;
    }
  }

  // 页脚分隔线与二维码
  ctx.strokeStyle = '#e2e8ec';
  ctx.lineWidth = 2;
  ctx.beginPath();
  ctx.moveTo(PAD, dividerY);
  ctx.lineTo(W - PAD, dividerY);
  ctx.stroke();

  if (qr) {
    ctx.fillStyle = '#ffffff';
    roundRect(ctx, PAD - 8, footerTop - 8, 216, 216, 18);
    ctx.fill();
    ctx.drawImage(qr, PAD, footerTop, 200, 200);
    const textX = PAD + 200 + 44;
    ctx.fillStyle = ink;
    ctx.font = `600 34px ${SANS}`;
    ctx.fillText('扫码阅读全文', textX, footerTop + 74);
    ctx.fillStyle = muted;
    ctx.font = `400 26px ${SANS}`;
    ctx.fillText(shortUrl(input.url), textX, footerTop + 128);
  } else {
    ctx.fillStyle = muted;
    ctx.font = `400 26px ${SANS}`;
    ctx.fillText(shortUrl(input.url), PAD, footerTop + 60);
  }

  // 右下角主色装饰
  ctx.fillStyle = input.accent;
  ctx.beginPath();
  ctx.arc(W - PAD - 8, H - PAD - 8, 12, 0, Math.PI * 2);
  ctx.fill();
}

/** 在给定的 canvas 上绘制海报，返回是否带上了封面。 */
export async function renderPoster(
  canvas: HTMLCanvasElement,
  input: PosterInput,
): Promise<{ withCover: boolean }> {
  canvas.width = POSTER_WIDTH;
  canvas.height = POSTER_HEIGHT;
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('当前浏览器不支持画布');
  ctx.imageSmoothingEnabled = true;
  ctx.imageSmoothingQuality = 'high';

  const [qr, cover] = await Promise.all([
    optionalImage(
      input.qrSvg
        ? `data:image/svg+xml;charset=utf-8,${encodeURIComponent(input.qrSvg)}`
        : undefined,
    ),
    optionalImage(input.cover),
  ]);

  try {
    paint(ctx, input, qr, cover);
    // 画布被跨域图片污染时，toBlob 会抛 SecurityError，此时退回无封面版。
    if (cover) ctx.getImageData(0, 0, 1, 1);
    return { withCover: !!cover };
  } catch {
    paint(ctx, input, qr, null);
    return { withCover: false };
  }
}

export async function posterBlob(canvas: HTMLCanvasElement): Promise<Blob> {
  return new Promise((resolve, reject) => {
    canvas.toBlob((blob) => {
      if (blob) resolve(blob);
      else reject(new Error('生成图片失败'));
    }, 'image/png');
  });
}

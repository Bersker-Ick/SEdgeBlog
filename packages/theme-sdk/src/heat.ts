/**
 * 旧站 Dream2 Plus 的热度值。
 *
 * 公式由现站首页 10 张卡片的 (访问, 评论, 赞, 热度) 反解并逐条验证：
 *   heat = views / 10 + likes * 2 + comments * 3 + 24
 * 例：1296 访问、0 评论、11 赞 → 175.6℃；931/0/0 → 117.1℃。
 *
 * 保留一位小数；基础分单独导出，方便以后整体调整而不动调用点。
 */
export const HEAT_BASE = 24;

export function heat(
  views: number,
  likes: number,
  comments: number,
): number {
  const value = views / 10 + likes * 2 + comments * 3 + HEAT_BASE;
  return Math.round(value * 10) / 10;
}

/** 与旧站一致的展示格式：`175.6℃`。 */
export function formatHeat(
  views: number,
  likes: number,
  comments: number,
): string {
  return `${heat(views, likes, comments).toFixed(1)}℃`;
}

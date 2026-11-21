export const METRIC_KEYS = ['views', 'comments', 'likes', 'heat'] as const;

export type MetricKey = (typeof METRIC_KEYS)[number];

/** 过滤主题配置里的任意值，去重并保持顺序；未配置时回落到全部四项。 */
export function normalizeMetrics(value: unknown): MetricKey[] {
  if (!Array.isArray(value)) return [...METRIC_KEYS];
  const picked = value.filter((key): key is MetricKey =>
    METRIC_KEYS.includes(key as MetricKey),
  );
  return [...new Set(picked)];
}

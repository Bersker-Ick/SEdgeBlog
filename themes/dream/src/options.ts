export const object = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
export const color = (value: unknown, fallback: string) =>
  typeof value === 'string' && /^#[a-fA-F0-9]{6}$/.test(value)
    ? value
    : fallback;
export const text = (value: unknown, fallback = '') =>
  typeof value === 'string' && value.trim() ? value.trim() : fallback;
export function safeUrl(value: unknown, base?: string): string {
  if (typeof value !== 'string' || !value.trim()) return '';
  const input = value.trim();
  if (
    input.startsWith('/') &&
    !input.startsWith('//') &&
    !/[\\\r\n]/.test(input)
  )
    return input;
  try {
    const url = new URL(input, base);
    return ['https:', 'http:'].includes(url.protocol) &&
      !url.username &&
      !url.password
      ? url.href
      : '';
  } catch {
    return '';
  }
}
export const number = (
  value: unknown,
  fallback: number,
  min: number,
  max: number,
) =>
  typeof value === 'number' && Number.isFinite(value)
    ? Math.min(max, Math.max(min, value))
    : fallback;

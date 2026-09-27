import { createHash } from 'node:crypto';

const SENSITIVE_KEY =
  /(token|secret|password|passphrase|cookie|session|csrf|binding|authorization|credential|code|otp|key)/i;

const digest = (value: string) =>
  createHash('sha256').update(value).digest('hex').slice(0, 16);

/**
 * Reduce a stored value to facts that stay useful in a review without copying
 * article text, credentials or session material into a report file.
 *
 * Every level is walked: a nested object is exactly where a session token or an
 * operation id would otherwise slip past a top-level key filter.
 */
export function redactValue(
  value: string | null,
): Record<string, unknown> | null {
  if (value === null) return null;
  const out: Record<string, unknown> = {
    length: value.length,
    sha256_16: digest(value),
  };
  let parsed: unknown;
  try {
    parsed = JSON.parse(value);
  } catch {
    return out;
  }
  out.shape = redactShape(parsed);
  return out;
}

const MAX_DEPTH = 4;

function redactShape(value: unknown, depth = 0): unknown {
  if (value === null || value === undefined) return null;
  if (typeof value === 'boolean' || typeof value === 'number') return value;
  if (typeof value === 'string')
    return { length: value.length, sha256_16: digest(value) };
  if (depth >= MAX_DEPTH) return '<nested value withheld>';
  if (Array.isArray(value))
    return value.slice(0, 20).map((item) => redactShape(item, depth + 1));
  if (typeof value !== 'object') return '<omitted>';
  const out: Record<string, unknown> = {};
  for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
    if (SENSITIVE_KEY.test(key)) {
      out[key] = '<redacted>';
      continue;
    }
    // A recovery copy keeps the document identity and the size of its body, so a
    // reviewer can still tell which document a copy belongs to.
    if (key === 'content' && item && typeof item === 'object') {
      const content = item as Record<string, unknown>;
      const body = String(content.body ?? '');
      out.content = {
        kind: content.kind,
        format: content.format,
        path: content.path,
        titleLength: String(content.title ?? '').length,
        bodyLength: body.length,
        bodySha256_16: digest(body),
      };
      continue;
    }
    if (key === 'producerId' || key === 'owner' || key === 'kind')
      out[key] = item;
    else out[key] = redactShape(item, depth + 1);
  }
  return out;
}

export function redactText(text: string, limit = 400): string {
  const flat = text.replace(/\s+/g, ' ').trim();
  // Long free text is article or editor content; only its size is reportable.
  return flat.length > limit
    ? `<${flat.length} chars of body text withheld>`
    : flat;
}

export function redactUrl(raw: string): string {
  try {
    const url = new URL(raw);
    for (const key of [...url.searchParams.keys()])
      if (SENSITIVE_KEY.test(key)) url.searchParams.set(key, '<redacted>');
    if (url.username || url.password) url.username = url.password = '';
    return url.toString();
  } catch {
    return '<unparsable-url>';
  }
}

export function redactCookie(cookie: {
  name: string;
  value: string;
  httpOnly: boolean;
  secure: boolean;
  sameSite: string;
  domain: string;
  path: string;
}): Record<string, unknown> {
  return {
    name: cookie.name,
    domain: cookie.domain,
    path: cookie.path,
    httpOnly: cookie.httpOnly,
    secure: cookie.secure,
    sameSite: cookie.sameSite,
    value: SENSITIVE_KEY.test(cookie.name) ? '<redacted>' : cookie.value,
  };
}

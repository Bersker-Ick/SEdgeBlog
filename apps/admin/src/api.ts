import { ref } from 'vue';
export const session = ref<{
  username: string;
  csrfToken: string;
  accountId?: string;
  role?: 'owner' | 'admin' | 'editor' | 'author';
} | null>(null);
export class ApiFailure extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public details?: unknown,
  ) {
    super(message);
  }
}
export async function api<T>(
  path: string,
  options: RequestInit = {},
): Promise<T> {
  const requestSession = session.value;
  const headers = new Headers(options.headers);
  if (options.body && !(options.body instanceof FormData))
    headers.set('Content-Type', 'application/json');
  if (options.method && options.method !== 'GET' && session.value)
    headers.set('X-CSRF-Token', session.value.csrfToken);
  let response: Response;
  try {
    response = await fetch(`/api${path}`, {
      ...options,
      headers,
      credentials: 'same-origin',
    });
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError')
      throw error;
    throw new ApiFailure(
      0,
      'NETWORK',
      '无法连接服务器。请检查网络后重新读取状态；提交中的操作可能已保存。',
    );
  }
  const payload = await response.json().catch(() => null);
  if (!response.ok) {
    if (response.status === 401 && session.value === requestSession)
      session.value = null;
    throw new ApiFailure(
      response.status,
      payload?.error?.code || 'REQUEST_FAILED',
      payload?.error?.message || '操作没有完成，请稍后重试。',
      payload?.error?.details,
    );
  }
  if (!payload || !('data' in payload))
    throw new ApiFailure(
      502,
      'INVALID_RESPONSE',
      '服务器返回了无法读取的结果，请刷新状态后核对。',
    );
  return payload.data as T;
}
export const send = <T>(path: string, method: string, body: unknown = {}) =>
  api<T>(path, { method, body: JSON.stringify(body) });
export function errorText(error: unknown) {
  return error instanceof Error ? error.message : '操作没有完成，请重试。';
}
export function dateText(value: string | null | undefined) {
  return value
    ? new Date(value).toLocaleString('zh-CN', {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
      })
    : '—';
}
export function sizeText(bytes: number) {
  return bytes < 1024
    ? `${bytes} B`
    : bytes < 1048576
      ? `${(bytes / 1024).toFixed(1)} KB`
      : `${(bytes / 1048576).toFixed(1)} MB`;
}
export function downloadLocal(name: string, text: string, type = 'text/plain') {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
export async function download(path: string, name: string) {
  const requestSession = session.value;
  const response = await fetch(`/api${path}`, { credentials: 'same-origin' });
  if (!response.ok) {
    if (response.status === 401 && session.value === requestSession)
      session.value = null;
    throw new Error('下载未完成，请重新登录或稍后重试。');
  }
  const url = URL.createObjectURL(await response.blob());
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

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
  if (!response.ok) throw await failure(response, payload, requestSession);
  if (!payload || !('data' in payload))
    throw new ApiFailure(
      502,
      'INVALID_RESPONSE',
      '服务器返回了无法读取的结果，请刷新状态后核对。',
    );
  return payload.data as T;
}
// A download that answered with an error body is read the same way as a normal
// API call, so a step-up challenge keeps its code and the verification entry.
export async function failure(
  response: Response,
  payload: unknown,
  requestSession: unknown,
) {
  if (response.status === 401 && session.value === requestSession)
    session.value = null;
  const body = (
    payload as {
      error?: { code?: string; message?: string; details?: unknown };
    } | null
  )?.error;
  return new ApiFailure(
    response.status,
    body?.code || 'REQUEST_FAILED',
    body?.message || '操作没有完成，请稍后重试。',
    body?.details,
  );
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
export interface DownloadProgress {
  received: number;
  total: number | null;
}
export interface DownloadOptions {
  onProgress?: (progress: DownloadProgress) => void;
  signal?: AbortSignal;
  suggestedName?: string;
}
interface FileWritable {
  write(chunk: Uint8Array): Promise<void>;
  close(): Promise<void>;
  abort?(): Promise<void>;
}
interface FileSink {
  createWritable(): Promise<FileWritable>;
}
export const canStreamToDisk = () =>
  typeof (globalThis as { showSaveFilePicker?: unknown }).showSaveFilePicker ===
  'function';

// A backup can be far larger than a JSON export. When the browser exposes a
// file sink the response is streamed straight to disk, so nothing has to be held
// in memory; otherwise the chunks are collected once. Both paths report progress
// and stop on abort instead of quietly waiting for the whole body.
export async function download(
  path: string,
  name: string,
  options: DownloadOptions = {},
) {
  const requestSession = session.value;
  let sink: FileSink | null = null;
  if (options.suggestedName && canStreamToDisk()) {
    try {
      sink = await (
        globalThis as unknown as {
          showSaveFilePicker: (init: {
            suggestedName: string;
          }) => Promise<FileSink>;
        }
      ).showSaveFilePicker({ suggestedName: options.suggestedName });
    } catch (error) {
      if (error instanceof DOMException && error.name === 'AbortError')
        throw error;
      sink = null;
    }
  }
  let file: FileWritable | null = null;
  const writable = async () => (file ??= await sink!.createWritable());
  const discard = async () => {
    if (file) await file.abort?.().catch(() => {});
    file = null;
  };
  let response: Response;
  try {
    response = await fetch(`/api${path}`, {
      credentials: 'same-origin',
      signal: options.signal,
    });
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError')
      throw error;
    throw new ApiFailure(
      0,
      'NETWORK',
      '无法连接服务器，请检查网络后重试下载。',
    );
  }
  if (!response.ok) {
    if (sink) await sink.createWritable().then((handle) => handle.abort?.());
    // A download that answered with an error body is read the same way as a
    // normal API call, so a step-up challenge keeps its code and entry.
    throw await failure(
      response,
      await response.json().catch(() => null),
      requestSession,
    );
  }
  const declared = Number(response.headers.get('content-length'));
  const total = Number.isFinite(declared) && declared > 0 ? declared : null;
  let received = 0;
  const report = () => options.onProgress?.({ received, total });
  report();
  if (!response.body) {
    const blob = await response.blob();
    received = blob.size;
    report();
    if (sink) {
      await (await writable()).write(new Uint8Array(await blob.arrayBuffer()));
      await (await writable()).close();
    } else saveBlob(blob, name);
    return;
  }
  const reader = response.body.getReader();
  const chunks: BlobPart[] = [];
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      received += value.byteLength;
      report();
      if (sink) await (await writable()).write(value);
      else chunks.push(value.slice().buffer);
    }
    if (sink) await (await writable()).close();
    else saveBlob(new Blob(chunks), name);
  } catch (error) {
    await discard();
    if (error instanceof DOMException && error.name === 'AbortError')
      throw error;
    throw new ApiFailure(
      0,
      'DOWNLOAD_FAILED',
      '下载中断，请重新下载以获得完整备份。',
    );
  }
}
function saveBlob(blob: Blob, name: string) {
  const url = URL.createObjectURL(blob);
  try {
    const a = document.createElement('a');
    a.href = url;
    a.download = name;
    a.click();
  } finally {
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
}

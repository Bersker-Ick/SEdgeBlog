import type { MediaItem, MediaUploadReceipt } from '@sedge/contracts';
import { api, ApiFailure, session } from './api';
export interface MediaUploadProgress {
  loaded: number;
  total: number;
  percent: number;
  phase: 'uploading' | 'verifying';
}
export interface MediaUploadOptions {
  operationId: string;
  alt?: string;
  group?: string;
  storagePolicyId?: string;
  signal?: AbortSignal;
  onProgress?: (progress: MediaUploadProgress) => void;
}
export interface StoredMediaUpload {
  key: string;
  account: string;
  operationId: string;
  file?: File;
  alt: string;
  group: string;
  storagePolicyId?: string;
  digest: string;
  state: 'queued' | 'uploading' | 'unknown' | 'failed' | 'succeeded';
  media?: MediaItem;
  error?: string;
  createdAt: string;
  updatedAt: string;
}
const eventName = 'sedge:media-uploads';
function account() {
  if (!session.value) throw new ApiFailure(401, 'UNAUTHORIZED', '请先登录');
  return `${location.origin}:${session.value.accountId || session.value.username}`;
}
function verifyAccount(expected: string) {
  if (account() !== expected)
    throw new ApiFailure(
      409,
      'ACCOUNT_CHANGED',
      '登录账号已变更，请在原账号中恢复上传',
    );
}
function database(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open('sedge-media-uploads', 1);
    request.onupgradeneeded = () =>
      request.result.createObjectStore('uploads', { keyPath: 'key' });
    request.onsuccess = () => resolve(request.result);
    request.onerror = () =>
      reject(new Error('浏览器无法保存图片，请检查存储空间或浏览器设置后重试'));
  });
}
async function records<T>(
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore) => IDBRequest<T>,
): Promise<T> {
  const db = await database();
  return new Promise((resolve, reject) => {
    const tx = db.transaction('uploads', mode),
      request = run(tx.objectStore('uploads'));
    let value: T;
    request.onsuccess = () => {
      value = request.result;
    };
    tx.oncomplete = () => {
      db.close();
      resolve(value);
    };
    tx.onerror = tx.onabort = () => {
      db.close();
      reject(new Error('图片恢复副本未能保存，请检查浏览器存储空间后重试'));
    };
  });
}
async function save(record: StoredMediaUpload) {
  await records('readwrite', (store) => store.put(record));
  window.dispatchEvent(new Event(eventName));
}
export async function listPendingMediaUploads(): Promise<StoredMediaUpload[]> {
  const owner = account();
  const all = await records<StoredMediaUpload[]>('readonly', (store) =>
    store.getAll(),
  );
  verifyAccount(owner);
  return all
    .filter(
      (record) => record.account === owner && record.state !== 'succeeded',
    )
    .sort((a, b) => a.createdAt.localeCompare(b.createdAt));
}
export async function getMediaUpload(
  operationId: string,
): Promise<StoredMediaUpload | undefined> {
  const owner = account();
  const result = await records<StoredMediaUpload | undefined>(
    'readonly',
    (store) => store.get(`${owner}:${operationId}`),
  );
  verifyAccount(owner);
  return result;
}
export async function discardMediaUpload(operationId: string) {
  const owner = account();
  await records('readwrite', (store) =>
    store.delete(`${owner}:${operationId}`),
  );
  window.dispatchEvent(new Event(eventName));
}
export function onMediaUploadsChanged(listener: () => void) {
  window.addEventListener(eventName, listener);
  return () => window.removeEventListener(eventName, listener);
}
const running = new Map<string, Promise<MediaItem>>();
function transfer(
  record: StoredMediaUpload,
  options: MediaUploadOptions,
): Promise<MediaItem> {
  return new Promise((resolve, reject) => {
    verifyAccount(record.account);
    const xhr = new XMLHttpRequest(),
      form = new FormData();
    if (!record.file) {
      reject(new Error('本机没有找到原文件，请重新选择图片'));
      return;
    }
    form.set('file', record.file);
    form.set('operationId', record.operationId);
    form.set('alt', record.alt);
    form.set('group', record.group);
    if (record.storagePolicyId)
      form.set('storagePolicyId', record.storagePolicyId);
    xhr.open('POST', '/api/admin/media');
    xhr.withCredentials = true;
    xhr.timeout = 120000;
    xhr.setRequestHeader('X-CSRF-Token', session.value!.csrfToken);
    const abort = () => xhr.abort();
    const finish = () => options.signal?.removeEventListener('abort', abort);
    xhr.upload.onprogress = (e) => {
      const total = e.total || record.file!.size;
      options.onProgress?.({
        loaded: e.loaded,
        total,
        percent: Math.min(100, Math.round((e.loaded / total) * 100)),
        phase: e.loaded >= total ? 'verifying' : 'uploading',
      });
    };
    xhr.onload = () => {
      finish();
      let payload;
      try {
        payload = JSON.parse(xhr.responseText);
      } catch {
        reject(
          new ApiFailure(
            502,
            'INVALID_RESPONSE',
            '上传结果无法读取，请核对后重试',
          ),
        );
        return;
      }
      if (xhr.status >= 200 && xhr.status < 300 && payload?.data)
        resolve(payload.data);
      else
        reject(
          new ApiFailure(
            xhr.status,
            payload?.error?.code || 'UPLOAD_FAILED',
            payload?.error?.message || '图片上传尚未完成，请重试',
          ),
        );
    };
    xhr.onerror = xhr.ontimeout = () => {
      finish();
      reject(
        new ApiFailure(
          0,
          'UPLOAD_UNKNOWN',
          '连接中断，上传结果待核对，请使用原记录重试',
        ),
      );
    };
    xhr.onabort = () => {
      finish();
      reject(
        new ApiFailure(
          0,
          'UPLOAD_STOPPED',
          '已停止等待，服务器可能仍在上传；稍后可核对重试',
        ),
      );
    };
    if (options.signal?.aborted) {
      reject(new ApiFailure(0, 'UPLOAD_STOPPED', '已停止等待，可稍后重试'));
      return;
    }
    options.signal?.addEventListener('abort', abort, { once: true });
    xhr.send(form);
  });
}
export async function uploadMediaFile(
  file: File,
  options: MediaUploadOptions,
): Promise<MediaItem> {
  const owner = account(),
    key = `${owner}:${options.operationId}`;
  if (!file.size || file.size > 15 * 1024 * 1024)
    throw new Error('请选择 15 MB 以内的非空图片');
  const digest = Array.from(
    new Uint8Array(
      await crypto.subtle.digest('SHA-256', await file.arrayBuffer()),
    ),
    (byte) => byte.toString(16).padStart(2, '0'),
  ).join('');
  verifyAccount(owner);
  let record = await getMediaUpload(options.operationId);
  if (record && record.digest !== digest)
    throw new Error('该上传记录对应另一张图片，请重新选择');
  if (record?.state === 'succeeded' && record.media) return record.media;
  if (running.has(key)) return running.get(key)!;
  record ??= {
    key,
    account: owner,
    operationId: options.operationId,
    file,
    alt: options.alt || '',
    group: options.group || '',
    storagePolicyId: options.storagePolicyId,
    digest,
    state: 'queued',
    createdAt: new Date().toISOString(),
    updatedAt: new Date().toISOString(),
  };
  const persisted = record;
  const work = (async () => {
    await save(persisted);
    verifyAccount(owner);
    try {
      persisted.state = 'uploading';
      persisted.error = undefined;
      persisted.updatedAt = new Date().toISOString();
      await save(persisted);
      verifyAccount(owner);
      const media = await transfer(persisted, options);
      verifyAccount(owner);
      persisted.state = 'succeeded';
      persisted.media = media;
      persisted.file = undefined;
      persisted.updatedAt = new Date().toISOString();
      await save(persisted);
      verifyAccount(owner);
      return media;
    } catch (error) {
      verifyAccount(owner);
      let media: MediaItem | undefined;
      // Read-only reconciliation also handles a response lost after the server committed.
      if (!(
        error instanceof ApiFailure && [400, 413, 415].includes(error.status)
      )) {
        try {
          media = (
            await api<MediaUploadReceipt>(
              `/admin/media/uploads/${options.operationId}`,
            )
          ).media;
        } catch {
          /* Keep the original recoverable result. */
        }
      }
      verifyAccount(owner);
      if (media) {
        persisted.state = 'succeeded';
        persisted.media = media;
        persisted.file = undefined;
        persisted.error = undefined;
        persisted.updatedAt = new Date().toISOString();
        await save(persisted);
        return media;
      }
      persisted.state =
        error instanceof ApiFailure && [400, 413, 415].includes(error.status)
          ? 'failed'
          : 'unknown';
      persisted.error = error instanceof Error ? error.message : '上传尚未完成';
      persisted.updatedAt = new Date().toISOString();
      await save(persisted);
      throw error;
    }
  })();
  running.set(key, work);
  try {
    return await work;
  } finally {
    running.delete(key);
  }
}
export async function retryMediaUpload(
  operationId: string,
  callbacks: Omit<MediaUploadOptions, 'operationId' | 'alt' | 'group'> = {},
): Promise<MediaItem> {
  const record = await getMediaUpload(operationId);
  if (!record) throw new Error('本机没有找到原文件，请重新选择图片');
  if (record.state === 'succeeded' && record.media) return record.media;
  if (!record.file) throw new Error('本机没有找到原文件，请重新选择图片');
  return uploadMediaFile(record.file, {
    ...callbacks,
    operationId,
    alt: record.alt,
    group: record.group,
  });
}

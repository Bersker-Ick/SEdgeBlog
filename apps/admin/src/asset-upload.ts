import { createSHA256 } from 'hash-wasm';
import {
  ASSET_PART_BYTES,
  type AssetUploadReceipt,
} from '../../../packages/contracts/src/assets';
import { api, send, session, ApiFailure } from './api';
export interface PendingAssetUpload {
  id: string;
  account: string;
  name: string;
  mime: string;
  size: number;
  sha256: string;
  createdAt: string;
  storagePolicyId?: string;
  state: string;
  error?: string;
}
export interface AssetTransferProgress {
  phase: 'hashing' | 'uploading' | 'checking';
  percent: number;
}
const prefix = 'sedge:asset-upload:';
function account() {
  if (!session.value) throw Error('请先登录');
  return `${location.origin}:${session.value.accountId || session.value.username}`;
}
function guard(expected: string) {
  if (account() !== expected)
    throw Error('登录账号已改变，请在原账号中恢复上传');
}
function key(record: PendingAssetUpload) {
  return `${prefix}${record.account}:${record.id}`;
}
function save(record: PendingAssetUpload) {
  localStorage.setItem(key(record), JSON.stringify(record));
}
export function pendingAssets() {
  const owner = account(),
    items: PendingAssetUpload[] = [];
  for (let i = 0; i < localStorage.length; i++) {
    const k = localStorage.key(i);
    if (!k?.startsWith(`${prefix}${owner}:`)) continue;
    try {
      items.push(JSON.parse(localStorage.getItem(k)!));
    } catch {}
  }
  return items.sort((a, b) => a.createdAt.localeCompare(b.createdAt));
}
export function forgetAssetUpload(record: PendingAssetUpload) {
  guard(record.account);
  localStorage.removeItem(key(record));
}
async function createAssetHasher() {
  try {
    return await createSHA256();
  } catch (error) {
    throw new ApiFailure(
      503,
      'ASSET_HASH_UNAVAILABLE',
      '文件校验暂时无法启动，请刷新页面后重试。',
      { cause: error instanceof Error ? error.message : '文件校验组件不可用' },
    );
  }
}
export async function hashAssetFile(
  file: File,
  signal?: AbortSignal,
  onProgress?: (percent: number) => void,
) {
  const hash = await createAssetHasher();
  hash.init();
  for (let offset = 0; offset < file.size; offset += ASSET_PART_BYTES) {
    signal?.throwIfAborted();
    hash.update(
      new Uint8Array(
        await file.slice(offset, offset + ASSET_PART_BYTES).arrayBuffer(),
      ),
    );
    onProgress?.(
      Math.min(
        100,
        Math.round(((offset + ASSET_PART_BYTES) / file.size) * 100),
      ),
    );
  }
  return hash.digest('hex');
}
function part(
  id: string,
  index: number,
  bytes: Blob,
  sha256: string,
  owner: string,
  signal: AbortSignal | undefined,
  onProgress: (loaded: number) => void,
) {
  return new Promise<void>((accept, reject) => {
    guard(owner);
    const xhr = new XMLHttpRequest();
    xhr.open('PUT', `/api/admin/assets/uploads/${id}/parts/${index}`);
    xhr.withCredentials = true;
    xhr.timeout = 90000;
    xhr.setRequestHeader('Content-Type', 'application/octet-stream');
    xhr.setRequestHeader('X-CSRF-Token', session.value!.csrfToken);
    xhr.setRequestHeader('X-Part-SHA256', sha256);
    const abort = () => xhr.abort(),
      clean = () => signal?.removeEventListener('abort', abort);
    xhr.upload.onprogress = (e) => onProgress(e.loaded);
    xhr.onerror = xhr.ontimeout = () => {
      clean();
      reject(new Error('连接中断，已接收的分片会保留，请继续上传'));
    };
    xhr.onabort = () => {
      clean();
      reject(new DOMException('上传已暂停', 'AbortError'));
    };
    xhr.onload = () => {
      clean();
      try {
        guard(owner);
        if (xhr.status === 401) session.value = null;
        let result;
        try {
          result = JSON.parse(xhr.responseText);
        } catch (error) {
          throw new ApiFailure(
            xhr.status,
            'ASSET_UPLOAD_INVALID_RESPONSE',
            xhr.status === 401
              ? '登录已失效，请重新登录后继续上传。'
              : '暂时无法确认分片是否接收，请稍后继续上传，已接收的分片会保留。',
            { cause: error instanceof Error ? error.message : String(error) },
          );
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          if (!result || typeof result !== 'object' || !('data' in result))
            throw new ApiFailure(
              xhr.status,
              'ASSET_UPLOAD_INVALID_RESPONSE',
              '暂时无法确认分片是否接收，请稍后继续上传，已接收的分片会保留。',
            );
          accept();
        } else {
          reject(
            new ApiFailure(
              xhr.status,
              result?.error?.code || 'ASSET_UPLOAD_FAILED',
              result?.error?.message ||
                (xhr.status === 401
                  ? '登录已失效，请重新登录后继续上传。'
                  : '分片未接收，请稍后继续上传。'),
              result?.error?.details,
            ),
          );
        }
      } catch (e) {
        reject(e);
      }
    };
    signal?.addEventListener('abort', abort, { once: true });
    if (signal?.aborted) {
      reject(signal.reason);
      return;
    }
    xhr.send(bytes);
  });
}
export async function transferAsset(
  file: File,
  options: {
    record?: PendingAssetUpload;
    storagePolicyId?: string;
    signal?: AbortSignal;
    onProgress?: (progress: AssetTransferProgress) => void;
  } = {},
) {
  const owner = account();
  let record = options.record;
  try {
    options.onProgress?.({ phase: 'hashing', percent: 0 });
    const sha256 = await hashAssetFile(file, options.signal, (percent) =>
      options.onProgress?.({ phase: 'hashing', percent }),
    );
    guard(owner);
    if (record && (record.sha256 !== sha256 || record.size !== file.size))
      throw Error('所选文件与原上传摘要不同，请重新选择同一文件');
    record ??= {
      id: crypto.randomUUID(),
      account: owner,
      name: file.name,
      mime: file.type,
      size: file.size,
      sha256,
      storagePolicyId: options.storagePolicyId,
      createdAt: new Date().toISOString(),
      state: 'receiving',
    };
    guard(record.account);
    save(record);
    let receipt = await send<AssetUploadReceipt>(
      '/admin/assets/uploads',
      'POST',
      {
        operationId: record.id,
        name: record.name,
        mime: record.mime,
        size: record.size,
        sha256: record.sha256,
        ...(record.storagePolicyId
          ? { storagePolicyId: record.storagePolicyId }
          : {}),
      },
    );
    guard(owner);
    if (receipt.state === 'receiving') {
      const hash = await createAssetHasher();
      let received = receipt.receivedParts.reduce((sum, p) => sum + p.size, 0);
      for (let index = 0; index < receipt.partCount; index++) {
        options.signal?.throwIfAborted();
        const bytes = file.slice(
          index * ASSET_PART_BYTES,
          (index + 1) * ASSET_PART_BYTES,
        );
        hash.init();
        hash.update(new Uint8Array(await bytes.arrayBuffer()));
        const sha = hash.digest('hex'),
          prior = receipt.receivedParts.find((p) => p.part === index);
        if (prior) {
          if (prior.sha256 !== sha)
            throw Error('原文件分片摘要不一致，请重新选择同一文件');
          continue;
        }
        const before = received;
        await part(
          record.id,
          index,
          bytes,
          sha,
          owner,
          options.signal,
          (loaded) =>
            options.onProgress?.({
              phase: 'uploading',
              percent: Math.min(
                100,
                Math.round(((before + loaded) / file.size) * 100),
              ),
            }),
        );
        received += bytes.size;
        guard(owner);
      }
      options.onProgress?.({ phase: 'checking', percent: 100 });
      receipt = await send<AssetUploadReceipt>(
        `/admin/assets/uploads/${record.id}/complete`,
        'POST',
      );
      guard(owner);
    }
    if (['failed', 'cancelled'].includes(receipt.state))
      throw new Error(receipt.error || '此上传未完成，请取消后重新选择文件');
    record.state = receipt.state;
    record.error = receipt.error || undefined;
    save(record);
    if (receipt.state === 'ready') forgetAssetUpload(record);
    return receipt;
  } catch (e) {
    if (record) {
      record.error = e instanceof Error ? e.message : '上传未完成';
      record.state =
        e instanceof DOMException && e.name === 'AbortError'
          ? 'paused'
          : 'failed';
      save(record);
    }
    throw e;
  }
}
export async function refreshAssetUpload(record: PendingAssetUpload) {
  guard(record.account);
  const receipt = await api<AssetUploadReceipt>(
    `/admin/assets/uploads/${record.id}`,
  );
  guard(record.account);
  record.state = receipt.state;
  record.error = receipt.error || undefined;
  if (receipt.state === 'ready') forgetAssetUpload(record);
  else save(record);
  return receipt;
}

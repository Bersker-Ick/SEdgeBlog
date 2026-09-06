import type {
  StoragePolicyPage,
  StoragePolicyView,
  StorageDriver,
} from '../../../packages/contracts/src/storage';
import type { AssetKind } from '../../../packages/contracts/src/assets';
export const storageDriverNames: Record<StorageDriver, string> = {
  oss: '阿里云 OSS',
  cos: '腾讯云 COS',
  s3: 'S3 / S3 兼容存储',
  'local-bundle': '本地保存，随站发布',
};
export const storageKindNames: Record<AssetKind, string> = {
  image: '图片',
  audio: '音频',
  video: '视频',
  pdf: 'PDF',
};
export function usableStoragePolicies(
  page: StoragePolicyPage,
  kind?: AssetKind,
  excludeId?: string,
) {
  return page.items.filter(
    (item) =>
      item.enabled &&
      item.canUse &&
      item.id !== excludeId &&
      (!kind || item.allowedKinds.includes(kind)),
  );
}
export function initialStoragePolicy(
  page: StoragePolicyPage,
  kind?: AssetKind,
  excludeId?: string,
) {
  const items = usableStoragePolicies(page, kind, excludeId);
  return (
    items.find((item) => item.id === page.defaultPolicyId)?.id ||
    items[0]?.id ||
    ''
  );
}
export function isBundledMedia(
  item?: { deliveryMode?: string; url?: string | null } | null,
) {
  return (
    item?.deliveryMode === 'bundled' || !!item?.url?.startsWith('/_media/')
  );
}
export function storageStateText(
  item?: { state?: string; deliveryMode?: string; url?: string | null } | null,
) {
  return isBundledMedia(item) && (!item?.state || item.state === 'ready')
    ? '已保存，待随站发布'
    : '可使用';
}
export function storageSelectionDescription(policy?: StoragePolicyView | null) {
  return policy?.driver === 'local-bundle'
    ? '文件会随文章发布，并占用站点部署容量；较大文件可选择其他存储位置。'
    : '';
}

export interface PendingPublication {
  operationId: string;
  owner: string;
  context: string;
  request: {
    selections: { id: string; revision: number }[];
    targets?: string[];
    reason?: string;
  };
  createdAt: string;
}
const prefix = 'sedge-publish-v1';
const storageKey = (owner: string) => `${prefix}:${encodeURIComponent(owner)}`;

export function publicationStore(
  storage: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>,
  owner: string,
) {
  const key = storageKey(owner);
  const read = (): PendingPublication[] => {
    try {
      const raw = storage.getItem(key);
      if (!raw) return [];
      const parsed = JSON.parse(raw);
      if (!Array.isArray(parsed)) return [];
      return parsed.filter(
        (item): item is PendingPublication =>
          !!item &&
          typeof item.operationId === 'string' &&
          typeof item.context === 'string' &&
          typeof item.createdAt === 'string' &&
          item.request?.owner !== true &&
          Array.isArray(item.request?.selections),
      );
    } catch {
      return [];
    }
  };
  const write = (items: PendingPublication[]) => {
    // The list is a pending-work index, not a content store; dropping it after a
    // failure only costs one extra receipt check.
    storage.setItem(key, JSON.stringify(items.slice(-20)));
  };
  return {
    read,
    remember(pending: PendingPublication) {
      write([
        ...read().filter((item) => item.operationId !== pending.operationId),
        pending,
      ]);
    },
    forget(operationId: string) {
      write(read().filter((item) => item.operationId !== operationId));
    },
    clear() {
      storage.removeItem(key);
    },
  };
}

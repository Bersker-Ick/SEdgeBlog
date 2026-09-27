import type { PendingPublication } from './publication-operations';
import { publicationStore } from './publication-operations';

export interface PublicationReceipt {
  operationId: string;
  releaseId: string;
  generation: number;
  resolved: true;
}
export interface PublicationRequest {
  selections: { id: string; revision: number }[];
  targets?: string[];
  reason?: string;
}
export class UnresolvedPublicationError extends Error {
  constructor(public operationId: string) {
    super(
      '发布结果尚未确认。请在发布记录中核对该操作号，不要直接重新发布，以免产生重复任务。',
    );
  }
}
export interface PublicationQueueDeps {
  storage: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
  send: <T>(path: string, method: string, body: unknown) => Promise<T>;
  api: <T>(path: string) => Promise<T>;
  owner: () => string;
  newOperationId: () => string;
  // A lost response and a server-side failure are the cases where the request may
  // already have committed, so only those are re-read from a receipt. A rejected
  // request is reported as-is so the author can correct it.
  isUnknownResult: (error: unknown) => boolean;
  // 404 means the server holds no receipt; 401 and 403 mean this session may not
  // read one, which is equally not a reason to resend.
  isNotFound: (error: unknown) => boolean;
}

export function createPublicationQueue(deps: PublicationQueueDeps) {
  const store = () => publicationStore(deps.storage, deps.owner());
  const readReceipt = async (
    operationId: string,
  ): Promise<PublicationReceipt | null> => {
    try {
      return await deps.api<PublicationReceipt>(
        `/admin/publish-operations/${encodeURIComponent(operationId)}`,
      );
    } catch (error) {
      if (deps.isNotFound(error)) return null;
      throw error;
    }
  };
  return {
    readReceipt,
    pending: () => store().read(),
    forget: (operationId: string) => store().forget(operationId),
    // An unknown result is never retried with a fresh operation id: that is
    // exactly the case that creates a duplicate release. The original receipt is
    // re-read instead, and an absent receipt leaves the operation pending.
    async queue(
      request: PublicationRequest,
      context: string,
    ): Promise<PublicationReceipt> {
      const owner = deps.owner();
      const operationId = deps.newOperationId();
      store().remember({
        operationId,
        owner,
        context,
        request,
        createdAt: new Date().toISOString(),
      });
      try {
        const receipt = await deps.send<PublicationReceipt>(
          '/admin/publish',
          'POST',
          { operationId, ...request },
        );
        store().forget(operationId);
        return receipt;
      } catch (error) {
        if (!deps.isUnknownResult(error)) throw error;
        const recovered = await readReceipt(operationId);
        if (recovered) {
          store().forget(operationId);
          return recovered;
        }
        throw new UnresolvedPublicationError(operationId);
      }
    },
  };
}
export type PublicationQueue = ReturnType<typeof createPublicationQueue>;
export type { PendingPublication };

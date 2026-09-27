import { createPublicationQueue, type PublicationQueue } from './publication-queue';

interface Session {
  accountId?: string;
  username: string;
}
interface Failure {
  status: number;
}

// Binds the publication queue to the running app. Every dependency is passed in
// so the same implementation runs against the real transport and against the
// component test harnesses.
export function bindPublicationQueue(deps: {
  storage: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
  send: <T>(path: string, method: string, body: unknown) => Promise<T>;
  api: <T>(path: string) => Promise<T>;
  session: { value: Session | null };
  ApiFailure: new (...args: never[]) => Failure;
  newOperationId: () => string;
}): PublicationQueue {
  return createPublicationQueue({
    storage: deps.storage,
    send: deps.send,
    api: deps.api,
    owner: () =>
      deps.session.value?.accountId || deps.session.value?.username || '',
    newOperationId: deps.newOperationId,
    isUnknownResult: (error) =>
      error instanceof deps.ApiFailure &&
      ((error as Failure).status === 0 ||
        (error as Failure).status === 408 ||
        (error as Failure).status >= 500),
    isNotFound: (error) =>
      error instanceof deps.ApiFailure &&
      [401, 403, 404].includes((error as Failure).status),
  });
}

import { renderContent } from '@sedge/render';
import type { AssetMediaManifest } from '../../../packages/contracts/src/assets';

type Request = { id: number; format: 'markdown' | 'html'; body: string; siteUrl: string; mediaManifest: AssetMediaManifest };
// Keep at most the running input and the newest pending input; rapid edits never
// create an unbounded rendering queue. Stale responses are ignored by the caller.
let pending: Request | undefined;
let running = false;
async function drain() {
  if (running) return;
  running = true;
  try {
    while (pending) {
      const { id, format, body, siteUrl, mediaManifest } = pending;
      pending = undefined;
      try {
        const started = performance.now();
        const result = await renderContent(format, body, { siteUrl, mediaManifest });
        self.postMessage({ id, result: { ...result, durationMs: performance.now() - started } });
      } catch {
        self.postMessage({ id, failed: true });
      }
    }
  } finally { running = false; }
}
self.addEventListener('message', (event: MessageEvent<Request>) => {
  pending = event.data;
  void drain();
});

import type { AssetMediaManifest } from '../../../packages/contracts/src/assets';
export interface PreviewContext { siteUrl: string; mediaManifest: AssetMediaManifest }
export interface PreviewResult { html: string; warnings: string[]; siteUrl?: string; durationMs?: number }
export class PreviewRenderer {
  private worker?: Worker;
  private nextId = 0;
  private pending = new Map<number, { resolve: (v: PreviewResult) => void; reject: (e: Error) => void }>();
  constructor(private createWorker = () => new Worker(new URL('./preview-worker.ts', import.meta.url), { type: 'module' })) {}
  render(format: 'markdown' | 'html', body: string, context: PreviewContext, signal: AbortSignal): Promise<PreviewResult> {
    signal.throwIfAborted();
    if (!this.worker) {
      this.worker = this.createWorker();
      this.worker.onmessage = ({ data }) => {
        const pending = this.pending.get(data.id);
        if (!pending) return;
        data.failed ? pending.reject(new Error('Local preview failed')) : pending.resolve(data.result);
      };
      this.worker.onerror = () => this.dispose();
    }
    const id = ++this.nextId;
    return new Promise((resolve, reject) => {
      const finish = () => { clearTimeout(timer); signal.removeEventListener('abort', abort); this.pending.delete(id); };
      const abort = () => { finish(); reject(new DOMException('Preview cancelled', 'AbortError')); };
      const timer = setTimeout(() => { this.dispose(); }, 15000);
      this.pending.set(id, { resolve: value => { finish(); resolve({ ...value, siteUrl: context.siteUrl }); }, reject: error => { finish(); reject(error); } });
      signal.addEventListener('abort', abort, { once: true });
      try { this.worker!.postMessage({ id, format, body, ...context }); } catch (error) { finish(); reject(error); }
    });
  }
  dispose() {
    this.worker?.terminate();
    this.worker = undefined;
    for (const pending of this.pending.values()) pending.reject(new Error('Local preview unavailable'));
    this.pending.clear();
  }
}

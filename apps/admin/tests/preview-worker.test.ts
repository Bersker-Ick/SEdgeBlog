import test from 'node:test';
import assert from 'node:assert/strict';
import { PreviewRenderer } from '../src/preview-renderer.ts';

class WorkerFixture {
  onmessage?: (event: { data: unknown }) => void;
  onerror?: () => void;
  sent: any[] = [];
  terminated = false;
  postMessage(value: unknown) { this.sent.push(value); }
  terminate() { this.terminated = true; }
  answer(id: number, html: string) { this.onmessage?.({ data: { id, result: { html, warnings: [] } } }); }
}
const context = { siteUrl: 'https://example.test', mediaManifest: { images: [], attachments: [] } };
test('preview cancellation rejects stale work while a newer reply can finish', async () => {
  const worker = new WorkerFixture();
  const renderer = new PreviewRenderer(() => worker as unknown as Worker);
  const firstController = new AbortController();
  const first = renderer.render('markdown', 'first', context, firstController.signal);
  const rejection = assert.rejects(first, { name: 'AbortError' });
  firstController.abort();
  await rejection;
  const second = renderer.render('markdown', 'second', context, new AbortController().signal);
  worker.answer(worker.sent[0].id, 'stale result');
  worker.answer(worker.sent[1].id, 'latest result');
  assert.equal((await second).html, 'latest result');
  renderer.dispose();
});
test('worker failure rejects all pending renders and a later attempt starts fresh', async () => {
  const workers: WorkerFixture[] = [];
  const renderer = new PreviewRenderer(() => { const worker = new WorkerFixture(); workers.push(worker); return worker as unknown as Worker; });
  const first = renderer.render('html', '<p>old</p>', context, new AbortController().signal);
  const rejected = assert.rejects(first, /unavailable/);
  workers[0].onerror?.();
  await rejected;
  assert.ok(workers[0].terminated);
  const next = renderer.render('markdown', 'new', context, new AbortController().signal);
  workers[1].answer(workers[1].sent[0].id, 'new');
  assert.equal((await next).siteUrl, context.siteUrl);
  renderer.dispose();
});

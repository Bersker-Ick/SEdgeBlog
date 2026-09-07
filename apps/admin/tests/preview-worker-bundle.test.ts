import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readdir, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { Worker } from 'node:worker_threads';
import { build } from 'vite';
import { renderContent } from '../../../packages/render/src/index.ts';

test(
  'production preview Worker renders the shared contract without DOM globals',
  { timeout: 90_000 },
  async () => {
    const directory = await mkdtemp(join(tmpdir(), 'sedge-preview-worker-'));
    let worker: Worker | undefined;
    try {
      const root = fileURLToPath(new URL('..', import.meta.url));
      await build({
        root,
        configFile: join(root, 'vite.config.ts'),
        logLevel: 'silent',
        build: { outDir: directory, emptyOutDir: true },
      });
      await writeFile(join(directory, 'package.json'), ' {"type":"module"}');
      const entry = (await readdir(join(directory, 'assets'))).find((name) =>
        /^preview-worker-.*\.js$/.test(name),
      );
      assert.ok(
        entry,
        'the application must produce a separate preview Worker',
      );
      const url = pathToFileURL(join(directory, 'assets', entry)).href;
      const bootstrap = `import {parentPort} from 'node:worker_threads';
      if (typeof document !== 'undefined' || typeof DOMParser !== 'undefined') throw Error('test requires a DOM-free worker');
      globalThis.self = {postMessage: data => parentPort.postMessage(data), addEventListener: (type, callback) => {if (type === 'message') parentPort.on('message', data => callback({data}));}};
      await import(${JSON.stringify(url)});
      parentPort.postMessage({ready:true});`;
      worker = new Worker(
        new URL('data:text/javascript,' + encodeURIComponent(bootstrap)),
        { execArgv: [] },
      );
      const next = () =>
        new Promise<any>((resolve, reject) => {
          const message = (value: unknown) => {
            cleanup();
            resolve(value);
          };
          const error = (value: Error) => {
            cleanup();
            reject(value);
          };
          const cleanup = () => {
            worker!.off('message', message);
            worker!.off('error', error);
          };
          worker!.once('message', message);
          worker!.once('error', error);
        });
      assert.deepEqual(await next(), { ready: true });
      const context = {
        siteUrl: 'https://blog.example',
        mediaManifest: {
          schemaVersion: 1 as const,
          images: [],
          attachments: [],
        },
      };
      for (const [index, input] of [
        {
          format: 'markdown' as const,
          body: '# 标题 &copy;\n\n- [x] 完成\n\n|列|值|\n|---|---|\n|A|1|\n\n公式 $x^2 + y^2$\n\n```typescript\nconst value: number = 42;\n```\n\n<script>alert(1)</script>',
        },
        {
          format: 'html' as const,
          body: '<h2>HTML &amp; 实体</h2><p><strong>加粗</strong></p><pre><code class="language-javascript">const answer = 42;</code></pre><img src="https://media.example/photo.png" onerror="alert(1)"><script>alert(1)</script>',
        },
      ].entries()) {
        const response = next();
        worker.postMessage({ id: index + 1, ...input, ...context });
        const value = await response;
        assert.equal(
          value.failed,
          undefined,
          'the bundled Worker must complete real rendering',
        );
        const { durationMs, ...actual } = value.result;
        assert.equal(typeof durationMs, 'number');
        assert.deepEqual(
          actual,
          await renderContent(input.format, input.body, context),
        );
        assert.doesNotMatch(actual.html, /<script|onerror=/);
        assert.match(actual.html, /shiki/);
        if (input.format === 'markdown') assert.match(actual.html, /katex/);
      }
    } finally {
      await worker?.terminate();
      await rm(directory, { recursive: true, force: true });
    }
  },
);

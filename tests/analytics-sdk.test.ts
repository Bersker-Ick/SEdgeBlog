import test from 'node:test';
import assert from 'node:assert/strict';
import { Window } from 'happy-dom';
import { readFile } from 'node:fs/promises';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { webcrypto } from 'node:crypto';

test('analytics SDK counts committed navigation once and ignores hash, mount, preview and privacy opt-out', async () => {
  const win = new Window({ url: 'https://site.example/article' });
  const sent: any[] = [];
  win.document.documentElement.dataset.sedgePreview = 'false';
  win.document.body.innerHTML =
    '<main data-sedge-analytics data-analytics-content="content"></main><form data-subscription></form>';
  const node = win.document.querySelector('main')! as any;
  node.dataset.sedgeAnalytics = JSON.stringify({
    enabled: true,
    siteId: 'site',
    epoch: 'epoch',
    allowedOrigins: ['https://site.example'],
    endpoint: 'https://api.example/api/analytics/events',
    estimateVisitors: true,
    recordSearchTerms: true,
    respectPrivacy: true,
  });
  const source = await readFile(
    'packages/theme-sdk/src/scripts/analytics.ts',
    'utf8',
  );
  const js = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  }).outputText;
  runInNewContext(js, {
    exports: {},
    document: win.document,
    location: win.location,
    navigator: win.navigator,
    sessionStorage: win.sessionStorage,
    localStorage: win.localStorage,
    crypto: webcrypto,
    CustomEvent: win.CustomEvent,
    queueMicrotask,
    AbortSignal,
    URL,
    fetch: async (_url: string, options: any) => {
      sent.push(JSON.parse(options.body));
      return { ok: true };
    },
  });
  await new Promise((resolve) => setImmediate(resolve));
  const count = () =>
    sent.flatMap((b) => b.events).filter((e) => e.eventType === 'pageview')
      .length;
  assert.equal(count(), 1);
  win.document.dispatchEvent(
    new win.CustomEvent('sedge:pageview', { detail: { navigationId: 'next' } }),
  );
  win.document.dispatchEvent(
    new win.CustomEvent('sedge:pageview', { detail: { navigationId: 'next' } }),
  );
  assert.equal(count(), 2);
  win.dispatchEvent(new win.HashChangeEvent('hashchange'));
  win.document.dispatchEvent(new win.CustomEvent('sedge:mount'));
  assert.equal(count(), 2);
  win.document.documentElement.dataset.sedgePreview = 'true';
  win.document.dispatchEvent(
    new win.CustomEvent('sedge:pageview', {
      detail: { navigationId: 'preview' },
    }),
  );
  assert.equal(count(), 2);
  win.document.documentElement.dataset.sedgePreview = 'false';
  Object.defineProperty(win.navigator, 'doNotTrack', {
    value: '1',
    configurable: true,
  });
  win.document.dispatchEvent(
    new win.CustomEvent('sedge:pageview', {
      detail: { navigationId: 'privacy' },
    }),
  );
  assert.equal(count(), 2);
  assert(
    sent.every((b) =>
      b.events.every((e: any) => !('email' in e) && !('body' in e)),
    ),
  );
  assert.equal(sent[0].events[0].sessionId, sent[2].events[0].sessionId);
  await win.happyDOM.close();
});

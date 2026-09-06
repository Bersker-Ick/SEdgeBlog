import test from 'node:test';
import assert from 'node:assert/strict';
import { Window } from 'happy-dom';
import { preparePreviewMedia } from '../src/preview-media.ts';
const version = '11111111-1111-4111-8111-111111111111';
const image = `/_media/${version}/22222222-2222-4222-8222-222222222222.png`;
const other = `/_media/${version}/33333333-3333-4333-8333-333333333333.webp`;
function setup(
  respond?: (path: string, init?: RequestInit) => Promise<Response>,
) {
  const browser = new Window({ url: 'https://blog.test/admin/posts/new' });
  const requests: { path: string; init?: RequestInit }[] = [];
  return {
    requests,
    options: {
      document: browser.document as unknown as Document,
      origin: 'https://blog.test',
      fetch: (async (path: string, init?: RequestInit) => {
        requests.push({ path, init });
        return respond
          ? respond(path, init)
          : new Response(new Uint8Array([1, 2, 3]), {
              headers: { 'content-type': 'image/png' },
            });
      }) as typeof fetch,
    },
  };
}
test('preview fetches only strict same-origin bundled images and deduplicates src, srcset and poster', async () => {
  const h = setup();
  const body = `<img src="${image}" srcset="${image} 1x, ${other} 2x"><picture><source srcset="https://blog.test${image} 1x"></picture><video src="https://media.test/clip.mp4" poster="${other}"></video><img src="https://external.test${image}"><img src="${image}?token=secret"><img src="/_media/invalid/file.png"><img srcset="data:image/png;base64,AA== 1x">`;
  const result = await preparePreviewMedia(body, h.options);
  assert.deepEqual(
    h.requests.map((r) => r.path),
    [image, other],
  );
  for (const request of h.requests)
    assert.deepEqual(
      { ...request.init, signal: undefined },
      {
        credentials: 'same-origin',
        mode: 'same-origin',
        redirect: 'error',
        cache: 'no-store',
        signal: undefined,
      },
    );
  assert.ok(result.html.includes('src="data:image/png;base64,AQID"'));
  assert.match(
    result.html,
    /srcset="data:image\/png;base64,AQID 1x, data:image\/png;base64,AQID 2x"/,
  );
  assert.ok(result.html.includes('srcset="data:image/png;base64,AA== 1x"'));
  assert.ok(result.html.includes(`https://external.test${image}`));
  assert.ok(body.includes(`src="${image}"`));
  result.dispose();
  result.dispose();
  assert.equal(result.html, '');
});
test('preview provides authenticated asset playback links without buffering local audio and video', async () => {
  const h = setup();
  const result = await preparePreviewMedia(
    `<video controls poster="${image}"><source src="${other.replace('.webp', '.mp4')}"></video><audio src="${image.replace('.png', '.mp3')}"></audio>`,
    h.options,
  );
  assert.equal(h.requests.length, 0);
  assert.ok(result.html.includes(`/admin/media?versionId=${version}`));
  assert.match(result.html, /在素材详情中播放视频/);
  assert.match(result.html, /在素材详情中播放音频/);
  assert.match(result.html, /rel="noopener noreferrer"/);
  assert.doesNotMatch(result.html, /<(?:video|audio)/);
});
test('preview rejects wrong MIME and excessive images without returning partial image data', async () => {
  const h = setup(
    async (path) =>
      new Response('contents', {
        headers: { 'content-type': path === image ? 'image/png' : 'text/html' },
      }),
  );
  await assert.rejects(
    preparePreviewMedia(`<img src="${image}"><img src="${other}">`, h.options),
    /文件类型不匹配/,
  );
  const tooLarge = setup(
    async () =>
      new Response('contents', {
        headers: {
          'content-type': 'image/png',
          'content-length': String(26 * 1024 * 1024),
        },
      }),
  );
  await assert.rejects(
    preparePreviewMedia(`<img src="${image}">`, tooLarge.options),
    /图片较大/,
  );
});
test('preview abort rejects without returning partial image data', async () => {
  const controller = new AbortController();
  const h = setup(async (path) => {
    if (path === other) controller.abort();
    return new Response('contents', {
      headers: { 'content-type': 'image/png' },
    });
  });
  await assert.rejects(
    preparePreviewMedia(`<img src="${image}"><img src="${other}">`, {
      ...h.options,
      signal: controller.signal,
    }),
    (error) => error instanceof DOMException && error.name === 'AbortError',
  );
});

test('preview encodes image bytes across block boundaries without changing their content', async () => {
  const bytes = new Uint8Array(50003);
  for (let i = 0; i < bytes.length; i++) bytes[i] = i % 256;
  const h = setup(
    async () =>
      new Response(bytes, { headers: { 'content-type': 'image/webp' } }),
  );
  const result = await preparePreviewMedia(`<img src="${other}">`, h.options);
  const base64 = result.html.match(/data:image\/webp;base64,([^"]+)/)![1]!;
  assert.deepEqual(Buffer.from(base64, 'base64'), Buffer.from(bytes));
  result.dispose();
  assert.equal(result.html, '');
});
test('preview normalizes local suffixes and the configured site origin without fetching external URLs', async () => {
  const h = setup(),
    siteUrl = 'https://reader.test';
  const variants = [
      `${image}?v=1`,
      `${image}#view`,
      `${siteUrl}${image}?v=1#view`,
      `//reader.test${other}#view`,
    ],
    external = `https://outside.test${image}?v=1#view`,
    body = [...variants, external].map((src) => `<img src="${src}">`).join('');
  const result = await preparePreviewMedia(body, { ...h.options, siteUrl });
  assert.deepEqual(
    h.requests.map((r) => r.path),
    [image, other],
  );
  assert.equal(
    (result.html.match(/src="data:image\/png;base64,AQID"/g) || []).length,
    4,
  );
  assert.ok(result.html.includes(external));
  assert.ok(body.includes(`${siteUrl}${image}?v=1#view`));
  result.dispose();
});

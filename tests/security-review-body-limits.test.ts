import test from 'node:test';
import assert from 'node:assert/strict';
import { createApp } from '../apps/server/src/app.ts';
import { openDb } from '../apps/server/src/db.ts';

test('small security endpoints stop chunked bodies before the global upload buffer', async () => {
  const db = openDb(':memory:');
  try {
    const app = createApp(db);
    for (const path of ['/api/auth/login', '/api/admin/security/step-up']) {
      let chunksRead = 0;
      const body = new ReadableStream<Uint8Array>(
        {
          pull(controller) {
            chunksRead++;
            controller.enqueue(new Uint8Array(16 * 1024));
            if (chunksRead === 128) controller.close();
          },
        },
        { highWaterMark: 0 },
      );
      const response = await app.fetch(
        new Request(`http://localhost:3000${path}`, {
          method: 'POST',
          headers: {
            'content-type': 'application/json',
            origin: 'http://localhost:3000',
          },
          body,
          duplex: 'half',
        } as RequestInit),
      );
      assert.equal(response.status, 413, path);
      assert.ok(
        chunksRead <= 5,
        `${path} buffered ${chunksRead * 16} KiB before rejecting`,
      );
    }
  } finally {
    db.close();
  }
});

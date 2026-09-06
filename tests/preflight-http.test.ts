import test from 'node:test';
import assert from 'node:assert/strict';
import { openDb } from '../apps/server/src/db.ts';
import { createApp } from '../apps/server/src/app.ts';
import { SiteSettingsSchema } from '../packages/contracts/src/index.ts';

test('site URLs with a trailing slash or path allow the actual reader Origin', async () => {
  const db = openDb(':memory:');
  try {
    const app = createApp(db);
    const origin = 'https://reader.example.invalid';
    for (const siteUrl of [origin + '/', origin + '/blog/']) {
      db.prepare('UPDATE settings SET value=? WHERE id=1').run(
        JSON.stringify(SiteSettingsSchema.parse({ siteUrl })),
      );
      const preflight = await app.request('/api/public/visitor', {
        method: 'OPTIONS',
        headers: { Origin: origin, 'Access-Control-Request-Method': 'POST' },
      });
      assert.equal(
        preflight.headers.get('access-control-allow-origin'),
        origin,
      );
      const response = await app.request('/api/public/visitor', {
        method: 'POST',
        headers: { Origin: origin },
      });
      assert.equal(response.status, 201);
      assert.equal(response.headers.get('access-control-allow-origin'), origin);
      assert.equal(
        (
          await app.request('/api/public/visitor', {
            method: 'POST',
            headers: { Origin: 'https://untrusted.example.invalid' },
          })
        ).status,
        403,
      );
    }
  } finally {
    db.close();
  }
});

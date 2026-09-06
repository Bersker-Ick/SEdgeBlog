import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, cp, readFile, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { openDb } from '../apps/server/src/db.ts';
import {
  getThemeState,
  installTheme,
  saveThemeConfig,
  copyThemeConfig,
} from '../apps/server/src/themes.ts';
import { packTheme } from '../packages/theme-tools/src/index.ts';

test('server theme upgrades retain valid nested values, report changed leaves and keep revision checks', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-dream-upgrade-'));
  const db = openDb(join(directory, 'blog.sqlite'));
  try {
    getThemeState(db);
    const source = join(directory, 'theme');
    await cp('themes/paper', source, { recursive: true });
    const manifest = JSON.parse(
      await readFile(join(source, 'theme.json'), 'utf8'),
    );
    manifest.id = 'test.dream-upgrade';
    manifest.version = '1.0.0';
    const text = (title: string, value: string) => ({
      type: 'string',
      title,
      default: value,
    });
    const schema = {
      type: 'object',
      additionalProperties: false,
      properties: {
        background: {
          type: 'object',
          title: '背景',
          default: {},
          additionalProperties: false,
          properties: {
            image: text('背景图片', ''),
            removed: text('旧字段', ''),
            size: { type: 'number', title: '尺寸', default: 10, maximum: 100 },
          },
        },
      },
    };
    await writeFile(join(source, 'theme.json'), JSON.stringify(manifest));
    await writeFile(
      join(source, 'settings.schema.json'),
      JSON.stringify(schema),
    );
    const old = await installTheme(
      db,
      await packTheme(source),
      'fixture-owner',
    );
    saveThemeConfig(db, old.packageDigest, old.config.revision, {
      background: {
        image: 'https://example.org/keep.jpg',
        removed: 'legacy',
        size: 80,
      },
    });
    manifest.version = '1.1.0';
    const nextSchema = structuredClone(schema) as any;
    delete nextSchema.properties.background.properties.removed;
    nextSchema.properties.background.properties.size.maximum = 50;
    nextSchema.properties.background.properties.dark = text('暗色图片', '');
    await writeFile(join(source, 'theme.json'), JSON.stringify(manifest));
    await writeFile(
      join(source, 'settings.schema.json'),
      JSON.stringify(nextSchema),
    );
    const next = await installTheme(
      db,
      await packTheme(source),
      'fixture-owner',
    );
    const copied = copyThemeConfig(
      db,
      next.packageDigest,
      old.packageDigest,
      next.config.revision,
    );
    assert.deepEqual(copied.theme.config.options, {
      background: { image: 'https://example.org/keep.jpg', size: 10, dark: '' },
    });
    assert.deepEqual(copied.resetFields.sort(), [
      'background.removed',
      'background.size',
    ]);
    assert.throws(
      () =>
        copyThemeConfig(
          db,
          next.packageDigest,
          old.packageDigest,
          next.config.revision,
        ),
      { code: 'THEME_CONFIG_CONFLICT' },
    );
    const original = getThemeState(db).themes.find(
      (theme) => theme.packageDigest === old.packageDigest,
    )!;
    assert.equal((original.config.options.background as any).size, 80);
  } finally {
    db.close();
    await rm(directory, { recursive: true, force: true });
  }
});

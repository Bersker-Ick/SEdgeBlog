import test from 'node:test';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import {
  ContentInputSchema,
  SiteSettingsSchema,
  WritingTemplateInputSchema,
} from '../packages/contracts/src/index.ts';

test('unknown code languages cannot poison later rendering in the same process', async () => {
  // Isolate Shiki's singleton: one failed initialization must not contaminate this test runner.
  await promisify(execFile)(process.execPath, [
    '--import',
    'tsx',
    '--input-type=module',
    '-e',
    `
    import assert from 'node:assert/strict';
    import {renderContent} from './packages/render/src/index.ts';
    for (const language of ['constructor', 'toString', '__proto__', 'hasOwnProperty', 'typescript']) {
      const rendered = await renderContent('markdown', '\u0060\u0060\u0060' + language + '\\nconst answer = 42;\\n\u0060\u0060\u0060');
      assert.match(rendered.html, /answer/);
      assert.match(rendered.html, /shiki/);
    }
  `,
  ]);
});

test('public settings reject unusable origins and URLs containing credentials', () => {
  for (const url of [
    'javascript:alert(1)',
    'ftp://example.test',
    'https://',
    'https://user:secret@example.test',
    'https://example.test/\npath',
  ]) {
    assert.equal(
      SiteSettingsSchema.safeParse({ siteUrl: url }).success,
      false,
      url,
    );
    assert.equal(
      SiteSettingsSchema.safeParse({ apiUrl: url }).success,
      false,
      url,
    );
    assert.equal(
      ContentInputSchema.safeParse({
        title: '示例',
        path: '/example',
        body: '',
        cover: url,
      }).success,
      false,
      url,
    );
  }
  assert.equal(
    SiteSettingsSchema.safeParse({
      siteUrl: 'https://example.test/blog/',
      apiUrl: 'https://api.example.test/',
    }).success,
    true,
  );
  assert.equal(SiteSettingsSchema.safeParse({ apiUrl: '' }).success, true);
  for (const apiUrl of [
    'https://api.example.test/?token=secret',
    'https://api.example.test/#api',
  ])
    assert.equal(SiteSettingsSchema.safeParse({ apiUrl }).success, false);
  for (const href of [
    '/\\untrusted.example/path',
    'https://user:secret@example.test',
    'https://',
  ])
    assert.equal(
      SiteSettingsSchema.safeParse({ navigation: [{ label: '链接', href }] })
        .success,
      false,
    );
});

test('templates and content accept the same local media cover including query and fragment', () => {
  const cover =
    '/_media/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb.webp?v=1#photo';
  const template = WritingTemplateInputSchema.parse({
    name: '本地封面',
    body: '正文',
    defaultMetadata: { cover },
  });
  const content = ContentInputSchema.parse({
    title: '文章',
    path: '/example',
    body: template.body,
    ...template.defaultMetadata,
  });
  assert.equal(content.cover, cover);
  for (const bad of [
    'javascript:alert(1)',
    'https://user:secret@example.test/a.png',
  ]) {
    assert.equal(
      WritingTemplateInputSchema.safeParse({
        name: '错误封面',
        body: '',
        defaultMetadata: { cover: bad },
      }).success,
      false,
    );
  }
});

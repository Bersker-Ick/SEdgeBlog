import test from 'node:test';
import assert from 'node:assert/strict';
import { excerptFromText } from '../apps/site/src/lib/excerpt.ts';
import { renderContent } from '../packages/render/src/index.ts';

test('missing migration summaries use visible sanitized text and avoid repeating the title', async () => {
  const rendered = await renderContent(
    'html',
    '<h1>旧文章</h1><p>第一段 <strong>内容</strong></p><script>PRIVATE_SCRIPT</script><p>第二段</p>',
  );
  const summary = excerptFromText(rendered.text, '旧文章');
  assert.match(summary, /^第一段 内容/);
  assert.match(summary, /第二段/);
  assert.doesNotMatch(summary, /PRIVATE_SCRIPT|<[^>]+>/);
});

test('summary bounds count Unicode characters without cutting emoji', () => {
  assert.equal(excerptFromText('🙂🙂🙂', '', 2), '🙂🙂…');
  assert.equal(excerptFromText('标题\n\n', '标题'), '');
  assert.equal(excerptFromText(' a\n b\t c ', ''), 'a b c');
});

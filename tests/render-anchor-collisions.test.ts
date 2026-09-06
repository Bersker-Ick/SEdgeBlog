import test from 'node:test';
import assert from 'node:assert/strict';
import { renderContent } from '../packages/render/src/index.ts';

test('标题原有数字后缀不与重复标题生成相同锚点', async () => {
  for (const headings of [
    ['foo', 'foo', 'foo-2', 'foo'],
    ['foo-2', 'foo', 'foo', 'foo-2'],
    ['章节', '章节', '章节-2', '章节-2'],
  ]) {
    const rendered = await renderContent(
      'html',
      headings
        .map(
          (heading, index) =>
            `<a href="#old-${index}">跳转</a><h2 id="old-${index}">${heading}</h2>`,
        )
        .join(''),
    );
    const ids = rendered.toc.map((item) => item.id);
    assert.equal(new Set(ids).size, headings.length);
    for (const id of ids) {
      assert.ok(rendered.html.includes(`href="#${id}"`));
      assert.equal(rendered.html.split(`id="${id}"`).length - 1, 1);
    }
  }
});

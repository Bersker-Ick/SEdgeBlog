import test from 'node:test';
import assert from 'node:assert/strict';
import {
  contentTypeLabel,
  htmlToText,
  searchStatus,
  toSearchResult,
} from '../packages/theme-sdk/src/search-results.ts';

const origin = 'https://blog.example.com';

test('内容类型有中文名，未知类型不显示徽标', () => {
  assert.equal(contentTypeLabel('post'), '文章');
  assert.equal(contentTypeLabel('moment'), '瞬间');
  assert.equal(contentTypeLabel('album'), '相册');
  assert.equal(contentTypeLabel('link'), '友链');
  assert.equal(contentTypeLabel('page'), '页面');
  assert.equal(contentTypeLabel(undefined), '');
  assert.equal(contentTypeLabel('unknown'), '');
});

test('高亮片段转纯文本并解码实体', () => {
  assert.equal(
    htmlToText('前文 <mark>许可证</mark> 配置 &amp; 报错'),
    '前文 许可证 配置 & 报错',
  );
  assert.equal(htmlToText('a&#39;b'), "a'b");
  assert.equal(htmlToText('x&#x4e2d;y'), 'x中y');
  assert.equal(htmlToText('<script>alert(1)</script>安全'), 'alert(1)安全');
  assert.equal(htmlToText(''), '');
  // 摘录从匹配处截断时常以标点开头，展示前要剪掉。
  assert.equal(htmlToText('，这是后半句'), '这是后半句');
  assert.equal(htmlToText('）。下一句'), '下一句');
  assert.equal(htmlToText('。'), '');
});

test('命中归一化：保留路径与锚点，标题缺失时退回路径', () => {
  const item = toSearchResult(
    {
      url: '/moments/display#moment-a',
      excerpt: '换了新的 <mark>显示器</mark>',
      meta: { title: '换了新的显示器', type: 'moment' },
    },
    origin,
  );
  assert.deepEqual(item, {
    href: '/moments/display#moment-a',
    title: '换了新的显示器',
    type: '瞬间',
    excerpt: '换了新的 显示器',
  });

  const noTitle = toSearchResult({ url: '/archives/250' }, origin);
  assert.equal(noTitle!.title, '/archives/250');
  assert.equal(noTitle!.type, '');
});

test('跨站与非法地址被丢弃', () => {
  assert.equal(
    toSearchResult({ url: 'https://evil.example.com/x' }, origin),
    null,
  );
  assert.equal(toSearchResult({ url: '' }, origin), null);
  assert.equal(toSearchResult({}, origin), null);
});

test('状态行区分无结果、截断与完整', () => {
  assert.match(searchStatus(0, 0), /没有找到/);
  assert.equal(searchStatus(5, 30), '找到 5 条结果。');
  assert.equal(searchStatus(42, 30), '找到 42 条结果，显示前 30 条。');
});

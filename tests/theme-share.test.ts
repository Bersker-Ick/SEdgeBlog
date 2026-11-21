import test from 'node:test';
import assert from 'node:assert/strict';
import {
  normalizeShareChannels,
  shareHref,
  SHARE_CHANNELS,
} from '../packages/theme-sdk/src/share-links.ts';
import {
  POSTER_HEIGHT,
  POSTER_WIDTH,
  posterFilename,
  shortUrl,
  wrapText,
} from '../packages/theme-sdk/src/share-poster.ts';

const url = 'https://blog.example.com/archives/中文标题?x=1&y=2';
const title = '一篇「带引号」的文章 & more';

test('分享渠道默认全部开启并按配置过滤', () => {
  assert.deepEqual(normalizeShareChannels(undefined), [...SHARE_CHANNELS]);
  assert.deepEqual(normalizeShareChannels(['weibo', 'qq']), ['weibo', 'qq']);
  assert.deepEqual(normalizeShareChannels(['qq', 'qq', 'nope', 1]), ['qq']);
  assert.deepEqual(normalizeShareChannels([]), []);
});

test('分享链接对地址与标题完整编码', () => {
  for (const channel of ['qq', 'qzone', 'weibo'] as const) {
    const href = shareHref(channel, url, title)!;
    assert.match(href, /^https:\/\/[a-z.]+\//);
    assert(!href.includes('中文标题'), `${channel} 未编码地址`);
    assert(!href.includes('&more'), `${channel} 未编码标题`);
    assert(href.includes(encodeURIComponent(url)));
    assert(href.includes(encodeURIComponent(title)));
  }
});

test('微信与复制链接不产生跳转地址', () => {
  assert.equal(shareHref('wechat', url, title), null);
  assert.equal(shareHref('link', url, title), null);
});

test('海报尺寸固定为 3:4，文件名去掉非法字符', () => {
  assert.equal(POSTER_WIDTH, 1080);
  assert.equal(POSTER_HEIGHT, 1440);
  assert.equal(POSTER_WIDTH / POSTER_HEIGHT, 0.75);
  assert.equal(
    posterFilename('Sorkai', 'Quartus II / 安装:教程'),
    'Sorkai-Quartus II 安装 教程.png',
  );
  assert.equal(posterFilename('', ''), 'poster-poster.png');
  assert(posterFilename('  站点  ', '标题'.repeat(80)).length < 90);
});

test('海报上的地址去协议并保留路径', () => {
  assert.equal(shortUrl('https://www.sorkai.com/'), 'www.sorkai.com');
  assert.equal(
    shortUrl('https://www.sorkai.com/archives/quartusall'),
    'www.sorkai.com/archives/quartusall',
  );
  assert.equal(shortUrl('not a url'), 'not a url');
});

test('中文按字折行，英文不拆词，超行加省略号', () => {
  // 假宽度：每个字符 10px
  const measure = (text: string) => text.length * 10;
  const one = wrapText(measure, '一二三四五六', 30, 3);
  assert.deepEqual(one.lines, ['一二三', '四五六']);
  assert.equal(one.truncated, false);

  const english = wrapText(measure, 'Pagefind search indexing', 80, 3);
  // 断行只能发生在词之间：拼回去必须与原文一致，单词被切成两半时不可能相等。
  assert.equal(english.lines.join(' '), 'Pagefind search indexing');
  assert(english.lines.includes('Pagefind'));

  const clipped = wrapText(measure, '一二三四五六七八九十', 30, 2);
  assert.equal(clipped.lines.length, 2);
  assert.equal(clipped.truncated, true);
  assert(clipped.lines[1].endsWith('…'));
  assert(clipped.lines[1].length <= 3);
});

import test from 'node:test';
import assert from 'node:assert/strict';
import {
  COMMENT_EMOJIS,
  insertAtCursor,
  type EmojiField,
} from '../packages/theme-sdk/src/emoji.ts';

function field(
  value: string,
  start: number,
  end = start,
  max = 5000,
): EmojiField {
  return {
    value,
    selectionStart: start,
    selectionEnd: end,
    maxLength: max,
    setSelectionRange(nextStart, nextEnd) {
      this.selectionStart = nextStart;
      this.selectionEnd = nextEnd;
    },
  };
}

test('表情在光标处插入并把光标移到表情之后', () => {
  const text = field('你好世界', 2);
  assert.equal(insertAtCursor(text, '👍'), true);
  assert.equal(text.value, '你好👍世界');
  assert.equal(text.selectionStart, 4);
  assert.equal(text.selectionEnd, 4);
});

test('选中一段文字时表情替换选区', () => {
  // 「前文后文」：选中第 2、3 个字（文、后），表情替换这两个字。
  const text = field('前文后文', 1, 3);
  assert.equal(insertAtCursor(text, '🎉'), true);
  assert.equal(text.value, '前🎉文');
  assert.equal(text.selectionStart, 3);
});

test('没有光标位置时追加到末尾', () => {
  const text = field('已写内容', null as unknown as number);
  assert.equal(insertAtCursor(text, '☕'), true);
  assert.equal(text.value, '已写内容☕');
});

test('超出字数上限时拒绝插入且不改动内容', () => {
  const text = field('12345', 5, 5, 6);
  assert.equal(insertAtCursor(text, '🔥'), false);
  assert.equal(text.value, '12345');
  assert.equal(insertAtCursor(text, ''), false);
});

test('表情集合没有重复项，且都是可直接提交的 Unicode 字符', () => {
  assert.equal(new Set(COMMENT_EMOJIS).size, COMMENT_EMOJIS.length);
  for (const emoji of COMMENT_EMOJIS) {
    assert(emoji.length >= 1 && emoji.length <= 4, `异常表情：${emoji}`);
    assert(!/\s/.test(emoji), `表情不含空白：${emoji}`);
  }
});

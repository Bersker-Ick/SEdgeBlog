/** 评论表情：只放 Unicode 字符，不引入图片或第三方表情包。 */

export const COMMENT_EMOJIS = [
  '😀',
  '😄',
  '😂',
  '🤣',
  '😊',
  '😍',
  '🤔',
  '😅',
  '😢',
  '😭',
  '😡',
  '👍',
  '👎',
  '👏',
  '🙏',
  '🎉',
  '🔥',
  '💡',
  '✅',
  '❌',
  '❤️',
  '🚀',
  '☕',
  '🌱',
] as const;

export type CommentEmoji = (typeof COMMENT_EMOJIS)[number];

/** 插入表情所需的最小输入框能力，便于在无 DOM 的环境里测试。 */
export interface EmojiField {
  value: string;
  selectionStart: number | null;
  selectionEnd: number | null;
  maxLength: number;
  setSelectionRange(start: number, end: number): void;
}

/**
 * 在光标处插入表情，返回是否成功。
 * 超出 maxLength 时整段放弃，而不是截断——半截表情没有意义。
 */
export function insertAtCursor(field: EmojiField, text: string): boolean {
  if (!text) return false;
  const start = field.selectionStart ?? field.value.length;
  const end = field.selectionEnd ?? start;
  const next = field.value.slice(0, start) + text + field.value.slice(end);
  if (field.maxLength > 0 && next.length > field.maxLength) return false;
  field.value = next;
  const caret = start + text.length;
  field.setSelectionRange(caret, caret);
  return true;
}

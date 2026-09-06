/** Use rendered text, never raw HTML or Markdown, for an omitted migration summary. */
export function excerptFromText(
  text: string,
  title: string,
  limit = 180,
): string {
  let value = text.replace(/\s+/gu, ' ').trim();
  const normalizedTitle = title.replace(/\s+/gu, ' ').trim();
  if (normalizedTitle && value.startsWith(normalizedTitle))
    value = value.slice(normalizedTitle.length).trim();
  const characters = Array.from(value);
  return characters.length > limit
    ? characters.slice(0, limit).join('') + '…'
    : value;
}

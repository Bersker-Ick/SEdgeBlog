import { unified } from 'unified';
import remarkParse from 'remark-parse';
import remarkGfm from 'remark-gfm';
import remarkMath from 'remark-math';
import type { EditorPreflight } from '../../../../packages/contracts/src/editor.ts';
export interface MarkdownNode {
  type: string;
  value?: string;
  children?: MarkdownNode[];
  position?: { start: { offset?: number }; end: { offset?: number } };
  [key: string]: unknown;
}
export interface SourceBlock {
  from: number;
  to: number;
  raw: string;
  leading: string;
  node: MarkdownNode;
  protected: boolean;
  reason: string;
}
export interface SourceDocument {
  body: string;
  blocks: SourceBlock[];
  tail: string;
  preflight: EditorPreflight;
}
const processor = unified().use(remarkParse).use(remarkGfm).use(remarkMath);
export function markdownTree(body: string): MarkdownNode {
  return processor.parse(body) as unknown as MarkdownNode;
}
const unsupported = new Set([
  'html',
  'definition',
  'linkReference',
  'imageReference',
  'footnoteDefinition',
  'footnoteReference',
  'yaml',
  'toml',
  'mdxJsxFlowElement',
  'mdxjsEsm',
  'mdxFlowExpression',
  'mdxTextExpression',
]);
function descendants(node: MarkdownNode): MarkdownNode[] {
  return [node, ...(node.children || []).flatMap(descendants)];
}
export function protectedReason(node: MarkdownNode, raw: string) {
  const nested = descendants(node);
  if (nested.some((item) => item.type === 'html')) return 'HTML 原文';
  if (nested.some((item) => item.type.startsWith('footnote')))
    return '脚注原文';
  if (
    nested.some((item) =>
      ['definition', 'linkReference', 'imageReference'].includes(item.type),
    )
  )
    return '引用链接原文';
  if (nested.some((item) => unsupported.has(item.type))) return '扩展语法原文';
  if (nested.some((item) => item.type === 'code' && item.meta))
    return '带附加参数的代码';
  if (/(^|\n)\s*(?:::|\{[%{]|\[\^[^\]]+\]:)/.test(raw)) return '扩展语法原文';
  return '';
}
export function analyzeSource(body: string): SourceDocument {
  const tree = markdownTree(body),
    blocks: SourceBlock[] = [];
  let previous = 0;
  for (const node of tree.children || []) {
    const from = node.position?.start.offset,
      to = node.position?.end.offset;
    if (from === undefined || to === undefined)
      throw new Error('无法定位原文片段');
    const raw = body.slice(from, to),
      reason = protectedReason(node, raw);
    blocks.push({
      from,
      to,
      raw,
      leading: body.slice(previous, from),
      node,
      protected: !!reason,
      reason,
    });
    previous = to;
  }
  return {
    body,
    blocks,
    tail: body.slice(previous),
    preflight: {
      editable: true,
      sourceBlocks: blocks.filter((block) => block.protected).length,
      issues: [],
    },
  };
}
export function protectTree(
  tree: MarkdownNode,
  body: string,
  extraProtected: Map<string, string> = new Map(),
) {
  for (let index = 0; index < (tree.children?.length || 0); index++) {
    const node = tree.children![index],
      from = node.position?.start.offset,
      to = node.position?.end.offset;
    if (from === undefined || to === undefined) continue;
    const raw = body.slice(from, to),
      reason = extraProtected.get(raw) || protectedReason(node, raw);
    if (reason)
      tree.children![index] = {
        type: 'sedgeSource',
        value: raw,
        reason,
        position: node.position,
      };
  }
  return tree;
}
export function normalizedTree(node: MarkdownNode): unknown {
  const output: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(node)) {
    if (['position', 'data'].includes(key) || value === undefined) continue;
    if (key === 'align' && node.type === 'table') {
      output[key] = (value as unknown[]).map((value) => value || 'left');
      continue;
    }
    if (key === 'children')
      output[key] = (value as MarkdownNode[]).map(normalizedTree);
    else output[key] = value;
  }
  return output;
}
export function sameMarkdownStructure(before: string, after: string) {
  return (
    JSON.stringify(normalizedTree(markdownTree(before))) ===
    JSON.stringify(normalizedTree(markdownTree(after)))
  );
}
function rawAtoms(body: string) {
  return descendants(markdownTree(body))
    .filter(
      (node) =>
        [
          'inlineCode',
          'code',
          'inlineMath',
          'math',
          'image',
          'link',
          'html',
        ].includes(node.type) &&
        node.position?.start.offset !== undefined &&
        node.position?.end.offset !== undefined,
    )
    .map((node) => ({
      node,
      from: node.position!.start.offset!,
      to: node.position!.end.offset!,
      key: JSON.stringify(normalizedTree(node)),
    }));
}
// Keep unchanged code/math/media/link spelling even when their enclosing paragraph was edited.
export function retainAtomicSource(before: string, after: string) {
  const original = rawAtoms(before),
    used = new Set<number>(),
    edits: { from: number; to: number; text: string }[] = [];
  for (const current of rawAtoms(after)) {
    const index = original.findIndex(
      (item, i) => !used.has(i) && item.key === current.key,
    );
    if (index < 0) continue;
    used.add(index);
    const previous = original[index]!;
    if (
      edits.some((edit) => current.from >= edit.from && current.to <= edit.to)
    )
      continue;
    edits.push({
      from: current.from,
      to: current.to,
      text: before.slice(previous.from, previous.to),
    });
  }
  let result = after;
  for (const edit of edits.sort((a, b) => b.from - a.from))
    result = result.slice(0, edit.from) + edit.text + result.slice(edit.to);
  return result;
}

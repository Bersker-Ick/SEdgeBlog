import { Fragment, type Node as ProseNode } from '@milkdown/kit/prose/model';
import type { Mapping } from '@milkdown/kit/prose/transform';
import {
  analyzeSource,
  retainAtomicSource,
  markdownTree,
  type MarkdownNode,
  type SourceBlock,
} from './source';
export interface PreservedBlock {
  node: ProseNode;
  raw: string;
  leading: string;
  from: number;
  to: number;
  position: number;
}
export class LosslessMarkdown {
  body: string;
  blocks: PreservedBlock[] = [];
  tail: string;
  doc: ProseNode;
  constructor(
    body: string,
    doc: ProseNode,
    readonly parse: (body: string) => ProseNode,
    readonly serialize: (doc: ProseNode) => string,
  ) {
    this.body = body;
    this.doc = doc;
    const source = analyzeSource(body);
    this.tail = source.tail;
    let offset = 0;
    doc.forEach((node, position, index) => {
      const block = source.blocks[index];
      if (!block && node.type.name === 'paragraph' && !node.content.size) {
        this.blocks.push({
          node,
          raw: '',
          leading: '',
          from: 0,
          to: 0,
          position,
        });
        return;
      }
      if (!block)
        throw new Error('该正文含有无法对应到原文的结构，请使用源码编辑');
      this.blocks.push({
        node,
        raw: block.raw,
        leading: block.leading,
        from: block.from,
        to: block.to,
        position,
      });
      offset++;
    });
    if (offset !== source.blocks.length)
      throw new Error('该正文含有无法对应到原文的结构，请使用源码编辑');
  }
  project(
    next: ProseNode,
    mapping?: Mapping,
  ): { body: string; blocks: PreservedBlock[]; tail: string } {
    if (next.eq(this.doc))
      return { body: this.body, blocks: this.blocks, tail: this.tail };
    const used = new Set<number>(),
      rows: {
        node: ProseNode;
        raw: string;
        leading: string;
        position: number;
        prior?: number;
      }[] = [];
    next.forEach((node, position, index) => {
      let prior = this.blocks.findIndex(
        (block, i) =>
          !used.has(i) &&
          equivalentDocument(block.node, node) &&
          (!mapping || mapping.map(block.position, 1) === position),
      );
      if (prior < 0)
        prior = this.blocks.findIndex(
          (block, i) => !used.has(i) && equivalentDocument(block.node, node),
        );
      if (prior >= 0) {
        used.add(prior);
        const block = this.blocks[prior]!;
        rows.push({
          node,
          position,
          raw: block.raw,
          leading: block.leading,
          prior,
        });
        return;
      }
      // Changed blocks retain their own leading spacing; new blocks get a normal block separator.
      const likely = this.blocks.findIndex(
        (block, i) =>
          !used.has(i) &&
          (mapping ? mapping.map(block.position, 1) === position : i === index),
      );
      const previous = likely >= 0 ? this.blocks[likely] : undefined;
      if (likely >= 0) used.add(likely);
      let raw =
        node.type.name === 'paragraph' && !node.content.size
          ? ''
          : node.type.name === 'source_block'
            ? String(node.attrs.value)
            : this.serialize(
                next.type.create(next.attrs, Fragment.from(node)),
              ).replace(/\n$/, '');
      if (previous) raw = retainAtomicSource(previous.raw, raw);
      rows.push({
        node,
        position,
        raw,
        leading: previous?.leading ?? (index ? '\n\n' : ''),
        ...(likely >= 0 ? { prior: likely } : {}),
      });
    });
    let body = '';
    const blocks: PreservedBlock[] = [];
    for (const [index, row] of rows.entries()) {
      let leading = row.leading;
      if (index && !/\r?\n[\t ]*\r?\n/.test(leading)) leading = '\n\n';
      if (index === 0 && row.prior !== 0) leading = '';
      body += leading;
      const from = body.length;
      body += row.raw;
      blocks.push({
        node: row.node,
        position: row.position,
        raw: row.raw,
        leading,
        from,
        to: body.length,
      });
    }
    let tail = this.tail;
    if (rows.length && rows.at(-1)?.raw === '') tail = '';
    body += tail;
    let parsed: ProseNode;
    try {
      parsed = this.parse(body);
    } catch {
      throw new Error('此编辑无法保留原有结构，请切换到源码继续');
    }
    if (!equivalentDocument(parsed, next))
      throw Object.assign(new Error('此编辑会改变正文结构，请切换到源码继续'), {
        candidate: body,
        expected: next.toJSON(),
        actual: parsed.toJSON(),
      });
    return { body, blocks, tail };
  }
  commit(next: ProseNode, projected: ReturnType<LosslessMarkdown['project']>) {
    this.doc = next;
    this.body = projected.body;
    this.blocks = projected.blocks;
    this.tail = projected.tail;
  }
  sourcePosition(position: number): number | undefined {
    return positionPairs(this.body, this.doc, this.blocks)
      .find(
        (pair) =>
          position >= pair.pmFrom && position <= pair.pmTo && pair.exact,
      )
      ?.sourcePosition(position);
  }
  prosePosition(offset: number): number | undefined {
    return positionPairs(this.body, this.doc, this.blocks)
      .find(
        (pair) =>
          offset >= pair.sourceFrom && offset <= pair.sourceTo && pair.exact,
      )
      ?.prosePosition(offset);
  }
}
export function equivalentDocument(a: ProseNode, b: ProseNode) {
  const normalize = (node: ProseNode): unknown => {
    const json = node.toJSON();
    function tidy(value: any): any {
      if (Array.isArray(value)) return value.map(tidy);
      if (!value || typeof value !== 'object') return value;
      const result: any = {};
      for (const [key, item] of Object.entries(value)) {
        if (key === 'attrs') {
          const attrs: any = {};
          for (const [name, entry] of Object.entries(item as any)) {
            if (name === 'id' && value.type === 'heading') continue;
            if (
              value.type === 'list_item' &&
              ['label', 'listType'].includes(name)
            )
              continue;
            if (
              value.type === 'list_item' &&
              name === 'spread' &&
              (value.content?.length || 0) <= 1
            ) {
              attrs[name] = false;
              continue;
            }
            attrs[name] = entry == null || entry === '' ? null : entry;
          }
          result[key] = attrs;
        } else if (key === 'marks')
          result[key] = (item as any[])
            .map(tidy)
            .sort((x, y) => JSON.stringify(x).localeCompare(JSON.stringify(y)));
        else result[key] = tidy(item);
      }
      return result;
    }
    const value = tidy(json);
    if (value.type === 'doc')
      value.content = (value.content || []).filter(
        (node: any) => !(node.type === 'paragraph' && !node.content?.length),
      );
    return value;
  };
  return JSON.stringify(normalize(a)) === JSON.stringify(normalize(b));
}
interface PositionPair {
  pmFrom: number;
  pmTo: number;
  sourceFrom: number;
  sourceTo: number;
  exact: boolean;
  sourcePosition: (p: number) => number;
  prosePosition: (p: number) => number;
}
function positionPairs(
  body: string,
  doc: ProseNode,
  blocks: PreservedBlock[],
): PositionPair[] {
  const pairs: PositionPair[] = [];
  const add = (
    pmFrom: number,
    pmTo: number,
    sourceFrom: number,
    sourceTo: number,
    exact = true,
  ) =>
    pairs.push({
      pmFrom,
      pmTo,
      sourceFrom,
      sourceTo,
      exact: exact && pmTo - pmFrom === sourceTo - sourceFrom,
      sourcePosition: (p) => sourceFrom + p - pmFrom,
      prosePosition: (p) => pmFrom + p - sourceFrom,
    });
  const leaves = (node: MarkdownNode): MarkdownNode[] =>
    node.children?.flatMap(leaves) || [node];
  for (const block of blocks) {
    add(block.position, block.position, block.from, block.from);
    add(
      block.position + block.node.nodeSize,
      block.position + block.node.nodeSize,
      block.to,
      block.to,
    );
    if (block.node.type.name === 'source_block') continue;
    const markdown = leaves(markdownTree(block.raw)).filter(
      (node) => typeof node.value === 'string' || node.type === 'image',
    );
    let cursor = 0;
    block.node.descendants((node, position) => {
      if (
        !node.isText &&
        !['image', 'math_inline', 'math_block', 'hardbreak'].includes(
          node.type.name,
        )
      )
        return;
      const kind = node.isText
        ? 'text'
        : node.type.name === 'math_inline'
          ? 'inlineMath'
          : node.type.name === 'math_block'
            ? 'math'
            : node.type.name;
      const text = node.text || node.attrs.value || '';
      let index = markdown.findIndex(
        (leaf, i) =>
          i >= cursor &&
          (kind === 'text'
            ? ['text', 'inlineCode', 'code'].includes(leaf.type) &&
              leaf.value === text
            : leaf.type === kind),
      );
      if (index < 0) return;
      cursor = index + 1;
      const leaf = markdown[index]!,
        start = leaf.position?.start.offset,
        end = leaf.position?.end.offset;
      if (start === undefined || end === undefined) return;
      const pmFrom = block.position + 1 + position,
        pmTo = pmFrom + node.nodeSize,
        raw = block.raw.slice(start, end);
      if (node.isText) {
        const found = raw === text ? 0 : raw.indexOf(text);
        if (found >= 0 && raw.indexOf(text, found + 1) < 0)
          add(
            pmFrom,
            pmTo,
            block.from + start + found,
            block.from + start + found + text.length,
          );
      } else {
        add(pmFrom, pmFrom, block.from + start, block.from + start);
        add(pmTo, pmTo, block.from + end, block.from + end);
      }
    });
  }
  return pairs;
}

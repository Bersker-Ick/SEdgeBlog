import {
  Editor,
  rootCtx,
  defaultValueCtx,
  editorViewCtx,
  editorViewOptionsCtx,
  parserCtx,
  serializerCtx,
} from '@milkdown/kit/core';
import {
  commonmark,
  wrapInHeadingCommand,
  turnIntoTextCommand,
  toggleStrongCommand,
  toggleEmphasisCommand,
  toggleInlineCodeCommand,
  wrapInBulletListCommand,
  wrapInOrderedListCommand,
  wrapInBlockquoteCommand,
  createCodeBlockCommand,
  toggleLinkCommand,
  listItemSchema,
} from '@milkdown/kit/preset/commonmark';
import {
  gfm,
  toggleStrikethroughCommand,
  insertTableCommand,
  addRowAfterCommand,
  addColAfterCommand,
  deleteSelectedCellsCommand,
  setAlignCommand,
} from '@milkdown/kit/preset/gfm';
import {
  history,
  undoCommand,
  redoCommand,
} from '@milkdown/kit/plugin/history';
import {
  $node,
  $remark,
  $prose,
  $view,
  callCommand,
} from '@milkdown/kit/utils';
import {
  Plugin,
  TextSelection,
  NodeSelection,
  type Transaction,
} from '@milkdown/kit/prose/state';
import {
  Decoration,
  DecorationSet,
  type EditorView,
} from '@milkdown/kit/prose/view';
import { Fragment, Slice } from '@milkdown/kit/prose/model';
import remarkMath from 'remark-math';
import katex from 'katex';
import {
  protectTree,
  analyzeSource,
  sameMarkdownStructure,
} from './source';
import { LosslessMarkdown } from './preservation';
import type { EditorAdapter, InsertionAnchor } from './adapter';
import type { EditorDocument } from '@sedge/contracts';
export interface VisualOptions {
  body: string;
  disabled?: boolean;
  onChange?: (body: string) => void;
  onError?: (message: string) => void;
  onComposition?: (active: boolean) => void;
  onSource?: (offset: number) => void;
  onUpload?: (files: File[], anchor: InsertionAnchor) => void;
  onSlash?: () => void;
  onSelection?: (state: VisualSelection) => void;
  onFormula?: (value: string, block: boolean, position: number) => void;
}
export interface VisualSelection {
  block: string;
  level: number;
  codeLanguage: string;
  inTable: boolean;
  canMoveUp: boolean;
  canMoveDown: boolean;
}
export interface VisualAdapter extends EditorAdapter {
  view: EditorView;
  command: (name: string, value?: unknown) => boolean;
  setDisabled: (value: boolean) => void;
  moveBlock: (direction: -1 | 1) => boolean;
  formula: (value: string, block: boolean, position?: number) => void;
  clearSlash: () => void;
  sourceBlocks: () => number;
}
function safeUrl(value: string) {
  try {
    const url = new URL(value, location.origin);
    return ['http:', 'https:'].includes(url.protocol) &&
      !url.username &&
      !url.password
      ? url.href
      : '';
  } catch {
    return '';
  }
}
export async function createVisualEditor(
  host: HTMLElement,
  options: VisualOptions,
): Promise<VisualAdapter> {
  let view: EditorView,
    ledger: LosslessMarkdown | undefined,
    disabled = !!options.disabled,
    composing = false,
    applying = false,
    destroyed = false,
    version = 0,
    lastEmitted = options.body;
  const extraProtected = new Map<string, string>();
  const anchors = new Set<InsertionAnchor>(),
    listeners = new Set<(doc: EditorDocument) => void>(),
    prepared = new WeakMap<
      Transaction,
      ReturnType<LosslessMarkdown['project']>
    >();
  let slash: InsertionAnchor | undefined;
  const error = (cause: unknown) =>
    options.onError?.(
      cause instanceof Error
        ? cause.message
        : '可视化编辑尚未就绪，请使用源码继续',
    );
  const sourceNode = $node('source_block', () => ({
    group: 'block',
    atom: true,
    isolating: true,
    selectable: true,
    draggable: true,
    attrs: { value: { default: '' }, reason: { default: '原文片段' } },
    parseDOM: [
      {
        tag: 'div[data-sedge-source]',
        getAttrs: (dom) => ({
          value: (dom as HTMLElement).dataset.sedgeSource || '',
          reason: (dom as HTMLElement).dataset.reason || '原文片段',
        }),
      },
    ],
    toDOM: (node) => [
      'div',
      {
        'data-sedge-source': node.attrs.value,
        'data-reason': node.attrs.reason,
      },
      ['pre', {}, node.attrs.value],
    ],
    parseMarkdown: {
      match: (node) => node.type === 'sedgeSource',
      runner: (state, node, type) => {
        state.addNode(type, { value: node.value, reason: node.reason });
      },
    },
    toMarkdown: {
      match: (node) => node.type.name === 'source_block',
      runner: (state, node) => {
        state.addNode('html', undefined, node.attrs.value);
      },
    },
  }));
  const mathNodes = [false, true].map((block) =>
    $node(block ? 'math_block' : 'math_inline', () => ({
      group: block ? 'block' : 'inline',
      inline: !block,
      atom: true,
      selectable: true,
      attrs: { value: { default: '' } },
      parseDOM: [
        {
          tag: `${block ? 'div' : 'span'}[data-sedge-math]`,
          getAttrs: (dom) => ({
            value: (dom as HTMLElement).dataset.sedgeMath || '',
          }),
        },
      ],
      toDOM: (node) => [
        block ? 'div' : 'span',
        { 'data-sedge-math': node.attrs.value },
        node.attrs.value,
      ],
      parseMarkdown: {
        match: (node) => node.type === (block ? 'math' : 'inlineMath'),
        runner: (state, node, type) => {
          state.addNode(type, { value: node.value });
        },
      },
      toMarkdown: {
        match: (node) =>
          node.type.name === (block ? 'math_block' : 'math_inline'),
        runner: (state, node) => {
          state.addNode(
            block ? 'math' : 'inlineMath',
            undefined,
            node.attrs.value,
          );
        },
      },
    })),
  );
  const rawView = $view(sourceNode, () => (node, editorView, getPos) => {
    let current = node;
    const dom = document.createElement('div');
    dom.className = 'visual-source-block';
    dom.contentEditable = 'false';
    dom.dataset.sedgeSource = String(node.attrs.value);
    dom.dataset.reason = String(node.attrs.reason);
    const title = document.createElement('strong'),
      pre = document.createElement('pre'),
      preview = document.createElement('div'),
      button = document.createElement('button');
    preview.className = 'visual-media-preview';
    button.type = 'button';
    button.textContent = '在源码中编辑';
    button.addEventListener('click', () => {
      const position = getPos();
      if (typeof position === 'number') {
        const offset = ledger?.sourcePosition(position);
        if (offset !== undefined) options.onSource?.(offset);
      }
    });
    dom.append(title, preview, pre, button);
    const render = () => {
      title.textContent = String(current.attrs.reason);
      pre.textContent = String(current.attrs.value);
      button.disabled = disabled;
      preview.replaceChildren();
      const parsed = document.createElement('template');
      // A template stays inert: source HTML must never execute or load nested resources.
      parsed.innerHTML = String(current.attrs.value);
      const candidate = parsed.content.firstElementChild;
      if (
        parsed.content.children.length === 1 &&
        candidate &&
        ['AUDIO', 'VIDEO'].includes(candidate.tagName)
      ) {
        const src = safeUrl(candidate.getAttribute('src') || '');
        if (src && candidate.hasAttribute('src')) {
          const player = document.createElement(
            candidate.tagName.toLowerCase(),
          ) as HTMLMediaElement;
          player.src = src;
          player.controls = true;
          player.preload = 'metadata';
          if (candidate.tagName === 'VIDEO')
            player.setAttribute('playsinline', '');
          preview.append(player);
          title.textContent = candidate.tagName === 'VIDEO' ? '视频' : '音频';
        }
      }
      pre.hidden = preview.childElementCount > 0;
    };
    render();
    return {
      dom,
      update(next) {
        if (next.type !== current.type) return false;
        current = next;
        dom.dataset.sedgeSource = String(next.attrs.value);
        render();
        return true;
      },
      stopEvent: () => true,
      ignoreMutation: () => true,
    };
  });
  const mathViews = mathNodes.map((type, index) =>
    $view(type, () => (node, editorView, getPos) => {
      let current = node;
      const dom = document.createElement(index ? 'div' : 'span');
      dom.className = index ? 'visual-math-block' : 'visual-math-inline';
      dom.contentEditable = 'false';
      dom.tabIndex = 0;
      dom.setAttribute('role', 'button');
      dom.setAttribute('aria-label', index ? '编辑块公式' : '编辑行内公式');
      const render = () => {
        dom.dataset.sedgeMath = String(current.attrs.value);
        dom.innerHTML = katex.renderToString(String(current.attrs.value), {
          displayMode: !!index,
          throwOnError: false,
          trust: false,
        });
      };
      const open = () => {
        const position = getPos();
        if (typeof position === 'number' && !disabled)
          options.onFormula?.(String(current.attrs.value), !!index, position);
      };
      dom.addEventListener('click', open);
      dom.addEventListener('keydown', (event) => {
        if (
          (event as KeyboardEvent).key === 'Enter' ||
          (event as KeyboardEvent).key === ' '
        ) {
          event.preventDefault();
          open();
        }
      });
      render();
      return {
        dom,
        update(next) {
          if (next.type !== current.type) return false;
          current = next;
          render();
          return true;
        },
        stopEvent: () => true,
        ignoreMutation: () => true,
      };
    }),
  );
  const taskView = $view(
    listItemSchema.node,
    () => (node, editorView, getPos) => {
      let current = node;
      const dom = document.createElement('li'),
        contentDOM = document.createElement('div'),
        checkbox = document.createElement('input');
      checkbox.type = 'checkbox';
      checkbox.contentEditable = 'false';
      checkbox.setAttribute('aria-label', '标记任务完成');
      checkbox.addEventListener('change', () => {
        const position = getPos();
        if (typeof position === 'number' && !disabled)
          editorView.dispatch(
            editorView.state.tr.setNodeMarkup(position, undefined, {
              ...current.attrs,
              checked: checkbox.checked,
            }),
          );
      });
      const render = () => {
        const task = current.attrs.checked !== null;
        dom.dataset.itemType = task ? 'task' : 'list';
        dom.dataset.checked = String(current.attrs.checked);
        checkbox.hidden = !task;
        checkbox.checked = !!current.attrs.checked;
        checkbox.disabled = disabled;
      };
      dom.append(checkbox, contentDOM);
      render();
      return {
        dom,
        contentDOM,
        update(next) {
          if (next.type !== current.type) return false;
          current = next;
          render();
          return true;
        },
        stopEvent: (event) => event.target === checkbox,
      };
    },
  );
  const capture = (position?: number): InsertionAnchor => {
    const at = position ?? view.state.selection.from;
    const anchor: InsertionAnchor = {
      from: at,
      to: at,
      id: crypto.randomUUID(),
      mode: 'visual',
      valid: true,
      documentVersion: version,
    };
    anchors.add(anchor);
    return anchor;
  };
  const emit = () => {
    if (!ledger || composing || applying || ledger.body === lastEmitted) return;
    lastEmitted = ledger.body;
    options.onChange?.(ledger.body);
    for (const listener of listeners)
      listener({ body: ledger.body, format: 'markdown' });
  };
  const selectionState = (): VisualSelection => {
    const { $from } = view.state.selection,
      index = $from.index(0),
      block = $from.node(1) || view.state.doc.firstChild;
    let inTable = false;
    for (let depth = 0; depth <= $from.depth; depth++)
      if ($from.node(depth).type.name === 'table') inTable = true;
    return {
      block: block?.type.name || 'paragraph',
      level: block?.attrs.level || 0,
      codeLanguage: block?.attrs.language || '',
      inTable,
      canMoveUp: index > 0,
      canMoveDown: index < view.state.doc.childCount - 1,
    };
  };
  const moveTo = (fromIndex: number, toIndex: number) => {
    if (
      disabled ||
      fromIndex === toIndex ||
      fromIndex < 0 ||
      toIndex < 0 ||
      fromIndex >= view.state.doc.childCount ||
      toIndex >= view.state.doc.childCount
    )
      return false;
    const positions: number[] = [];
    view.state.doc.forEach((_node, pos) => positions.push(pos));
    const node = view.state.doc.child(fromIndex),
      from = positions[fromIndex]!,
      to = from + node.nodeSize,
      tr = view.state.tr.delete(from, to),
      target =
        fromIndex < toIndex
          ? positions[toIndex]! +
            view.state.doc.child(toIndex).nodeSize -
            node.nodeSize
          : positions[toIndex]!;
    tr.insert(target, node);
    tr.setSelection(NodeSelection.create(tr.doc, target));
    view.dispatch(tr.scrollIntoView());
    view.focus();
    return true;
  };
  const pipeline = $prose(
    () =>
      new Plugin({
        filterTransaction(tr) {
          if (!tr.docChanged || !ledger || applying) return true;
          try {
            prepared.set(tr, ledger.project(tr.doc, tr.mapping));
            return true;
          } catch (cause) {
            error(cause);
            return false;
          }
        },
        state: {
          init: () => 0,
          apply(tr, value) {
            if (tr.docChanged && ledger && !applying) {
              for (const anchor of anchors) {
                if (anchor.valid === false) continue;
                const start = tr.mapping.mapResult(anchor.from, 1),
                  end = tr.mapping.mapResult(anchor.to, 1);
                if (start.deleted || end.deleted) anchor.valid = false;
                anchor.from = start.pos;
                anchor.to = end.pos;
                anchor.documentVersion = version + 1;
              }
              const result =
                prepared.get(tr) || ledger.project(tr.doc, tr.mapping);
              ledger.commit(tr.doc, result);
              version++;
            }
            return value + 1;
          },
        },
        view(editorView) {
          view = editorView;
          return {
            update() {
              if (!ledger) return;
              emit();
              options.onSelection?.(selectionState());
            },
          };
        },
        props: {
          handleDOMEvents: {
            compositionstart() {
              composing = true;
              options.onComposition?.(true);
              return false;
            },
            compositionend() {
              queueMicrotask(() => {
                if (destroyed) return;
                composing = false;
                options.onComposition?.(false);
                emit();
              });
              return false;
            },
            paste(editorView, event) {
              const files = Array.from(event.clipboardData?.files || []).filter(
                (file) => file.type.startsWith('image/'),
              );
              if (!files.length || disabled) return false;
              event.preventDefault();
              options.onUpload?.(files, capture());
              return true;
            },
            dragstart(editorView, event) {
              const target = (event.target as HTMLElement)?.closest(
                '[data-block-handle]',
              ) as HTMLElement | null;
              if (!target || !event.dataTransfer || disabled) return false;
              event.dataTransfer.setData(
                'application/x-sedge-block',
                target.dataset.blockHandle || '',
              );
              event.dataTransfer.effectAllowed = 'move';
              return true;
            },
            drop(editorView, event) {
              if (disabled) return false;
              const from = event.dataTransfer?.getData(
                'application/x-sedge-block',
              );
              const position = editorView.posAtCoords({
                left: event.clientX,
                top: event.clientY,
              })?.pos;
              if (from && position !== undefined) {
                event.preventDefault();
                return moveTo(
                  Number(from),
                  editorView.state.doc.resolve(position).index(0),
                );
              }
              const files = Array.from(event.dataTransfer?.files || []).filter(
                (file) => file.type.startsWith('image/'),
              );
              if (!files.length) return false;
              event.preventDefault();
              options.onUpload?.(files, capture(position));
              return true;
            },
          },
          handleKeyDown(editorView, event) {
            if (disabled) return false;
            if (
              event.altKey &&
              event.shiftKey &&
              ['ArrowUp', 'ArrowDown'].includes(event.key)
            ) {
              event.preventDefault();
              return moveTo(
                editorView.state.selection.$from.index(0),
                editorView.state.selection.$from.index(0) +
                  (event.key === 'ArrowUp' ? -1 : 1),
              );
            }
            return false;
          },
          handleTextInput(editorView, from, to, text) {
            if (
              text === '/' &&
              editorView.state.selection.$from.parent.textContent === '' &&
              !disabled
            ) {
              editorView.dispatch(
                editorView.state.tr.insertText(text, from, to),
              );
              slash = capture(from);
              slash.to = from + 1;
              options.onSlash?.();
              return true;
            }
            return false;
          },
          decorations(state) {
            const widgets: Decoration[] = [];
            state.doc.forEach((_node, pos, index) => {
              widgets.push(
                Decoration.widget(
                  pos,
                  () => {
                    const button = document.createElement('button');
                    button.type = 'button';
                    button.className = 'visual-block-handle';
                    button.dataset.blockHandle = String(index);
                    button.draggable = !disabled;
                    button.disabled = disabled;
                    button.textContent = '⋮⋮';
                    button.setAttribute(
                      'aria-label',
                      `选择第 ${index + 1} 段，可拖动排序`,
                    );
                    button.addEventListener('click', () => {
                      let targetPos = -1;
                      view.state.doc.forEach((_n, currentPos, currentIndex) => {
                        if (currentIndex === index) targetPos = currentPos;
                      });
                      if (targetPos < 0) return;
                      view.dispatch(
                        view.state.tr.setSelection(
                          NodeSelection.create(view.state.doc, targetPos),
                        ),
                      );
                      view.focus();
                    });
                    return button;
                  },
                  { side: -1, key: `block-${index}-${disabled ? 'ro' : 'rw'}` },
                ),
              );
            });
            return DecorationSet.create(state.doc, widgets);
          },
        },
      }),
  );
  const protect = $remark(
      'sedgeSourceProtection',
      () => () => (tree: any, file: any) =>
        protectTree(tree, String(file), extraProtected) as any,
    ),
    math = $remark('sedgeMath', () => remarkMath);
  const milkdown = await Editor.make()
    .config((ctx) => {
      ctx.set(rootCtx, host);
      ctx.set(defaultValueCtx, options.body);
      ctx.update(editorViewOptionsCtx, (previous) => ({
        ...previous,
        editable: () => !disabled,
        attributes: {
          'aria-label': '可视化正文',
          role: 'textbox',
          'aria-multiline': 'true',
          spellcheck: 'false',
        },
      }));
    })
    .use(protect)
    .use(commonmark)
    .use(gfm)
    .use(history)
    .use(math)
    .use(sourceNode)
    .use(rawView)
    .use(mathNodes)
    .use(mathViews)
    .use(taskView)
    .use(pipeline)
    .create();
  view = milkdown.ctx.get(editorViewCtx);
  const parse = milkdown.ctx.get(parserCtx),
    serialize = milkdown.ctx.get(serializerCtx);
  function checkedDocument(body: string, document = parse(body)) {
    const initial = analyzeSource(body);
    if (initial.blocks.length === document.childCount) {
      for (const [index, block] of initial.blocks.entries()) {
        const node = document.child(index);
        if (node.type.name === 'source_block') continue;
        try {
          const canonical = serialize(
            document.type.create(document.attrs, Fragment.from(node)),
          );
          if (!sameMarkdownStructure(block.raw, canonical))
            extraProtected.set(block.raw, '需要保留的原文');
        } catch {
          extraProtected.set(block.raw, '需要保留的原文');
        }
      }
    }
    return extraProtected.size ? parse(body) : document;
  }
  try {
    const checked = checkedDocument(options.body, view.state.doc);
    if (!checked.eq(view.state.doc))
      view.dispatch(
        view.state.tr
          .replaceWith(0, view.state.doc.content.size, checked.content)
          .setMeta('addToHistory', false),
      );
    ledger = new LosslessMarkdown(
      options.body,
      view.state.doc,
      parse,
      serialize,
    );
  } catch (cause) {
    await milkdown.destroy();
    throw cause;
  }
  const insertAt = (anchor: InsertionAnchor, text: string) => {
    if (
      disabled ||
      !ledger ||
      anchor.valid === false ||
      (anchor.mode && anchor.mode !== 'visual') ||
      anchor.from > view.state.doc.content.size
    )
      return false;
    try {
      const parsed = parse(text),
        slice = new Slice(parsed.content, 0, 0);
      const before = view.state.doc;
      view.dispatch(
        view.state.tr
          .setSelection(TextSelection.near(view.state.doc.resolve(anchor.from)))
          .replaceSelection(slice)
          .scrollIntoView(),
      );
      if (view.state.doc === before) return false;
      anchors.delete(anchor);
      anchor.valid = false;
      view.focus();
      return true;
    } catch (cause) {
      error(cause);
      return false;
    }
  };
  const release = (anchor: InsertionAnchor) => {
    anchors.delete(anchor);
  };
  const adapter: VisualAdapter = {
    view,
    getDocument: () => ({ body: ledger!.body, format: 'markdown' }),
    applyDocument(document) {
      if (document.body === ledger?.body) return;
      applying = true;
      try {
        extraProtected.clear();
        const doc = checkedDocument(document.body);
        const nextLedger = new LosslessMarkdown(
          document.body,
          doc,
          parse,
          serialize,
        );
        view.dispatch(
          view.state.tr
            .replaceWith(0, view.state.doc.content.size, doc.content)
            .setMeta('addToHistory', false),
        );
        ledger = nextLedger;
        lastEmitted = document.body;
        for (const anchor of anchors) anchor.valid = false;
      } finally {
        applying = false;
      }
    },
    focus: () => view.focus(),
    captureInsertion: capture,
    capture,
    track(anchor) {
      if (!anchor.mode || anchor.mode === 'source') {
        const imported = adapter.importInsertion(anchor);
        if (!imported) {
          anchor.valid = false;
          return anchor;
        }
        Object.assign(anchor, imported);
      }
      anchors.add(anchor);
      return anchor;
    },
    insertAt,
    insertUploadedAsset: insertAt,
    cancelInsertion: release,
    release,
    insert(text) {
      insertAt(capture(), text);
    },
    onChange(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    destroy() {
      if (destroyed) return;
      destroyed = true;
      anchors.clear();
      listeners.clear();
      void milkdown.destroy();
    },
    exportInsertion(anchor) {
      if (anchor.valid === false || !ledger) return undefined;
      const from = ledger.sourcePosition(anchor.from),
        to = ledger.sourcePosition(anchor.to);
      if (from === undefined || to === undefined) return undefined;
      return { ...anchor, from, to, mode: 'source', documentVersion: version };
    },
    importInsertion(anchor) {
      if (anchor.valid === false || !ledger) return undefined;
      const from = ledger.prosePosition(anchor.from),
        to = ledger.prosePosition(anchor.to);
      if (from === undefined || to === undefined) return undefined;
      return { ...anchor, from, to, mode: 'visual', documentVersion: version };
    },
    setDisabled(value) {
      disabled = value;
      view.setProps({ editable: () => !disabled });
      view.dispatch(view.state.tr.setMeta('sedgeDisabled', disabled));
    },
    sourceBlocks: () =>
      ledger!.blocks.filter((block) => block.node.type.name === 'source_block')
        .length,
    moveBlock: (direction) =>
      moveTo(
        view.state.selection.$from.index(0),
        view.state.selection.$from.index(0) + direction,
      ),
    clearSlash() {
      if (
        slash &&
        slash.valid !== false &&
        view.state.doc.textBetween(slash.from, slash.to) === '/'
      )
        view.dispatch(view.state.tr.delete(slash.from, slash.to));
      if (slash) anchors.delete(slash);
      slash = undefined;
    },
    formula(value, block, position) {
      if (disabled) return;
      const type =
        view.state.schema.nodes[block ? 'math_block' : 'math_inline'];
      if (position !== undefined) {
        const node = view.state.doc.nodeAt(position);
        if (node?.type === type) {
          view.dispatch(
            view.state.tr.setNodeMarkup(position, undefined, { value }),
          );
          view.focus();
          return;
        }
      }
      view.dispatch(
        view.state.tr
          .replaceSelectionWith(type!.create({ value }))
          .scrollIntoView(),
      );
      view.focus();
    },
    command(name, value) {
      if (disabled) return false;
      let result = false;
      const commands: Record<string, any> = {
        paragraph: turnIntoTextCommand,
        heading: wrapInHeadingCommand,
        bold: toggleStrongCommand,
        italic: toggleEmphasisCommand,
        strike: toggleStrikethroughCommand,
        inlineCode: toggleInlineCodeCommand,
        bullet: wrapInBulletListCommand,
        ordered: wrapInOrderedListCommand,
        quote: wrapInBlockquoteCommand,
        code: createCodeBlockCommand,
        link: toggleLinkCommand,
        table: insertTableCommand,
        addRow: addRowAfterCommand,
        addColumn: addColAfterCommand,
        deleteCells: deleteSelectedCellsCommand,
        align: setAlignCommand,
        undo: undoCommand,
        redo: redoCommand,
      };
      if (name === 'task') {
        const { $from } = view.state.selection;
        for (let depth = $from.depth; depth > 0; depth--) {
          const node = $from.node(depth);
          if (node.type.name === 'list_item') {
            view.dispatch(
              view.state.tr.setNodeMarkup($from.before(depth), undefined, {
                ...node.attrs,
                checked:
                  node.attrs.checked === null ? false : !node.attrs.checked,
              }),
            );
            view.focus();
            return true;
          }
        }
        milkdown.action(callCommand(wrapInBulletListCommand.key));
        const next = view.state.selection.$from;
        for (let depth = next.depth; depth > 0; depth--) {
          const node = next.node(depth);
          if (node.type.name === 'list_item') {
            view.dispatch(
              view.state.tr.setNodeMarkup(next.before(depth), undefined, {
                ...node.attrs,
                checked: false,
              }),
            );
            view.focus();
            return true;
          }
        }
        return false;
      }
      if (name === 'codeLanguage') {
        const { $from } = view.state.selection;
        if ($from.parent.type.name === 'code_block') {
          view.dispatch(
            view.state.tr.setNodeMarkup($from.before(), undefined, {
              ...$from.parent.attrs,
              language: String(value || ''),
            }),
          );
          return true;
        }
        return false;
      }
      const command = commands[name];
      if (command) result = milkdown.action(callCommand(command.key, value));
      view.focus();
      return result;
    },
  };
  options.onSelection?.(selectionState());
  return adapter;
}

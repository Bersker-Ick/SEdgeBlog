import test from 'node:test';
import assert from 'node:assert/strict';
import { Window } from 'happy-dom';
const browser = new Window({ url: 'http://localhost:3999/admin/posts/new' });
for (const key of [
  'window',
  'document',
  'navigator',
  'Node',
  'HTMLElement',
  'Element',
  'DocumentFragment',
  'MutationObserver',
  'DOMParser',
  'getComputedStyle',
  'HTMLInputElement',
  'HTMLTextAreaElement',
  'KeyboardEvent',
  'MouseEvent',
  'Event',
  'File',
  'ClipboardEvent',
  'DragEvent',
  'location',
  'Text',
  'Range',
])
  Object.defineProperty(globalThis, key, {
    value:
      key === 'window'
        ? browser
        : key === 'getComputedStyle'
          ? browser.getComputedStyle.bind(browser)
          : (browser as any)[key],
    configurable: true,
    writable: true,
  });
Object.defineProperty(globalThis, 'requestAnimationFrame', {
  value: browser.requestAnimationFrame.bind(browser),
  configurable: true,
});
Object.defineProperty(globalThis, 'cancelAnimationFrame', {
  value: browser.cancelAnimationFrame.bind(browser),
  configurable: true,
});
for (const key of ['addEventListener', 'removeEventListener', 'dispatchEvent'])
  Object.defineProperty(globalThis, key, {
    value: (browser as any)[key].bind(browser),
    configurable: true,
  });
Object.defineProperty(globalThis, 'CustomEvent', {
  value: browser.CustomEvent,
  configurable: true,
});
browser.document.write('<!doctype html><html><body></body></html>');
Object.defineProperty(browser.document, 'compatMode', { value: 'CSS1Compat' });
const { createVisualEditor } = await import('../src/editor/milkdown.ts');
const { TextSelection } = await import('@milkdown/kit/prose/state');

async function editor(body: string) {
  const host = document.createElement('div');
  document.body.append(host);
  const changes: string[] = [],
    errors: string[] = [];
  const adapter = await createVisualEditor(host, {
    body,
    onChange: (body) => changes.push(body),
    onError: (error) => errors.push(error),
  });
  return {
    adapter,
    host,
    changes,
    errors,
    close() {
      adapter.destroy();
      host.remove();
    },
  };
}
const complex =
  '\r\n# 原有标题\r\n\r\n普通 **粗体** 和 [链接](https://example.test/a?b=1) 文本。\r\n\r\n```js custom\r\nconst a = 1;\r\n```\r\n\r\n<details><summary>展开</summary>\r\n<table><tr><td colspan="2">原文</td></tr></table>\r\n</details>\r\n\r\n数学 $x^2$。\r\n\r\n$$\r\n\\frac{a}{b}\r\n$$\r\n\r\n末段。\r\n';
test('Milkdown mounts a real editable ProseMirror document and leaves untouched bytes exact', async () => {
  const f = await editor(complex);
  try {
    assert.ok(f.host.querySelector('.ProseMirror[contenteditable="true"]'));
    assert.equal(f.adapter.getDocument().body, complex);
    assert.equal(f.changes.length, 0);
    assert.equal(f.adapter.sourceBlocks(), 2);
    assert.ok(f.host.querySelector('.visual-math-inline .katex'));
    assert.ok(f.host.querySelector('.visual-math-block .katex'));
    assert.ok(
      f.host
        .querySelector('.visual-source-block pre')
        ?.textContent?.includes('custom'),
    );
  } finally {
    f.close();
  }
});
test('editing one supported paragraph retains unrelated code HTML and math byte spelling', async () => {
  const f = await editor(complex);
  try {
    let at = 0;
    f.adapter.view.state.doc.descendants((node, pos) => {
      if (node.isText && node.text === '末段。') at = pos + 2;
    });
    assert.ok(at);
    f.adapter.view.dispatch(f.adapter.view.state.tr.insertText('新的', at));
    assert.deepEqual(f.errors, []);
    assert.equal(
      f.adapter.getDocument().body,
      complex.replace('末段。', '末段新的。'),
    );
    assert.equal(f.changes.length, 1);
  } finally {
    f.close();
  }
});
test('visual insertions use ProseMirror mappings and remain after text inserted before them', async () => {
  const f = await editor('第一段。\n\n第二段。\n');
  try {
    const anchor = f.adapter.capture(3);
    f.adapter.view.dispatch(f.adapter.view.state.tr.insertText('先写', 1));
    assert.equal(anchor.from, 5);
    assert.ok(
      f.adapter.insertAt(anchor, '![插图](https://example.test/a.png)'),
    );
    assert.deepEqual(f.errors, []);
    assert.ok(
      f.adapter.getDocument().body.includes('https://example.test/a.png'),
    );
  } finally {
    f.close();
  }
});
const matrix = [
  {
    name: 'headings emphasis links and hard breaks',
    body: '标题\n====\n\n这一段有 __粗体__、*斜体*、~~删除~~ 和 [链接](<https://example.test/a> "标题")。  \n下一行。\n\n末尾\n',
  },
  {
    name: 'nested loose lists and tasks',
    body: '1. 第一项\n\n   - 内层一\n   - 内层二\n\n2. 第二项\n\n- [ ] 待办\n- [x] 已办\n\n末尾\n',
  },
  {
    name: 'GFM table alignment and escaped pipes',
    body: '| 项目 | 数值 |\n| :--- | ---: |\n| A \\| B | `a\\|b` |\n\n末尾\n',
  },
  {
    name: 'code fences inline code and math',
    body: '~~~typescript\nconst x = `value`;\n~~~\n\n代码 `` a`b `` 与数学 $$ x + y $$。\n\n$$\n\\begin{aligned}\na &= b \\\\\nc &= d\n\\end{aligned}\n$$\n\n末尾\n',
  },
  {
    name: 'footnotes reference links unknown syntax and HTML',
    body: '参考 [文档][ref] 与脚注[^note]。\n\n[ref]: https://example.test "标题"\n\n[^note]: 脚注第一行\n\n    第二段\n\n:::warning\n说明\n:::\n\n<details>\n<summary>标题</summary>\n<div><table><tr><td rowspan="2">嵌套</td></tr></table></div>\n</details>\n\n末尾\n',
  },
];
for (const fixture of matrix)
  test(`source-preserving support matrix: ${fixture.name}`, async () => {
    const f = await editor(fixture.body);
    try {
      assert.equal(f.adapter.getDocument().body, fixture.body);
      if (!fixture.name.startsWith('footnotes'))
        assert.equal(
          f.adapter.sourceBlocks(),
          0,
          'supported structures must stay visually editable',
        );
      let at = -1;
      f.adapter.view.state.doc.descendants((node, pos) => {
        if (node.isText && node.text === '末尾') at = pos + 2;
      });
      assert.ok(at >= 0);
      f.adapter.view.dispatch(f.adapter.view.state.tr.insertText('修改', at));
      assert.deepEqual(f.errors, []);
      assert.equal(
        f.adapter.getDocument().body,
        fixture.body.replace(/末尾\n$/, '末尾修改\n'),
      );
    } finally {
      f.close();
    }
  });
test('native formatting and table commands create editable semantic nodes', async () => {
  const f = await editor('测试文字\n');
  try {
    f.adapter.view.dispatch(
      f.adapter.view.state.tr.setSelection(
        TextSelection.create(f.adapter.view.state.doc, 1, 3),
      ),
    );
    assert.ok(f.adapter.command('bold'));
    assert.ok(f.adapter.getDocument().body.includes('**测试**'));
    f.adapter.view.dispatch(
      f.adapter.view.state.tr.setSelection(
        TextSelection.create(f.adapter.view.state.doc, 3),
      ),
    );
    assert.ok(f.adapter.command('heading', 2));
    assert.ok(f.adapter.getDocument().body.startsWith('## '));
    f.adapter.insert('\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n');
    assert.ok(
      f.adapter.view.state.doc
        .toJSON()
        .content.some((node: any) => node.type === 'table'),
    );
    assert.deepEqual(f.errors, []);
  } finally {
    f.close();
  }
});
test('Chinese composition does not emit partial bodies and emits final text once', async () => {
  const f = await editor('正文\n');
  try {
    const dom = f.host.querySelector('.ProseMirror')!;
    dom.dispatchEvent(
      new browser.CompositionEvent('compositionstart', { bubbles: true }),
    );
    f.adapter.view.dispatch(f.adapter.view.state.tr.insertText('中', 1));
    assert.equal(f.changes.length, 0);
    f.adapter.view.dispatch(f.adapter.view.state.tr.insertText('文', 2));
    assert.equal(f.changes.length, 0);
    dom.dispatchEvent(
      new browser.CompositionEvent('compositionend', { bubbles: true }),
    );
    await Promise.resolve();
    assert.equal(f.changes.length, 1);
    assert.equal(f.adapter.getDocument().body, '中文正文\n');
  } finally {
    f.close();
  }
});
test('source bookmarks validate offsets through mode changes and reject removed anchors', async () => {
  const f = await editor('普通文字\n\n下一段\n');
  try {
    const anchor = f.adapter.capture(3),
      bookmark = f.adapter.exportInsertion(anchor);
    assert.equal(bookmark?.from, 2);
    assert.equal(bookmark?.mode, 'source');
    const mapped = f.adapter.importInsertion(bookmark!);
    assert.equal(mapped?.from, 3);
    f.adapter.view.dispatch(f.adapter.view.state.tr.delete(1, 5));
    assert.equal(anchor.valid, false);
    assert.equal(
      f.adapter.insertAt(anchor, '![不应重插](https://example.test/lost.png)'),
      false,
    );
    assert.ok(!f.adapter.getDocument().body.includes('lost.png'));
  } finally {
    f.close();
  }
});
test('paragraph movement preserves the moved original spelling and is undoable', async () => {
  const f = await editor('第一段 __粗体__\n\n第二段\n\n第三段\n');
  try {
    f.adapter.view.dispatch(
      f.adapter.view.state.tr.setSelection(
        TextSelection.create(f.adapter.view.state.doc, 1),
      ),
    );
    assert.ok(f.adapter.moveBlock(1));
    assert.deepEqual(f.errors, []);
    assert.equal(
      f.adapter.getDocument().body,
      '第二段\n\n第一段 __粗体__\n\n第三段\n',
    );
    assert.ok(f.adapter.command('undo'));
    assert.equal(
      f.adapter.getDocument().body,
      '第一段 __粗体__\n\n第二段\n\n第三段\n',
    );
  } finally {
    f.close();
  }
});
for (const command of ['bullet', 'ordered', 'quote', 'task'])
  test(`visual block command edits existing text: ${command}`, async () => {
    const f = await editor('原有内容\n');
    try {
      f.adapter.view.dispatch(
        f.adapter.view.state.tr.setSelection(
          TextSelection.create(f.adapter.view.state.doc, 2),
        ),
      );
      assert.ok(f.adapter.command(command));
      assert.deepEqual(f.errors, []);
      assert.ok(f.adapter.getDocument().body.includes('原有内容'));
      assert.ok(!f.adapter.getDocument().body.includes('待办事项'));
      if (command === 'task') {
        const checkbox = f.host.querySelector<HTMLInputElement>(
          'input[type=checkbox]:not([hidden])',
        );
        assert.ok(checkbox);
        checkbox.checked = true;
        checkbox.dispatchEvent(new browser.Event('change', { bubbles: true }));
        assert.ok(f.adapter.getDocument().body.includes('[x]'));
      }
    } finally {
      f.close();
    }
  });
test('supported table cells and formula nodes remain editable through their commands', async () => {
  const f = await editor(
    '| 名称 | 值 |\n| --- | ---: |\n| A | 1 |\n\n$x+y$\n\n$$\nx^2\n$$\n',
  );
  try {
    assert.equal(f.adapter.sourceBlocks(), 0);
    let cell = 0,
      math = -1;
    f.adapter.view.state.doc.descendants((node, pos) => {
      if (node.isText && node.text === 'A') cell = pos;
      if (node.type.name === 'math_block') math = pos;
    });
    f.adapter.view.dispatch(
      f.adapter.view.state.tr.insertText('B', cell, cell + 1),
    );
    f.adapter.formula('x^3', true, math);
    assert.deepEqual(f.errors, []);
    assert.ok(f.adapter.getDocument().body.includes('B'));
    assert.ok(f.adapter.getDocument().body.includes('x^3'));
  } finally {
    f.close();
  }
});
test('editing adjacent prose keeps untouched inline code math and link source tokens exact', async () => {
  const source =
    "开头 `` a`b `` 和 $$ x + y $$ 以及 [名字](<https://example.test/a> '题目') 结束。\n";
  const f = await editor(source);
  try {
    assert.equal(f.adapter.sourceBlocks(), 0);
    f.adapter.view.state.doc.descendants((node, pos) => {
      if (node.isText && node.text === ' 结束。')
        f.adapter.view.dispatch(
          f.adapter.view.state.tr.insertText('新的', pos + 1),
        );
    });
    assert.deepEqual(f.errors, []);
    assert.equal(
      f.adapter.getDocument().body,
      source.replace('结束', '新的结束'),
    );
  } finally {
    f.close();
  }
});
test('blank visual paragraphs are source whitespace and do not become HTML markup', async () => {
  const f = await editor('');
  try {
    f.adapter.view.dispatch(f.adapter.view.state.tr.insertText('新内容', 1));
    f.adapter.view.dispatch(f.adapter.view.state.tr.split(4));
    assert.deepEqual(f.errors, []);
    assert.ok(!f.adapter.getDocument().body.includes('<br'));
  } finally {
    f.close();
  }
});

test('unsafe or unsupported source remains inert while recognized media gets a controlled player', async () => {
  const source =
    '<video controls src="https://example.test/movie.mp4" autoplay onerror="window.bad=true"><script>window.bad=true</script></video>\n\n<audio src="javascript:alert(1)"></audio>\n\n末段\n';
  const f = await editor(source);
  try {
    const video = f.host.querySelector('video');
    assert.ok(video);
    assert.equal(video.getAttribute('src'), 'https://example.test/movie.mp4');
    assert.equal(video.getAttribute('onerror'), null);
    assert.equal(video.getAttribute('autoplay'), null);
    assert.equal(video.getAttribute('preload'), 'metadata');
    assert.equal(f.host.querySelector('script'), null);
    assert.equal(f.host.querySelector('audio'), null);
    assert.equal(f.adapter.getDocument().body, source);
    assert.equal(f.changes.length, 0);
  } finally {
    f.close();
  }
});
test('source preflight protects malformed tables instead of silently dropping extra cells', async () => {
  const source = '| A | B |\n| --- | --- |\n| one | two | extra |\n\n末段\n';
  const f = await editor(source);
  try {
    assert.equal(f.adapter.getDocument().body, source);
    assert.equal(f.adapter.sourceBlocks(), 1);
    const end = f.adapter.view.state.doc.content.size - 1;
    f.adapter.view.dispatch(f.adapter.view.state.tr.insertText('更新', end));
    assert.ok(f.adapter.getDocument().body.includes('| one | two | extra |'));
    assert.deepEqual(f.errors, []);
  } finally {
    f.close();
  }
});
test('read-only mode refuses commands and keeps the document intact', async () => {
  const f = await editor('正文\n');
  try {
    f.adapter.setDisabled(true);
    assert.equal(
      f.host.querySelector('.ProseMirror')?.getAttribute('contenteditable'),
      'false',
    );
    assert.equal(f.adapter.command('heading', 2), false);
    assert.equal(f.adapter.getDocument().body, '正文\n');
    assert.equal(f.changes.length, 0);
  } finally {
    f.close();
  }
});

test('applying a template or restored document repeats lossless preflight', async () => {
  const f = await editor('普通正文\n');
  const restored =
    '| A | B |\n| --- | --- |\n| one | two | extra |\n\n恢复段落\n';
  try {
    f.adapter.applyDocument({ body: restored, format: 'markdown' });
    assert.equal(f.adapter.sourceBlocks(), 1);
    assert.equal(f.adapter.getDocument().body, restored);
    assert.equal(f.changes.length, 0);
    f.adapter.view.dispatch(
      f.adapter.view.state.tr.insertText(
        '新的',
        f.adapter.view.state.doc.content.size - 1,
      ),
    );
    assert.ok(f.adapter.getDocument().body.includes('| one | two | extra |'));
    assert.deepEqual(f.errors, []);
  } finally {
    f.close();
  }
});

test('editing beside a long code block preserves every code byte', async () => {
  const code = Array.from(
    { length: 2500 },
    (_, index) => `const item${index} = "值 ${index}";`,
  ).join('\n');
  const source = `# 长文\n\n\`\`\`ts\n${code}\n\`\`\`\n\n末段\n`;
  const f = await editor(source);
  try {
    assert.equal(f.adapter.sourceBlocks(), 0);
    f.adapter.view.dispatch(
      f.adapter.view.state.tr.insertText(
        '修改',
        f.adapter.view.state.doc.content.size - 1,
      ),
    );
    assert.equal(
      f.adapter.getDocument().body,
      source.replace('末段', '末段修改'),
    );
    assert.deepEqual(f.errors, []);
  } finally {
    f.close();
  }
});

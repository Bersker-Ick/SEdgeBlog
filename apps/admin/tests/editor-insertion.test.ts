import test from 'node:test';
import assert from 'node:assert/strict';
import { codeEditorHarness } from './helpers/code-editor.ts';
test('上传锚点随正文编辑映射，成功后插入当前位置且不删除原选择文字', () => {
  const h = codeEditorHarness('Alpha\nOmega', { anchor: 6, head: 11 });
  try {
    const anchor = h.capture();
    assert.deepEqual({ from: anchor.from, to: anchor.to }, { from: 6, to: 6 });
    assert.equal(anchor.mode, 'source');
    assert.equal(anchor.valid, true);
    assert.ok(anchor.id);
    h.getView().dispatch({ changes: { from: 0, insert: 'Start\n' } });
    assert.equal(anchor.from, 12);
    assert(h.insertAt(anchor, '[图片]'));
    assert.equal(h.getView().state.doc.toString(), 'Start\nAlpha\n[图片]Omega');
  } finally {
    h.close();
  }
});
test('多个上传锚点及刷新后恢复位置沿后续编辑保持稳定，禁用时不提前插入', () => {
  const h = codeEditorHarness('ABCD', { anchor: 2 });
  try {
    const first = h.capture(),
      second = h.track({ from: 2, to: 2 });
    h.getView().dispatch({ changes: { from: 0, to: 1, insert: '' } });
    assert.equal(second.from, 1);
    h.props.disabled = true;
    assert.equal(h.insertAt(first, 'x'), false);
    assert.equal(h.getView().state.doc.toString(), 'BCD');
    h.props.disabled = false;
    h.insertAt(first, 'x');
    assert.equal(second.from, 2);
    h.insertAt(second, 'y');
    assert.equal(h.getView().state.doc.toString(), 'BxyCD');
  } finally {
    h.close();
  }
});

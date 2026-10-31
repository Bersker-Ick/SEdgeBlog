import test from 'node:test';
import assert from 'node:assert/strict';
import { renderContent } from '../packages/render/src/index.ts';

// 构建期公式属于正文渲染契约。KaTeX 的版本由根 package.json 的 overrides 固定
// （rehype-katex 自身只声明 katex ^0.16），升级或再依赖 override 时必须靠这里
// 确认渲染没有退化——站点构建只能在 Linux 上跑，这条用例在任何平台都能跑。
test('构建期公式：行内、块级与 aligned 正常渲染且不产生告警', async () => {
  const markdown = [
    String.raw`行内 $E=mc^2$ 结束`,
    '',
    '$$',
    String.raw`\int_0^1 x^2 \, dx = \frac{1}{3}`,
    '$$',
    '',
    '$$',
    String.raw`\begin{aligned} a &= b + c \\ d &= e \end{aligned}`,
    '$$',
  ].join('\n');
  const result = await renderContent('markdown', markdown);
  assert.deepEqual(result.warnings, []);
  assert.equal((result.html.match(/class="katex"/g) ?? []).length, 3);
  assert.ok(result.html.includes('katex-display'), '块级公式要带 display 包装');
  assert.ok(
    result.html.includes('annotation encoding="application/x-tex"'),
    '要输出 MathML 的 TeX 注解',
  );
  assert.ok(!result.html.includes('katex-error'));
});

test('构建期公式：无法解析的公式降级为 katex-error 并只告警一次', async () => {
  const result = await renderContent(
    'markdown',
    String.raw`坏公式 $\frac{1}{$ 结束`,
  );
  assert.ok(result.html.includes('katex-error'));
  assert.equal(result.warnings.length, 1);
  assert.match(result.warnings[0], /KaTeX/);
});

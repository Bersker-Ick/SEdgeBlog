import test from 'node:test';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { promisify } from 'node:util';

const run = promisify(execFile);
const script = resolve('tools/check-theme-xss.mjs');

async function scan(...targets: string[]) {
  try {
    const { stdout, stderr } = await run(
      process.execPath,
      [script, ...targets],
      {
        cwd: resolve('.'),
      },
    );
    return { code: 0, stdout, stderr };
  } catch (error) {
    return {
      code: (error as { code?: number }).code ?? 1,
      stdout: (error as { stdout?: string }).stdout ?? '',
      stderr: (error as { stderr?: string }).stderr ?? '',
    };
  }
}

async function theme(source: string) {
  const root = await mkdtemp(join(tmpdir(), 'sedge-theme-xss-'));
  await mkdir(join(root, 'src'), { recursive: true });
  await writeFile(join(root, 'src', 'Comments.astro'), source);
  return { root, close: () => rm(root, { recursive: true, force: true }) };
}

test('内置主题与 theme-sdk 模板没有把访客留言交给 set:html', async () => {
  const result = await scan();
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, /主题模板 XSS 检查通过/);
});

test('评论字段、别名与模板字符串里的 set:html 都被点名，含文件与行号', async () => {
  const f = await theme(
    [
      '---',
      'const { snapshot, articleHtml } = Astro.props;',
      "const html = snapshot.comments.map((c) => c.body).join('');",
      'const { body: visitorText } = snapshot.comments[0];',
      'const label = `留言 ${snapshot.comments[0].name}`;',
      'const parts = [];',
      'for (const entry of snapshot.comments) parts.push(entry.body);',
      '---',
      '<p set:html={snapshot.comments[0].body}></p>',
      '<p set:html={html}></p>',
      '<p set:html={visitorText}></p>',
      '<span set:html={label}></span>',
      '<b set:html={parts[0]}></b>',
      '<i set:html={snapshot.comments.map((c) => c.website).join()}></i>',
      '<em',
      '  set:html={',
      '    visitorText',
      '  }',
      '></em>',
      '<div set:html={articleHtml}></div>',
      '<div set:html="<b>固定字面量</b>"></div>',
      '',
    ].join('\n'),
  );
  try {
    const result = await scan(f.root);
    assert.equal(result.code, 1);
    for (const line of [9, 10, 11, 12, 13, 14, 16])
      assert.match(
        result.stderr,
        new RegExp(`Comments\\.astro:${line}:\\d+`),
        `第 ${line} 行必须被报告`,
      );
    assert.doesNotMatch(result.stderr, /Comments\.astro:18:/);
    assert.doesNotMatch(result.stderr, /Comments\.astro:19:/);
    assert.match(result.stderr, /存储型 XSS/);
  } finally {
    await f.close();
  }
});

test('正文富文本与图标等受控 set:html 不被误判，单个文件也可直接检查', async () => {
  const f = await theme(
    [
      '---',
      'const { html, svg } = Astro.props;',
      'const list = posts.map((post) => post.title);',
      '---',
      '<div class="prose" set:html={html} />',
      '<div class="qr-image" set:html={svg} />',
      '<ul>{list.map((title) => <li>{title}</li>)}</ul>',
      '',
    ].join('\n'),
  );
  try {
    assert.equal((await scan(f.root)).code, 0);
    assert.equal((await scan(join(f.root, 'src', 'Comments.astro'))).code, 0);
  } finally {
    await f.close();
  }
});

test('路径缺失时以独立的退出码失败，不静默通过', async () => {
  const result = await scan('themes/not-a-theme');
  assert.equal(result.code, 2);
  assert.match(result.stderr, /路径不存在/);
});

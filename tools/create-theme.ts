import { cp, mkdir, readFile, writeFile } from 'node:fs/promises';
import { existsSync, readFileSync } from 'node:fs';
import { resolve, join, dirname } from 'node:path';
import { pathToFileURL } from 'node:url';
import { runtimeRoot } from '../packages/theme-tools/src/runtime.ts';
import { ThemeError } from '../packages/theme-tools/src/errors.ts';

function dependenciesDirectory() {
  for (let directory = runtimeRoot; ; directory = dirname(directory)) {
    if (existsSync(join(directory, 'node_modules', 'astro', 'package.json')))
      return join(directory, 'node_modules');
    if (dirname(directory) === directory)
      throw new ThemeError('THEME_DEV_DEPENDENCIES', '请先安装起步工具的依赖');
  }
}
export async function createThemeProject(destination: string) {
  const directory = resolve(destination);
  if (existsSync(directory))
    throw new ThemeError('THEME_CREATE_EXISTS', '目标目录已存在，请选择新目录');
  const deps = dependenciesDirectory();
  const needed = [
    'astro',
    'pagefind',
    'katex',
    'qrcode',
    'gray-matter',
    'hast-util-to-text',
    'rehype-katex',
    'rehype-parse',
    'rehype-raw',
    'rehype-sanitize',
    'rehype-stringify',
    'remark-gfm',
    'remark-math',
    'remark-parse',
    'remark-rehype',
    'shiki',
    'unified',
    'unist-util-visit',
    'zod',
    'tsx',
    'typescript',
    'fflate',
    'parse5-sax-parser',
    'semver',
    'tar',
    '@types/node',
    '@types/semver',
    '@types/qrcode',
  ];
  const dependencies = Object.fromEntries(
    needed.map((name) => [
      name,
      JSON.parse(readFileSync(join(deps, name, 'package.json'), 'utf8'))
        .version,
    ]),
  );
  await mkdir(directory, { recursive: true });
  await cp(join(runtimeRoot, 'themes/paper'), directory, { recursive: true });
  const manifest = JSON.parse(
    await readFile(join(directory, 'theme.json'), 'utf8'),
  );
  Object.assign(manifest, {
    id: 'example.my-theme',
    name: '我的主题',
    version: '1.0.0',
    author: '',
    description: '从 Paper 起步的独立主题。',
  });
  delete manifest.screenshot;
  await writeFile(
    join(directory, 'theme.json'),
    JSON.stringify(manifest, null, 2) + '\n',
  );
  const toolchain = join(directory, '.sedge-toolchain');
  await mkdir(toolchain);
  const filter = (source: string) =>
    !['node_modules', 'dist', '.astro', '.sedge', '.local'].includes(
      source.split('/').at(-1)!,
    );
  for (const path of [
    'apps/site',
    'packages/contracts',
    'packages/render',
    'packages/theme-sdk',
    'packages/theme-tools',
    'themes/paper',
    'themes/column',
  ]) {
    await mkdir(dirname(join(toolchain, path)), { recursive: true });
    await cp(join(runtimeRoot, path), join(toolchain, path), {
      recursive: true,
      filter,
    });
  }
  for (const file of [
    'package.json',
    'package-lock.json',
    'tsconfig.json',
    'tools/theme.ts',
    'tools/theme-dev.ts',
    'tools/create-theme.ts',
    'tools/theme-bootstrap.ts',
    'tools/theme-runner-entry.ts',
    'tools/check-theme-xss.mjs',
  ]) {
    await mkdir(dirname(join(toolchain, file)), { recursive: true });
    await cp(join(runtimeRoot, file), join(toolchain, file));
  }
  await writeFile(
    join(directory, 'package.json'),
    JSON.stringify(
      {
        name: 'my-sedge-theme',
        version: '1.0.0',
        private: true,
        type: 'module',
        engines: { node: '>=24.16.0 <25' },
        workspaces: [
          '.sedge-toolchain/apps/site',
          '.sedge-toolchain/packages/*',
        ],
        scripts: {
          dev: 'node --import tsx .sedge-toolchain/tools/theme.ts dev .',
          check: 'node --import tsx .sedge-toolchain/tools/theme.ts check .',
          pack: 'node --import tsx .sedge-toolchain/tools/theme.ts pack .',
          'check:xss': 'node .sedge-toolchain/tools/check-theme-xss.mjs src',
        },
        dependencies,
      },
      null,
      2,
    ) + '\n',
  );
  await writeFile(
    join(directory, '.gitignore'),
    'node_modules/\n.sedge/\ndist/\n*.sedge-theme.zip\n',
  );
  await writeFile(
    join(directory, 'README.md'),
    `# 我的主题\n\n使用 Node.js 24，首次运行 \`npm install\` 安装此项目的固定版本开发依赖。之后使用 \`npm ci\` 按生成的锁文件恢复。\n\n- \`npm run dev\`：在本机打开包含各类页面的开发站，模板修改自动更新。\n- \`npm run check\`：检查主题清单、配置、完整页面构建及静态产物。\n- \`npm run pack\`：检查通过后生成 \`.sedge/*.sedge-theme.zip\`，可上传到 SEdgeBlog。\n- \`npm run check:xss\`：扫描 \`src/\` 中的 Astro 模板，确认访客留言没有被 \`set:html\` 当作 HTML 输出。\n\n编辑 \`src/\` 中的 Astro 模板和样式；在 \`theme.json\` 修改主题 ID、名称和版本。首次分发请将 \`example.my-theme\` 改为自己的 ID。\n\n可在 \`theme-options.json\` 填写外观配置，在 \`theme-content.json\` 放置自己显式导出的内容包。未提供内容包时展示标明为开发样例的内容。样例、配置草稿、node_modules 和隐藏的开发工具目录均不进入主题 ZIP。\n\n\`.sedge-toolchain\` 是随项目携带的宿主、SDK 和工具源码，不依赖原博客仓库路径。它的依赖属于本地开发环境；安装主题 ZIP 时服务器不会执行 npm 安装或此项目的 scripts。\n\n本地 dev/check/pack 会执行你编写的主题代码，仅用于你信任的源码；服务器主题构建使用独立隔离 runner。\n`,
  );
  return directory;
}
if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(resolve(process.argv[1])).href
) {
  (process.argv[2]
    ? createThemeProject(process.argv[2])
    : Promise.reject(
        new ThemeError(
          'THEME_CREATE_ARGUMENT',
          '用法：create-theme.ts <新项目目录>',
        ),
      )
  )
    .then((directory) =>
      console.log(
        `已创建主题项目：${directory}\n进入目录后运行 npm install，再运行 npm run dev。`,
      ),
    )
    .catch((error) => {
      console.error(
        error instanceof ThemeError
          ? `${error.code}: ${error.message}`
          : '无法创建主题项目',
      );
      process.exitCode = 1;
    });
}

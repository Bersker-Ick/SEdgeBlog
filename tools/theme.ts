import {
  readFile,
  writeFile,
  mkdir,
  rm,
  symlink,
  copyFile,
  lstat,
} from 'node:fs/promises';
import { existsSync } from 'node:fs';
import { resolve, join, dirname } from 'node:path';
import { pathToFileURL } from 'node:url';
import { randomUUID } from 'node:crypto';
import {
  inspectThemeDirectory,
  packTheme,
  validateThemeOptions,
  runtimeDigest,
  ThemeError,
} from '../packages/theme-tools/src/index.ts';
import { runtimeRoot } from '../packages/theme-tools/src/runtime.ts';
import {
  executeSiteBuild,
  collectArtifact,
  validateArtifactFiles,
} from '../packages/theme-tools/src/build.ts';
import {
  SiteSettingsSchema,
  PublishedExtensionsSchema,
  type ContentBundle,
} from '../packages/contracts/src/index.ts';
import type { ThemePackage } from '../packages/contracts/src/themes.ts';

export async function prepareDevelopmentRuntime(project: string) {
  process.env.SEDGE_THEME_BUILD_MODE = 'trusted-local';
  if (
    dirname(runtimeRoot) === project &&
    runtimeRoot.endsWith('.sedge-toolchain')
  ) {
    const dependencies = join(project, 'node_modules');
    if (!existsSync(join(dependencies, 'astro')))
      throw new ThemeError(
        'THEME_DEV_DEPENDENCIES',
        '请先在主题项目运行 npm install',
      );
    const link = join(runtimeRoot, 'node_modules');
    if (!existsSync(link)) await symlink(dependencies, link, 'junction');
    const lock = join(project, 'package-lock.json');
    if (!existsSync(lock))
      throw new ThemeError(
        'THEME_DEV_DEPENDENCIES',
        '缺少开发依赖锁文件，请运行 npm install',
      );
    await copyFile(lock, join(runtimeRoot, 'package-lock.json'));
  }
}
export async function developmentBundle(
  project: string,
  theme: ThemePackage,
  port = 4321,
): Promise<ContentBundle & { schemaVersion: 2 }> {
  let options: unknown = {};
  try {
    options = JSON.parse(
      await readFile(join(project, 'theme-options.json'), 'utf8'),
    );
  } catch (error) {
    if (!(
      error &&
      typeof error === 'object' &&
      'code' in error &&
      error.code === 'ENOENT'
    ))
      throw new ThemeError(
        'THEME_DEV_OPTIONS',
        'theme-options.json 不是有效 JSON',
      );
  }
  let source: any;
  try {
    source = JSON.parse(
      await readFile(join(project, 'theme-content.json'), 'utf8'),
    );
  } catch (error) {
    if (!(
      error &&
      typeof error === 'object' &&
      'code' in error &&
      error.code === 'ENOENT'
    ))
      throw new ThemeError(
        'THEME_DEV_CONTENT',
        'theme-content.json 不是有效 JSON',
      );
  }
  const date = '2026-01-01T00:00:00.000Z';
  const example = (i: number) => ({
    id: `theme-example-${i}`,
    revision: 1,
    kind: i === 13 ? 'page' : 'post',
    path: i === 1 ? '/hello-theme' : i === 13 ? '/about' : `/example-${i}`,
    title:
      i === 1
        ? '开发样例：阅读与主题排版'
        : i === 13
          ? '开发样例：关于页面'
          : `开发样例 ${i}`,
    format: 'markdown',
    body: '# 主题排版\n\n这是开发工具自带的样例，可用自己的本地导出内容替换。\n\n## 公式与代码\n\n$a^2+b^2=c^2$\n\n```ts\nconst theme = "my-theme";\n```\n\n- 一个列表项\n- 另一个列表项\n',
    excerpt: '用于开发与检查页面布局的本地样例。',
    tags: ['主题开发'],
    categories: ['示例'],
    cover: '',
    publishedAt: date,
    updatedAt: date,
    commentEnabled: true,
    license: 'CC0',
    snapshot: { comments: [], likes: 0, views: 0, generatedAt: date },
  });
  if (
    source &&
    (!Array.isArray(source.contents) || !Array.isArray(source.redirects))
  )
    throw new ThemeError(
      'THEME_DEV_CONTENT',
      '本地内容包必须包含 contents 和 redirects',
    );
  return {
    schemaVersion: 2,
    releaseId: 'local-theme-development',
    generation: 1,
    generatedAt: date,
    preview: true,
    ...(source?.extensions
      ? { extensions: PublishedExtensionsSchema.parse(source.extensions) }
      : {}),
    settings: SiteSettingsSchema.parse({
      ...(source?.settings ?? {}),
      title: source?.settings?.title ?? '主题开发',
      siteUrl: `http://localhost:${port}`,
      apiUrl: '',
    }),
    contents:
      source?.contents ?? Array.from({ length: 13 }, (_, i) => example(i + 1)),
    redirects: source?.redirects ?? [
      { from: '/old-example', to: '/hello-theme' },
    ],
    theme: {
      id: theme.manifest.id,
      version: theme.manifest.version,
      packageDigest: theme.packageDigest,
      themeApiVersion: '1.0.0',
      settingsSchemaVersion: theme.manifest.settingsSchemaVersion,
      configRevision: 0,
      options: validateThemeOptions(theme.settingsSchema, options),
      runtimeDigest: runtimeDigest(),
    },
  };
}
export async function checkTheme(project: string) {
  await prepareDevelopmentRuntime(project);
  const theme = inspectThemeDirectory(project),
    bundle = await developmentBundle(project, theme),
    work = join(project, '.sedge', `check-${randomUUID()}`);
  try {
    const result = await executeSiteBuild(bundle, theme.directory, work),
      files = await collectArtifact(result.directory);
    validateArtifactFiles(files, bundle);
    return {
      theme,
      pages: [...files.keys()].filter((p) => p.endsWith('.html')).length,
    };
  } catch (error) {
    if (error && typeof error === 'object' && 'buildLog' in error) {
      await mkdir(join(project, '.sedge'), { recursive: true });
      await writeFile(
        join(project, '.sedge/check.log'),
        String(error.buildLog),
        { mode: 0o600 },
      );
    }
    throw error;
  } finally {
    await rm(work, { recursive: true, force: true });
  }
}
async function main() {
  const action = process.argv[2] ?? 'check',
    project = resolve(process.argv[3] ?? '.');
  if (action === 'dev') {
    await prepareDevelopmentRuntime(project);
    const portAt = process.argv.indexOf('--port'),
      port = portAt < 0 ? 4321 : Number(process.argv[portAt + 1]);
    if (!Number.isInteger(port) || port < 1024 || port > 65535)
      throw new ThemeError(
        'THEME_DEV_PORT',
        '开发端口必须是 1024–65535 之间的整数',
      );
    const { developTheme } = await import('./theme-dev.ts');
    await developTheme(project, port);
    return;
  }
  if (!['check', 'pack'].includes(action))
    throw new ThemeError(
      'THEME_CLI_ARGUMENT',
      '用法：theme.ts dev|check|pack <主题目录> [--port 4321]',
    );
  const checked = await checkTheme(project);
  if (action === 'check')
    console.log(
      `主题检查通过：${checked.theme.manifest.name} ${checked.theme.manifest.version}，${checked.pages} 个页面。`,
    );
  else {
    const destination = join(
      project,
      '.sedge',
      `${checked.theme.manifest.id}-${checked.theme.manifest.version}.sedge-theme.zip`,
    );
    await mkdir(dirname(destination), { recursive: true });
    await writeFile(destination, await packTheme(project), { mode: 0o600 });
    console.log(`主题已打包：${destination}`);
  }
}
if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(resolve(process.argv[1])).href
)
  main().catch((error) => {
    console.error(
      error instanceof ThemeError
        ? `${error.code}: ${error.message}`
        : '主题开发命令失败',
    );
    process.exitCode = 1;
  });

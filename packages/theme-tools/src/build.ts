import { spawn } from 'node:child_process';
import { SAXParser } from 'parse5-sax-parser';
import { readFile, readdir, lstat, mkdir, writeFile } from 'node:fs/promises';
import { resolve, join, dirname, relative } from 'node:path';
import {
  ContentInputSchema,
  PublishedExtensionsSchema,
  collectionDefinitions,
  categoryEntries,
  validatePublicPaths,
  legacyHomeRedirects,
  SiteSettingsSchema,
  taxonomyPath,
  type ContentBundle,
} from '../../contracts/src/index.ts';
import { ThemeSnapshotSchema } from '../../contracts/src/themes.ts';
import { runtimeRoot, runtimeDigest } from './runtime.ts';
import { ThemeError, fail } from './errors.ts';
import { inspectThemeDirectory, validateThemeOptions } from './index.ts';
import { ARTIFACT_LIMITS, safePath, type ArchiveFiles } from './zip.ts';

export function validateBuildInput(
  value: unknown,
): asserts value is ContentBundle & { schemaVersion: 2 } {
  const bundle = value as any;
  if (
    !bundle ||
    bundle.schemaVersion !== 2 ||
    !/^[A-Za-z0-9_-]{1,100}$/.test(bundle.releaseId) ||
    !Number.isInteger(bundle.generation) ||
    bundle.generation < 0 ||
    !Array.isArray(bundle.contents) ||
    bundle.contents.length > 10000 ||
    !Array.isArray(bundle.redirects) ||
    bundle.redirects.length > 2000 ||
    (bundle.preview !== undefined && typeof bundle.preview !== 'boolean') ||
    !SiteSettingsSchema.safeParse(bundle.settings).success ||
    !ThemeSnapshotSchema.safeParse(bundle.theme).success
  )
    fail('THEME_BUILD_INPUT', '主题构建输入不符合冻结发布格式');
  if (
    bundle.extensions !== undefined &&
    !PublishedExtensionsSchema.safeParse(bundle.extensions).success
  )
    fail('THEME_BUILD_INPUT', '插件公开快照格式无效');
  for (const content of bundle.contents) {
    if (
      !ContentInputSchema.safeParse(content).success ||
      typeof content.id !== 'string' ||
      content.id.length > 100 ||
      !Number.isInteger(content.revision)
    )
      fail('THEME_BUILD_INPUT', '发布内容格式无效');
  }
  for (const redirect of bundle.redirects)
    if (
      !redirect ||
      typeof redirect.from !== 'string' ||
      typeof redirect.to !== 'string' ||
      !/^\/(?!\/)/.test(redirect.from) ||
      !/^\/(?!\/)/.test(redirect.to)
    )
      fail('THEME_BUILD_INPUT', '发布重定向格式无效');
  try {
    validatePublicPaths(
      bundle.contents,
      bundle.redirects,
      bundle.settings.pageSize,
      bundle.extensions,
      bundle.settings.enhancements,
      bundle.settings.categoryDefinitions,
    );
  } catch {
    fail('THEME_BUILD_INPUT', '公开内容路由冲突');
  }
}
export function verifyThemeInput(
  bundle: ContentBundle,
  themeDirectory: string,
) {
  validateBuildInput(bundle);
  const theme = inspectThemeDirectory(themeDirectory),
    snapshot = bundle.theme;
  if (
    theme.packageDigest !== snapshot.packageDigest ||
    theme.manifest.id !== snapshot.id ||
    theme.manifest.version !== snapshot.version ||
    theme.manifest.settingsSchemaVersion !== snapshot.settingsSchemaVersion
  )
    fail('THEME_SNAPSHOT_MISMATCH', '主题包与冻结配置身份不一致');
  if (runtimeDigest() !== snapshot.runtimeDigest)
    fail(
      'THEME_RUNTIME_MISMATCH',
      '冻结发布需要其他构建环境，请恢复对应摘要的 builder 镜像',
    );
  const options = validateThemeOptions(theme.settingsSchema, snapshot.options);
  for (const collection of collectionDefinitions(
    bundle.contents,
    bundle.extensions,
    bundle.settings.pageSize,
  ))
    if (!theme.manifest.capabilities?.includes(`collection:${collection.kind}`))
      fail(
        'THEME_CAPABILITY_REQUIRED',
        '此主题版本不支持已启用的内容集合，请选择兼容主题重新预览',
      );
  if (
    JSON.stringify(Object.entries(options).sort()) !==
    JSON.stringify(Object.entries(snapshot.options).sort())
  )
    fail('THEME_OPTIONS_INVALID', '冻结主题配置不完整，必须先应用默认值');
  return theme;
}
export async function executeSiteBuild(
  bundle: ContentBundle,
  themeDirectory: string,
  workDirectory: string,
): Promise<{ directory: string; log: string }> {
  verifyThemeInput(bundle, themeDirectory);
  const work = resolve(workDirectory),
    output = join(work, 'output'),
    bundleFile = join(work, 'bundle.json');
  await mkdir(work, { recursive: true, mode: 0o700 });
  await writeFile(bundleFile, JSON.stringify(bundle), { mode: 0o600 });
  const env: NodeJS.ProcessEnv = {
    PATH: process.env.PATH,
    HOME: work,
    TMPDIR: work,
    NODE_ENV: 'production',
    CI: 'true',
    ASTRO_TELEMETRY_DISABLED: '1',
    SEDGE_BUNDLE_PATH: bundleFile,
    SEDGE_OUTPUT_DIR: output,
    SEDGE_THEME_DIR: resolve(themeDirectory),
    SEDGE_THEME_WORK_DIR: join(work, 'cache'),
  };
  const log = await new Promise<string>((accept, reject) => {
    const child = spawn(
      process.execPath,
      [join(runtimeRoot, 'apps/site/scripts/build.mjs')],
      {
        cwd: join(runtimeRoot, 'apps/site'),
        env,
        shell: false,
        detached: process.platform !== 'win32',
        stdio: ['ignore', 'pipe', 'pipe'],
      },
    );
    let logs = '',
      expired = false;
    const stop = () => {
      try {
        if (process.platform !== 'win32' && child.pid)
          process.kill(-child.pid, 'SIGKILL');
        else child.kill('SIGKILL');
      } catch {}
    };
    const timer = setTimeout(() => {
      expired = true;
      stop();
    }, 240000);
    for (const output of [child.stdout, child.stderr])
      output.on('data', (chunk: Buffer) => {
        if (logs.length < 1000000)
          logs += chunk.toString().slice(0, 1000000 - logs.length);
      });
    child.on('error', () => {
      clearTimeout(timer);
      reject(new ThemeError('THEME_BUILD_START', '构建子进程无法启动'));
    });
    child.on('close', (code) => {
      clearTimeout(timer);
      if (expired)
        reject(new ThemeError('THEME_BUILD_TIMEOUT', '主题构建超时'));
      else if (code !== 0) {
        const error = new ThemeError(
          'THEME_BUILD_FAILED',
          '主题构建失败，请检查主题模板与构建日志',
        );
        Object.assign(error, { buildLog: logs });
        reject(error);
      } else accept(logs);
    });
  });
  return { directory: output, log };
}
export async function collectArtifact(
  directory: string,
): Promise<ArchiveFiles> {
  const root = resolve(directory),
    files: ArchiveFiles = new Map();
  let total = 0;
  const folded = new Set<string>();
  async function walk(path: string) {
    for (const entry of await readdir(path, { withFileTypes: true })) {
      const full = join(path, entry.name),
        name = relative(root, full).split('\\').join('/');
      safePath(name, true);
      if (folded.has(name.toLowerCase()))
        fail('THEME_OUTPUT_PATH', '静态产物包含大小写冲突');
      folded.add(name.toLowerCase());
      const stat = await lstat(full);
      if (stat.isSymbolicLink() || (!stat.isFile() && !stat.isDirectory()))
        fail('THEME_OUTPUT_PATH', '静态产物包含链接或特殊文件');
      if (stat.isDirectory()) await walk(full);
      else {
        if (
          /(^|\/)(?:\.git|node_modules)(?:\/|$)|(^|\/)(?:\.env(?:\..*)?|.*\.(?:sqlite|db|pem|key))$/i.test(
            name,
          )
        )
          fail('THEME_OUTPUT_PRIVATE', '静态产物含有不允许发布的文件');
        if (
          stat.size > ARTIFACT_LIMITS.file ||
          total + stat.size > ARTIFACT_LIMITS.expanded ||
          files.size >= ARTIFACT_LIMITS.count
        )
          fail('THEME_OUTPUT_SIZE', '静态产物超过文件或总大小限制');
        total += stat.size;
        files.set(name, await readFile(full));
      }
    }
  }
  await walk(root);
  return files;
}
function pathFile(path: string) {
  return path === '/'
    ? 'index.html'
    : `${decodeURIComponent(path.replace(/^\//, '').replace(/\/$/, ''))}/index.html`;
}
function htmlStructure(html: string) {
  const result = { html: 0, head: 0, title: 0, canonical: 0, bodyMarker: 0 };
  const parser = new SAXParser();
  parser.resume();
  parser.on('startTag', (token) => {
    if (
      token.tagName === 'html' ||
      token.tagName === 'head' ||
      token.tagName === 'title'
    )
      result[token.tagName]++;
    if (
      token.tagName === 'link' &&
      token.attrs.some(
        (attr) =>
          attr.name === 'rel' &&
          attr.value.toLowerCase().split(/\s+/).includes('canonical'),
      )
    )
      result.canonical++;
    if (token.attrs.some((attr) => attr.name === 'data-pagefind-body'))
      result.bodyMarker++;
  });
  parser.end(html);
  return result;
}
export function validateArtifactFiles(
  files: ArchiveFiles,
  bundle: ContentBundle,
) {
  for (const name of files.keys())
    if (
      /^_media(?:\/|$)/i.test(name) ||
      [
        '_headers',
        '_redirects',
        '_worker.js',
        '_routes.json',
        'edgeone.json',
      ].includes(name.toLowerCase())
    )
      fail(
        'THEME_OUTPUT_RESERVED',
        '主题产物占用平台保留的素材路径或响应头配置',
      );
  const paths = new Set([
    '/',
    '/archives',
    '/tags',
    '/categories',
    '/search',
    '/ly',
  ]);
  for (const content of bundle.contents) paths.add(content.path);
  for (const collection of collectionDefinitions(
    bundle.contents,
    bundle.extensions,
    bundle.settings.pageSize,
  )) {
    paths.add(collection.path);
    const count =
      collection.kind === 'feeds'
        ? (bundle.extensions?.feeds.length ?? 0)
        : bundle.contents.filter((c) => c.kind === collection.contentKind)
            .length;
    for (let page = 2; page <= Math.ceil(count / collection.pageSize); page++)
      paths.add(`${collection.path}/page/${page}`);
  }
  if (bundle.settings.enhancements?.safeLinks) paths.add('/out');
  const posts = bundle.contents.filter((c) => c.kind === 'post');
  for (
    let i = 2;
    i <= Math.ceil(posts.length / bundle.settings.pageSize);
    i++
  ) {
    paths.add(`/page/${i}`);
    paths.add(`/index/page/${i}`);
  }
  for (const content of posts) {
    for (const tag of content.tags) paths.add(taxonomyPath('tags', tag));
  }
  for (const category of categoryEntries(
    bundle.contents,
    bundle.settings.categoryDefinitions,
  ))
    paths.add(category.href);
  for (const redirect of bundle.redirects) paths.add(redirect.from);
  for (const redirect of legacyHomeRedirects(bundle.contents, bundle.redirects))
    paths.add(redirect.from);
  const expected = new Set([...paths].map(pathFile));
  expected.add('404.html');
  for (const file of expected)
    if (!files.has(file))
      fail('THEME_OUTPUT_ROUTES', '主题构建缺少站点页面，不能发布不完整路由');
  for (const name of files.keys())
    if (name.endsWith('.html') && !expected.has(name))
      fail('THEME_OUTPUT_ROUTES', '主题构建生成了未声明的页面路由');
  for (const name of ['rss.xml', 'sitemap.xml', 'robots.txt'])
    if (!files.has(name))
      fail('THEME_OUTPUT_REQUIRED', '静态产物缺少订阅或站点索引文件');
  if (bundle.settings.enhancements?.pwa && !bundle.preview)
    for (const name of [
      'manifest.webmanifest',
      'sw.js',
      'release-version.json',
    ])
      if (!files.has(name))
        fail('THEME_OUTPUT_REQUIRED', '静态产物缺少离线访问资源');
  if (
    ![...files.keys()].some(
      (name) => name.startsWith('pagefind/') && name.endsWith('.js'),
    )
  )
    fail('THEME_OUTPUT_REQUIRED', '静态搜索索引缺失');
  const articles = new Set(
    bundle.contents.map((content) => pathFile(content.path)),
  );
  for (const name of expected) {
    const structure = htmlStructure(files.get(name)!.toString('utf8'));
    if (
      structure.html !== 1 ||
      structure.head !== 1 ||
      structure.title !== 1 ||
      structure.canonical > 1
    )
      fail(
        'THEME_OUTPUT_HEAD',
        '主题不得重复生成 html、head、标题或 canonical',
      );
    if (articles.has(name) && !structure.bodyMarker)
      fail('THEME_OUTPUT_BODY', '文章模板缺少正文搜索标记');
    if (articles.has(name) && !structure.canonical)
      fail('THEME_OUTPUT_HEAD', '文章页面缺少规范链接');
  }
}
export async function writeArtifactFiles(
  files: ArchiveFiles,
  directory: string,
) {
  await mkdir(directory, { recursive: true, mode: 0o700 });
  for (const [name, bytes] of files) {
    safePath(name, true);
    const target = join(directory, name);
    await mkdir(dirname(target), { recursive: true });
    await writeFile(target, bytes, { flag: 'wx', mode: 0o600 });
  }
}

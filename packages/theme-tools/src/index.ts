import { createHash, randomUUID } from 'node:crypto';
import {
  readFileSync,
  readdirSync,
  lstatSync,
  mkdirSync,
  writeFileSync,
  renameSync,
  rmSync,
  existsSync,
  chmodSync,
} from 'node:fs';
import { resolve, dirname, join, relative, extname } from 'node:path';
import { fileURLToPath } from 'node:url';
import semver from 'semver';
import ts from 'typescript';
import {
  THEME_API_VERSION,
  ThemeManifestSchema,
  ThemeDigestSchema,
  type ThemePackage,
  type ThemeManifest,
} from '../../contracts/src/themes.ts';
import { ThemeError, fail } from './errors.ts';
import { inspectSettingsSchema, validateThemeOptions } from './settings.ts';
import {
  readZip,
  writeZip,
  safePath,
  THEME_LIMITS,
  type ArchiveFiles,
} from './zip.ts';
export { ThemeError, validateThemeOptions };
export { migrateThemeOptions } from './settings.ts';
export { readZip, writeZip, ARTIFACT_LIMITS, THEME_LIMITS } from './zip.ts';
export { runtimeDigest, runtimeRoot, RUNTIME_NODE_VERSION } from './runtime.ts';

const hostRoot = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const generatedManifest = 'theme-files.json';
const ignoredDirectories = new Set([
  'node_modules',
  '.git',
  '.sedge',
  '.sedge-toolchain',
  'dist',
  '.astro',
]);
const ignoredDevelopmentFiles = new Set([
  'package.json',
  'package-lock.json',
  'theme-options.json',
  'theme-content.json',
  'tsconfig.json',
  '.gitignore',
]);
const sourceExtensions = new Set([
  '.astro',
  '.ts',
  '.js',
  '.mjs',
  '.css',
  '.json',
]);
const assetExtensions = new Set([
  '.png',
  '.jpg',
  '.jpeg',
  '.webp',
  '.gif',
  '.avif',
  '.svg',
  '.ico',
  '.woff',
  '.woff2',
  '.ttf',
  '.otf',
  '.mp4',
  '.webm',
  '.mp3',
  '.ogg',
  '.txt',
  '.json',
]);
const hash = (value: string | Uint8Array) =>
  createHash('sha256').update(value).digest('hex');
export function themeRoot(root?: string): string {
  return resolve(
    root ??
      process.env.SEDGE_THEME_ROOT ??
      join(process.env.SEDGE_DATA_DIR ?? '.local/data', 'themes'),
  );
}
export function themeArchivePath(digest: string, root?: string): string {
  if (!ThemeDigestSchema.safeParse(digest).success)
    fail('THEME_DIGEST_INVALID', '主题摘要格式无效');
  return join(themeRoot(root), `${digest}.sedge-theme.zip`);
}
function permitted(name: string) {
  if (
    [
      'theme.json',
      'settings.schema.json',
      generatedManifest,
      'LICENSE',
      'LICENSE.md',
      'LICENSE.txt',
      'README.md',
    ].includes(name)
  )
    return true;
  if (/^screenshot\.(png|jpe?g|webp)$/.test(name)) return true;
  if (name.startsWith('src/') && sourceExtensions.has(extname(name)))
    return true;
  if (
    name.startsWith('public/') &&
    assetExtensions.has(extname(name).toLowerCase())
  )
    return true;
  return false;
}
function inventoryFiles(directory: string, development: boolean): ArchiveFiles {
  const root = resolve(directory),
    files: ArchiveFiles = new Map(),
    names = new Set<string>();
  let total = 0;
  if (!lstatSync(root).isDirectory())
    fail('THEME_DIRECTORY_INVALID', '主题目录不存在或不是普通目录');
  function walk(path: string) {
    for (const entry of readdirSync(path, { withFileTypes: true })) {
      const full = join(path, entry.name),
        name = relative(root, full).split('\\').join('/');
      if (
        development &&
        ((entry.isDirectory() && ignoredDirectories.has(entry.name)) ||
          (path === root &&
            (ignoredDevelopmentFiles.has(entry.name) ||
              entry.name.endsWith('.sedge-theme.zip'))))
      )
        continue;
      safePath(name);
      const folded = name.toLowerCase();
      if (names.has(folded))
        fail('THEME_ARCHIVE_DUPLICATE', '主题目录存在大小写冲突');
      names.add(folded);
      const stat = lstatSync(full);
      if (stat.isSymbolicLink() || (!stat.isDirectory() && !stat.isFile()))
        fail('THEME_ARCHIVE_LINK', '主题不能包含链接或特殊文件');
      if (stat.isDirectory()) walk(full);
      else {
        if (!permitted(name))
          fail('THEME_FILE_TYPE', `主题包不支持文件：${name}`);
        if (
          stat.size > THEME_LIMITS.file ||
          total + stat.size > THEME_LIMITS.expanded ||
          files.size >= THEME_LIMITS.count
        )
          fail('THEME_ARCHIVE_SIZE', '主题文件大小或数量超过限制');
        total += stat.size;
        files.set(name, readFileSync(full));
      }
    }
  }
  walk(root);
  return files;
}
function fileList(files: ArchiveFiles) {
  return [...files]
    .filter(([name]) => name !== generatedManifest)
    .sort(([a], [b]) => a.localeCompare(b, 'en'))
    .map(([path, body]) => ({ path, bytes: body.length, sha256: hash(body) }));
}
function readJson(files: ArchiveFiles, name: string): unknown {
  const body = files.get(name);
  if (!body || body.length > 128 * 1024)
    fail('THEME_MANIFEST_INVALID', '主题清单或配置文件缺失、过大');
  try {
    return JSON.parse(body.toString('utf8'));
  } catch {
    fail('THEME_MANIFEST_INVALID', '主题清单或配置不是有效 JSON');
  }
}
function inspectEntry(files: ArchiveFiles, manifest: ThemeManifest) {
  const entry = manifest.entry.slice(2),
    body = files.get(entry);
  if (!body || !/\.(m?js|ts)$/.test(entry))
    fail('THEME_ENTRY_INVALID', '主题入口文件缺失或格式不受支持');
  const tree = ts.createSourceFile(
    entry,
    body.toString('utf8'),
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TS,
  );
  if ((tree as any).parseDiagnostics?.length)
    fail('THEME_ENTRY_INVALID', '主题入口存在语法错误');
  const exports = new Set<string>();
  for (const statement of tree.statements) {
    if (
      ts.isExportDeclaration(statement) &&
      statement.exportClause &&
      ts.isNamedExports(statement.exportClause)
    ) {
      for (const element of statement.exportClause.elements)
        if (!element.isTypeOnly && !statement.isTypeOnly)
          exports.add(element.name.text);
    } else if (
      ts.isVariableStatement(statement) &&
      statement.modifiers?.some((m) => m.kind === ts.SyntaxKind.ExportKeyword)
    ) {
      for (const declaration of statement.declarationList.declarations)
        if (ts.isIdentifier(declaration.name))
          exports.add(declaration.name.text);
    }
    if (
      (ts.isImportDeclaration(statement) ||
        ts.isExportDeclaration(statement)) &&
      statement.moduleSpecifier &&
      ts.isStringLiteral(statement.moduleSpecifier)
    ) {
      const specifier = statement.moduleSpecifier.text;
      if (specifier.startsWith('.')) {
        const target = relative('.', join(dirname(entry), specifier))
          .split('\\')
          .join('/');
        safePath(target);
        if (
          ![
            target,
            `${target}.ts`,
            `${target}.js`,
            `${target}.astro`,
            `${target}/index.ts`,
          ].some((p) => files.has(p))
        )
          fail('THEME_ENTRY_INVALID', '主题入口引用了缺失的文件');
      }
    }
  }
  const required = [
    'Layout',
    'Home',
    'Article',
    'Page',
    'Listing',
    'Archive',
    'Taxonomy',
    'Search',
    'Guestbook',
    'NotFound',
  ];
  if (required.some((name) => !exports.has(name)))
    fail(
      'THEME_TEMPLATES_MISSING',
      '主题入口必须静态导出 Layout 和全部九种页面模板',
    );
}
function inspectScreenshot(files: ArchiveFiles, path?: string) {
  if (!path) return;
  const name = path.slice(2),
    bytes = files.get(name);
  if (!bytes || bytes.length > 4 * 1024 * 1024)
    fail('THEME_SCREENSHOT_INVALID', '主题截图缺失或超过 4 MiB');
  let width = 0,
    height = 0;
  if (
    /\.png$/.test(name) &&
    bytes.length >= 33 &&
    bytes
      .subarray(0, 8)
      .equals(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10])) &&
    bytes.toString('ascii', 12, 16) === 'IHDR'
  ) {
    width = bytes.readUInt32BE(16);
    height = bytes.readUInt32BE(20);
  } else if (/\.jpe?g$/.test(name) && bytes[0] === 255 && bytes[1] === 216) {
    for (let i = 2; i + 8 < bytes.length;) {
      if (bytes[i] !== 255) break;
      const marker = bytes[i + 1],
        size = bytes.readUInt16BE(i + 2);
      if ([0xc0, 0xc1, 0xc2].includes(marker)) {
        height = bytes.readUInt16BE(i + 5);
        width = bytes.readUInt16BE(i + 7);
        break;
      }
      if (size < 2) break;
      i += size + 2;
    }
  } else if (
    /\.webp$/.test(name) &&
    bytes.length >= 30 &&
    bytes.toString('ascii', 0, 4) === 'RIFF' &&
    bytes.toString('ascii', 8, 12) === 'WEBP'
  ) {
    if (bytes.toString('ascii', 12, 16) === 'VP8X') {
      width = 1 + bytes.readUIntLE(24, 3);
      height = 1 + bytes.readUIntLE(27, 3);
    } else if (
      bytes.toString('ascii', 12, 16) === 'VP8 ' &&
      bytes[23] === 0x9d &&
      bytes[24] === 1 &&
      bytes[25] === 0x2a
    ) {
      width = bytes.readUInt16LE(26) & 0x3fff;
      height = bytes.readUInt16LE(28) & 0x3fff;
    } else if (
      bytes.toString('ascii', 12, 16) === 'VP8L' &&
      bytes[20] === 0x2f
    ) {
      const bits = bytes.readUInt32LE(21);
      width = (bits & 0x3fff) + 1;
      height = ((bits >>> 14) & 0x3fff) + 1;
    }
  }
  if (!width || !height || width > 4096 || height > 4096)
    fail(
      'THEME_SCREENSHOT_INVALID',
      '截图必须是尺寸不超过 4096 的 PNG、JPEG 或 WebP 栅格图片',
    );
}
function inspectFiles(files: ArchiveFiles, directory: string): ThemePackage {
  for (const name of files.keys())
    if (!permitted(name)) fail('THEME_FILE_TYPE', `主题包不支持文件：${name}`);
  const parsed = ThemeManifestSchema.safeParse(readJson(files, 'theme.json'));
  if (!parsed.success)
    fail('THEME_MANIFEST_INVALID', 'theme.json 不符合主题清单格式');
  const manifest = parsed.data;
  try {
    if (
      !semver.satisfies(THEME_API_VERSION, manifest.themeApi, {
        includePrerelease: false,
      })
    )
      fail('THEME_API_UNSUPPORTED', '此主题需要其他版本的主题 API');
  } catch (error) {
    if (error instanceof ThemeError) throw error;
    fail('THEME_API_UNSUPPORTED', '主题 API 兼容范围无效');
  }
  const settingsSchema = inspectSettingsSchema(
    readJson(files, manifest.settings.slice(2)),
  );
  if (
    !['LICENSE', 'LICENSE.md', 'LICENSE.txt'].some(
      (p) => files.has(p) && files.get(p)!.length > 0,
    )
  )
    fail('THEME_LICENSE_MISSING', '主题包必须携带许可证文件');
  inspectEntry(files, manifest);
  inspectScreenshot(files, manifest.screenshot);
  const list = fileList(files);
  if (files.has(generatedManifest)) {
    const supplied = readJson(files, generatedManifest) as any;
    if (
      supplied?.schemaVersion !== 1 ||
      JSON.stringify(supplied.files) !== JSON.stringify(list)
    )
      fail('THEME_FILES_CHANGED', '主题文件清单与实际文件不一致');
  }
  return {
    packageDigest: hash(JSON.stringify(list)),
    directory: resolve(directory),
    manifest,
    settingsSchema,
  };
}
export function inspectThemeDirectory(directory: string): ThemePackage {
  try {
    return inspectFiles(inventoryFiles(directory, true), directory);
  } catch (error) {
    if (error instanceof ThemeError) throw error;
    fail('THEME_DIRECTORY_INVALID', '无法完整读取主题目录');
  }
}
export async function packTheme(directory: string): Promise<Uint8Array> {
  const files = inventoryFiles(directory, true);
  inspectFiles(files, directory);
  files.set(
    generatedManifest,
    Buffer.from(JSON.stringify({ schemaVersion: 1, files: fileList(files) })),
  );
  const bytes = writeZip(files);
  if (bytes.length > THEME_LIMITS.archive)
    fail('THEME_ARCHIVE_SIZE', '主题归档超过 24 MiB，请减少资源体积');
  return bytes;
}
function storeFiles(
  files: ArchiveFiles,
  archive: Uint8Array,
  root: string,
): ThemePackage {
  const inspected = inspectFiles(files, root),
    directory = join(root, inspected.packageDigest),
    archivePath = themeArchivePath(inspected.packageDigest, root);
  mkdirSync(root, { recursive: true, mode: 0o700 });
  if (existsSync(directory))
    return readThemePackage(inspected.packageDigest, root);
  const temporary = join(root, `.install-${randomUUID()}`);
  mkdirSync(temporary, { mode: 0o700 });
  try {
    for (const [name, body] of files) {
      const target = join(temporary, name);
      mkdirSync(dirname(target), { recursive: true, mode: 0o755 });
      writeFileSync(target, body, { flag: 'wx', mode: 0o444 });
    }
    if (existsSync(archivePath)) {
      const previous = inspectFiles(
        readZip(readFileSync(archivePath)),
        temporary,
      );
      if (previous.packageDigest !== inspected.packageDigest)
        fail('THEME_FILES_CHANGED', '已有主题归档与摘要不一致');
    } else writeFileSync(archivePath, archive, { flag: 'wx', mode: 0o444 });
    try {
      renameSync(temporary, directory);
    } catch (error) {
      if (!existsSync(directory)) throw error;
    }
    return readThemePackage(inspected.packageDigest, root);
  } finally {
    rmSync(temporary, { recursive: true, force: true });
  }
}
export async function installThemeArchive(
  bytes: Uint8Array,
  root?: string,
): Promise<ThemePackage> {
  return storeFiles(readZip(bytes), bytes, themeRoot(root));
}
export function readThemePackage(digest: string, root?: string): ThemePackage {
  const archive = themeArchivePath(digest, root),
    directory = join(themeRoot(root), digest);
  try {
    const inspected = inspectFiles(inventoryFiles(directory, false), directory);
    if (!lstatSync(archive).isFile() || lstatSync(archive).isSymbolicLink())
      fail('THEME_ARCHIVE_LINK', '主题原归档不是普通文件');
    const archived = inspectFiles(readZip(readFileSync(archive)), directory);
    if (inspected.packageDigest !== digest || archived.packageDigest !== digest)
      fail('THEME_FILES_CHANGED', '主题包或原归档与冻结摘要不一致');
    return inspected;
  } catch (error) {
    if (error instanceof ThemeError) throw error;
    fail('THEME_PACKAGE_MISSING', '主题包或原归档缺失，请从备份恢复');
  }
}
export function ensureBuiltinThemes(root: string): ThemePackage[] {
  return ['paper', 'column', 'dream'].map((name) => {
    const source = join(hostRoot, 'themes', name),
      files = inventoryFiles(source, true);
    inspectFiles(files, source);
    files.set(
      generatedManifest,
      Buffer.from(JSON.stringify({ schemaVersion: 1, files: fileList(files) })),
    );
    return storeFiles(files, writeZip(files), themeRoot(root));
  });
}

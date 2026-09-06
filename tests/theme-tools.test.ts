import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  mkdtemp,
  mkdir,
  writeFile,
  readFile,
  rm,
  symlink,
  chmod,
  readdir,
} from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { zipSync } from 'fflate';
import {
  inspectThemeDirectory,
  packTheme,
  installThemeArchive,
  readThemePackage,
  themeArchivePath,
  validateThemeOptions,
  ThemeError,
} from '../packages/theme-tools/src/index.ts';
import {
  readZip,
  writeZip,
  ARTIFACT_LIMITS,
} from '../packages/theme-tools/src/zip.ts';
import { containerArguments } from '../tools/theme-runner.ts';
import { buildRelease } from '../packages/publisher/src/build.ts';

async function fixture() {
  const root = await mkdtemp(join(tmpdir(), 'sedge-theme-tools-')),
    source = join(root, 'theme'),
    store = join(root, 'store');
  await mkdir(join(source, 'src'), { recursive: true });
  await writeFile(
    join(source, 'theme.json'),
    JSON.stringify({
      schemaVersion: 1,
      id: 'example.testing',
      name: '测试主题',
      version: '1.0.0',
      themeApi: '^1.0.0',
      runtimeProfile: 'astro-static-v1',
      entry: './src/theme.ts',
      settings: './settings.schema.json',
      settingsSchemaVersion: 1,
      license: 'MIT',
    }),
  );
  await writeFile(
    join(source, 'settings.schema.json'),
    JSON.stringify({
      type: 'object',
      additionalProperties: false,
      properties: {
        accent: {
          type: 'string',
          title: '颜色',
          default: '#123456',
          'x-ui': 'color',
          pattern: '^#[0-9a-fA-F]{6}$',
        },
        width: {
          type: 'number',
          title: '宽度',
          default: 700,
          minimum: 500,
          maximum: 900,
        },
      },
    }),
  );
  await writeFile(join(source, 'LICENSE'), 'MIT License');
  await writeFile(
    join(source, 'src/theme.ts'),
    `throw new Error('inspection must not execute this');\nexport { default as Layout, default as Home, default as Article, default as Page, default as Listing, default as Archive, default as Taxonomy, default as Search, default as Guestbook, default as NotFound } from './Template.astro';`,
  );
  await writeFile(join(source, 'src/Template.astro'), '<slot />');
  return {
    root,
    source,
    store,
    close: () => rm(root, { recursive: true, force: true }),
  };
}
function hasCode(code: string) {
  return (error: unknown) => error instanceof ThemeError && error.code === code;
}
function replaceNames(
  input: Uint8Array,
  original: string,
  replacement: string,
) {
  assert.equal(Buffer.byteLength(original), Buffer.byteLength(replacement));
  const bytes = Buffer.from(input),
    before = Buffer.from(original),
    after = Buffer.from(replacement);
  let cursor = 0;
  while ((cursor = bytes.indexOf(before, cursor)) >= 0) {
    after.copy(bytes, cursor);
    cursor += before.length;
  }
  return bytes;
}
test('目录检查不执行主题，pack/install/read摘要一致且原件必须存在', async () => {
  const f = await fixture();
  try {
    const checked = inspectThemeDirectory(f.source),
      archive = await packTheme(f.source),
      installed = await installThemeArchive(archive, f.store);
    assert.equal(checked.packageDigest, installed.packageDigest);
    assert.equal(installed.directory, join(f.store, installed.packageDigest));
    assert.equal(
      readThemePackage(installed.packageDigest, f.store).manifest.id,
      'example.testing',
    );
    assert.deepEqual(
      await readFile(themeArchivePath(installed.packageDigest, f.store)),
      Buffer.from(archive),
    );
    assert.equal(
      (await installThemeArchive(archive, f.store)).packageDigest,
      installed.packageDigest,
    );
    await rm(themeArchivePath(installed.packageDigest, f.store));
    assert.throws(
      () => readThemePackage(installed.packageDigest, f.store),
      hasCode('THEME_PACKAGE_MISSING'),
    );
  } finally {
    await f.close();
  }
});
test('不可变目录被篡改或添加文件后不能当作冻结包读取', async () => {
  const f = await fixture();
  try {
    const installed = await installThemeArchive(
        await packTheme(f.source),
        f.store,
      ),
      path = join(installed.directory, 'src/Template.astro');
    await chmod(path, 0o600);
    await writeFile(path, '<p>changed</p>');
    assert.throws(
      () => readThemePackage(installed.packageDigest, f.store),
      hasCode('THEME_FILES_CHANGED'),
    );
  } finally {
    await f.close();
  }
});
test('开发依赖、样例与配置草稿不进入分发包', async () => {
  const f = await fixture();
  try {
    await mkdir(join(f.source, '.sedge-toolchain'));
    await writeFile(
      join(f.source, '.sedge-toolchain', 'private.txt'),
      'private',
    );
    await writeFile(
      join(f.source, 'theme-content.json'),
      '{"draft":"private"}',
    );
    await writeFile(
      join(f.source, 'package.json'),
      '{"scripts":{"postinstall":"echo wrong"}}',
    );
    const files = readZip(await packTheme(f.source));
    assert.equal(
      [...files.keys()].some((p) =>
        /sedge-toolchain|theme-content|package.json/.test(p),
      ),
      false,
    );
    files.set('package.json', Buffer.from('{}'));
    await assert.rejects(
      () => installThemeArchive(writeZip(files), f.store),
      hasCode('THEME_FILE_TYPE'),
    );
  } finally {
    await f.close();
  }
});
test('安装拒绝穿越、绝对路径、重复项与隐式目录大小写冲突，未向外写文件', async () => {
  const f = await fixture();
  try {
    const base = zipSync(
      { 'src/a.ts': Buffer.from('x'), 'src/b.ts': Buffer.from('y') },
      { level: 0 },
    );
    for (const changed of [
      replaceNames(base, 'src/a.ts', '../a.txt'),
      replaceNames(base, 'src/a.ts', '/abs.txt'),
    ])
      await assert.rejects(
        () => installThemeArchive(changed, f.store),
        hasCode('THEME_ARCHIVE_PATH'),
      );
    await assert.rejects(
      () =>
        installThemeArchive(
          replaceNames(base, 'src/b.ts', 'src/a.ts'),
          f.store,
        ),
      hasCode('THEME_ARCHIVE_DUPLICATE'),
    );
    await assert.rejects(
      () =>
        installThemeArchive(
          zipSync({
            'src/Foo/a.ts': Buffer.from('x'),
            'src/foo/b.ts': Buffer.from('y'),
          }),
          f.store,
        ),
      hasCode('THEME_ARCHIVE_DUPLICATE'),
    );
    assert.deepEqual(await readdir(f.root), ['theme']);
  } finally {
    await f.close();
  }
});
test('安装拒绝符号链接元数据、目录链接及声明尺寸伪造的解压炸弹', async () => {
  const f = await fixture();
  try {
    await symlink('/etc/hosts', join(f.source, 'src/escape.ts'));
    await assert.rejects(
      () => packTheme(f.source),
      hasCode('THEME_ARCHIVE_LINK'),
    );
    await rm(join(f.source, 'src/escape.ts'));
    const archive = Buffer.from(
      zipSync({ 'src/a.ts': Buffer.from('hello') }, { level: 0 }),
    );
    const central = archive.indexOf(Buffer.from([0x50, 0x4b, 0x01, 0x02]));
    archive.writeUInt32LE((0xa1ff << 16) >>> 0, central + 38);
    await assert.rejects(
      () => installThemeArchive(archive, f.store),
      hasCode('THEME_ARCHIVE_LINK'),
    );
    const bomb = Buffer.from(
      zipSync({ 'src/b.ts': Buffer.alloc(1000000, 65) }, { level: 9 }),
    );
    await assert.rejects(
      () => installThemeArchive(bomb, f.store),
      hasCode('THEME_ARCHIVE_SIZE'),
    );
    const c = bomb.indexOf(Buffer.from([0x50, 0x4b, 0x01, 0x02]));
    bomb.writeUInt32LE(1, c + 24);
    bomb.writeUInt32LE(1, 22);
    await assert.rejects(
      () => installThemeArchive(bomb, f.store),
      hasCode('THEME_ARCHIVE_CORRUPT'),
    );
  } finally {
    await f.close();
  }
});
test('主题API、静态模板接口和截图类型在不执行代码时校验', async () => {
  const f = await fixture();
  try {
    const manifest = JSON.parse(
      await readFile(join(f.source, 'theme.json'), 'utf8'),
    );
    await writeFile(
      join(f.source, 'theme.json'),
      JSON.stringify({ ...manifest, themeApi: '^2.0.0' }),
    );
    assert.throws(
      () => inspectThemeDirectory(f.source),
      hasCode('THEME_API_UNSUPPORTED'),
    );
    await writeFile(
      join(f.source, 'theme.json'),
      JSON.stringify({ ...manifest, screenshot: './public/evil.svg' }),
    );
    await mkdir(join(f.source, 'public'));
    await writeFile(
      join(f.source, 'public/evil.svg'),
      '<svg onload="alert(1)"/>',
    );
    assert.throws(
      () => inspectThemeDirectory(f.source),
      hasCode('THEME_SCREENSHOT_INVALID'),
    );
    await writeFile(join(f.source, 'theme.json'), JSON.stringify(manifest));
    await writeFile(join(f.source, 'src/theme.ts'), 'export const Home = {};');
    assert.throws(
      () => inspectThemeDirectory(f.source),
      hasCode('THEME_TEMPLATES_MISSING'),
    );
  } finally {
    await f.close();
  }
});
test('配置应用默认值，拒绝额外字段、非安全媒体URL与回溯正则', async () => {
  const f = await fixture();
  try {
    const schema = inspectThemeDirectory(f.source).settingsSchema;
    assert.deepEqual(validateThemeOptions(schema, {}), {
      accent: '#123456',
      width: 700,
    });
    assert.throws(
      () => validateThemeOptions(schema, { extra: true }),
      hasCode('THEME_OPTIONS_INVALID'),
    );
    assert.throws(
      () => validateThemeOptions(schema, { width: 1000 }),
      hasCode('THEME_OPTIONS_INVALID'),
    );
    assert.throws(
      () => validateThemeOptions(schema, { accent: 'javascript:bad' }),
      hasCode('THEME_OPTIONS_INVALID'),
    );
    const media = {
      type: 'object' as const,
      additionalProperties: false as const,
      properties: {
        cover: {
          type: 'string' as const,
          title: '图片',
          default: '',
          'x-ui': 'media' as const,
        },
      },
    };
    assert.throws(
      () => validateThemeOptions(media, { cover: 'javascript:alert(1)' }),
      hasCode('THEME_OPTIONS_INVALID'),
    );
    const dangerous = structuredClone(schema);
    dangerous.properties.accent.pattern = '^a{0,2000}a{0,2000}a{0,2000}b$';
    assert.throws(
      () => validateThemeOptions(dangerous, {}),
      hasCode('THEME_SCHEMA_INVALID'),
    );
  } finally {
    await f.close();
  }
});
test('产物归档支持中文路径，容器参数禁止网络与宿主挂载', () => {
  const source = new Map([['中文/index.html', Buffer.from('<html></html>')]]);
  assert.deepEqual(readZip(writeZip(source, true), ARTIFACT_LIMITS), source);
  const args = containerArguments(
    `sha256:${'a'.repeat(64)}`,
    'sedge-theme-abcdef',
  );
  assert.equal(args[args.indexOf('--network') + 1], 'none');
  assert.equal(args[args.indexOf('--user') + 1], '1000:1000');
  assert.ok(args.includes('--read-only'));
  assert.ok(args.includes('--pids-limit'));
  assert.ok(args.includes('--memory'));
  assert.equal(
    args.some((arg) =>
      ['--mount', '-v', '--volume', '--privileged'].includes(arg),
    ),
    false,
  );
});
test('缺少旧产物时不得用当前主题伪装legacy重建', async () => {
  const f = await fixture();
  try {
    const bundle = JSON.parse(
      await readFile(
        new URL('./fixtures/content/bundle.json', import.meta.url),
        'utf8',
      ),
    );
    bundle.schemaVersion = 1;
    delete bundle.theme;
    await assert.rejects(
      () => buildRelease(bundle, join(f.root, 'legacy')),
      (error: any) => error.code === 'LEGACY_RUNTIME_REQUIRED',
    );
  } finally {
    await f.close();
  }
});

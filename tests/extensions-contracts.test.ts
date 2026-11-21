import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ContentInputSchema,
  SiteSettingsSchema,
  ThemeSnapshotSchema,
  boundedThemeOptions,
  validatePublicPaths,
  collectionDefinitions,
  PublishedExtensionsSchema,
  categoryEntries,
  type PublishedExtensions,
  type ThemeSetting,
  type ThemeSettingsSchema,
} from '../packages/contracts/src/index.ts';
import {
  inspectSettingsSchema,
  validateThemeOptions,
  migrateThemeOptions,
} from '../packages/theme-tools/src/settings.ts';

test('枚举显示名称与内部值分离且逐项校验', () => {
  const raw = {
    type: 'object',
    additionalProperties: false,
    properties: {
      section: {
        type: 'string',
        title: '栏目',
        default: 'recent',
        enum: ['recent', 'stats'],
        'x-enumLabels': ['最近文章', '站点统计'],
      },
    },
  };
  const parsed = inspectSettingsSchema(raw);
  assert.equal(
    validateThemeOptions(parsed, { section: 'stats' }).section,
    'stats',
  );
  assert.throws(() =>
    inspectSettingsSchema({
      ...raw,
      properties: {
        section: { ...raw.properties.section, 'x-enumLabels': ['最近文章'] },
      },
    }),
  );
});

test('配置升级只继承兼容值且产生可审阅的重置清单', () => {
  const result = migrateThemeOptions(schema, {
    show: true,
    removed: '旧项',
    slides: [
      { title: '保留', image: '/ok.png', unused: true },
      { title: '过长'.repeat(30), image: '/two.png' },
    ],
  });
  assert.equal((result.options.slides as any[])[0].title, '保留');
  assert.equal((result.options.slides as any[])[1].title, '');
  assert.deepEqual(result.resetFields, ['slides[1].title']);
  assert.deepEqual(result.removedFields, ['removed', 'slides[0].unused']);
});

test('插件发布快照拒绝私有配置与停用功能数据', () => {
  const snapshot = {
    schemaVersion: 1,
    plugins: [],
    capabilities: [],
    feeds: [],
    music: [],
  };
  assert.equal(PublishedExtensionsSchema.safeParse(snapshot).success, true);
  assert.equal(
    PublishedExtensionsSchema.safeParse({ ...snapshot, apiKey: 'secret' })
      .success,
    false,
  );
  assert.equal(
    PublishedExtensionsSchema.safeParse({
      ...snapshot,
      music: [{ title: '音乐', url: 'https://example.com/a.mp3' }],
    }).success,
    false,
  );
  assert.equal(
    PublishedExtensionsSchema.safeParse({
      ...snapshot,
      collections: { feeds: { title: '动态', pageSize: 5 } },
    }).success,
    false,
  );
});

const schema: ThemeSettingsSchema = {
  type: 'object',
  additionalProperties: false,
  properties: {
    show: { type: 'boolean', title: '显示', default: true },
    slides: {
      type: 'array',
      title: '轮播',
      default: [],
      maxItems: 3,
      'x-visibleWhen': { field: 'show', equals: true },
      items: {
        type: 'object',
        title: '图片',
        default: {},
        additionalProperties: false,
        properties: {
          title: { type: 'string', title: '标题', default: '', maxLength: 30 },
          image: {
            type: 'string',
            title: '图片',
            default: '',
            'x-ui': 'media',
          },
        },
      },
    },
  },
};
test('递归配置保留顺序、补默认值、隔离返回对象并拒绝越界与原型字段', () => {
  assert.equal(inspectSettingsSchema(schema), schema);
  const input = {
    slides: [
      { title: '春天', image: '/spring.webp' },
      { image: '/summer.webp' },
    ],
  };
  const clean = validateThemeOptions(schema, input);
  assert.deepEqual(clean, {
    show: true,
    slides: [
      { title: '春天', image: '/spring.webp' },
      { title: '', image: '/summer.webp' },
    ],
  });
  input.slides[0].title = '修改';
  assert.equal((clean.slides as any[])[0].title, '春天');
  for (const value of [
    { slides: [{ image: 'javascript:alert(1)' }] },
    { slides: [{ extra: true }] },
    { slides: [{}, {}, {}, {}] },
    { slides: [null] },
    JSON.parse('{"__proto__":{}}'),
  ])
    assert.throws(() => validateThemeOptions(schema, value));
  assert.throws(() =>
    inspectSettingsSchema({
      ...schema,
      properties: {
        ...schema.properties,
        slides: {
          ...schema.properties.slides,
          'x-visibleWhen': { field: 'missing', equals: true },
        },
      },
    }),
  );
});
test('递归schema和快照在解析前限制深度与大小，旧标量配置仍可用', () => {
  let field: ThemeSetting = { type: 'string', title: '值', default: '' };
  for (let i = 0; i < 7; i++)
    field = { type: 'array', title: '列表', default: [], items: field };
  assert.throws(() =>
    inspectSettingsSchema({
      type: 'object',
      additionalProperties: false,
      properties: { nested: field },
    }),
  );
  const cyclic: any = {};
  cyclic.child = cyclic;
  assert.equal(boundedThemeOptions(cyclic), false);
  assert.equal(boundedThemeOptions({ x: 'a'.repeat(2001) }), false);
  const values = Object.fromEntries(
    Array.from({ length: 100 }, (_, i) => ['x' + i, 'a'.repeat(2000)]),
  );
  assert.equal(boundedThemeOptions(values), false);
  const snapshot = {
    id: 'sedge.paper',
    version: '1.0.0',
    packageDigest: 'a'.repeat(64),
    themeApiVersion: '1.0.0',
    settingsSchemaVersion: 1,
    configRevision: 1,
    options: { width: 700, show: true },
    runtimeDigest: 'b'.repeat(64),
  };
  assert.equal(ThemeSnapshotSchema.safeParse(snapshot).success, true);
  assert.equal(
    ThemeSnapshotSchema.safeParse({ ...snapshot, options: cyclic }).success,
    false,
  );
});
test('菜单、分类与内容扩展拒绝不可用结构，旧站配置保持兼容', () => {
  assert.equal(SiteSettingsSchema.safeParse({}).success, true);
  // 管理后台地址是可选项：缺省为空，填了就必须是不带查询参数的 HTTP(S) 地址。
  assert.equal(SiteSettingsSchema.parse({}).adminUrl, '');
  assert.equal(
    SiteSettingsSchema.parse({ adminUrl: 'https://admin.example.com' })
      .adminUrl,
    'https://admin.example.com',
  );
  for (const bad of [
    'javascript:alert(1)',
    'https://admin.example.com/?token=1',
    'https://admin.example.com/#/login',
    'https://user:pass@admin.example.com',
  ]) {
    assert.equal(
      SiteSettingsSchema.safeParse({ adminUrl: bad }).success,
      false,
      `应拒绝 ${bad}`,
    );
  }
  let menu: any = { label: '菜单', href: '/' };
  for (let i = 0; i < 4; i++)
    menu = { label: '父级', href: '/', children: [menu] };
  assert.equal(
    SiteSettingsSchema.safeParse({ navigation: [menu] }).success,
    false,
  );
  assert.equal(
    SiteSettingsSchema.safeParse({
      categoryDefinitions: [
        { name: 'a', parent: 'b' },
        { name: 'b', parent: 'a' },
      ],
    }).success,
    false,
  );
  assert.equal(
    SiteSettingsSchema.safeParse({
      categoryDefinitions: [{ name: 'a', parent: 'none' }],
    }).success,
    false,
  );
  assert.equal(
    ContentInputSchema.safeParse({
      title: '朋友',
      path: '/friend',
      body: '',
      kind: 'link',
    }).success,
    false,
  );
  assert.equal(
    ContentInputSchema.safeParse({
      title: '朋友',
      path: '/friend',
      body: '',
      kind: 'link',
      features: { link: { url: 'https://example.com' } },
    }).success,
    true,
  );
});
test('集合容器、独立分页和普通内容统一检测公开路径冲突', () => {
  const ext: PublishedExtensions = {
    schemaVersion: 1,
    plugins: [{ id: 'moments', version: '1.0.0', revision: 1 }],
    capabilities: [],
    feeds: [],
    music: [],
    collections: { moments: { title: '日常', pageSize: 5 } },
  };
  const moments = Array.from({ length: 6 }, (_, i) =>
    ContentInputSchema.parse({
      title: '瞬间',
      path: '/moment/' + i,
      body: '',
      kind: 'moment',
    }),
  );
  assert.equal(collectionDefinitions(moments, ext, 10)[0].pageSize, 5);
  assert.doesNotThrow(() => validatePublicPaths(moments, [], 10, ext));
  const ordinary = ContentInputSchema.parse({
    title: '页面',
    path: '/moments',
    body: '',
    kind: 'page',
  });
  assert.throws(() => validatePublicPaths([...moments, ordinary], [], 10, ext));
  const container = ContentInputSchema.parse({
    ...ordinary,
    features: { template: 'moments' },
  });
  assert.doesNotThrow(() =>
    validatePublicPaths([...moments, container], [], 10, ext),
  );
  assert.throws(() =>
    validatePublicPaths(
      [...moments, { ...ordinary, path: '/moments/page/2' }],
      [],
      10,
      ext,
    ),
  );
  assert.doesNotThrow(() =>
    validatePublicPaths([{ ...ordinary, path: '/out' }], [], 10),
  );
  assert.throws(() =>
    validatePublicPaths([{ ...ordinary, path: '/out' }], [], 10, undefined, {
      safeLinks: true,
    }),
  );
});

test('父分类包含后代文章并为无直接文章的分类保留路径', () => {
  const content = ContentInputSchema.parse({
    title: '记录',
    body: '',
    path: '/post',
    categories: ['JavaScript'],
  });
  const definitions = [
    { name: '技术' },
    { name: 'JavaScript', parent: '技术' },
    { name: '生活' },
  ];
  const categories = categoryEntries([content], definitions);
  assert.deepEqual(categories.find((c) => c.name === '技术')?.contentPaths, [
    '/post',
  ]);
  assert.equal(categories.find((c) => c.name === '生活')?.count, 0);
  assert.throws(() =>
    validatePublicPaths(
      [content, { ...content, path: '/categories/技术' }],
      [],
      10,
      undefined,
      undefined,
      definitions,
    ),
  );
});

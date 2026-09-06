import test from 'node:test';
import assert from 'node:assert/strict';
import {
  themeDefault,
  themeOptionErrors,
  themeFieldVisible,
  initialThemeOptions,
  hiddenThemeErrors,
} from '../src/theme-form.ts';
import {
  inspectSettingsSchema,
  validateThemeOptions,
  migrateThemeOptions,
} from '../../../packages/theme-tools/src/settings.ts';
import type {
  InstalledTheme,
  ThemeOptions,
  ThemeSettingsSchema,
} from '../../../packages/contracts/src/themes.ts';
function schema(): ThemeSettingsSchema {
  return inspectSettingsSchema({
    type: 'object',
    additionalProperties: false,
    properties: {
      enabled: { type: 'boolean', title: '显示轮播', default: true },
      slides: {
        type: 'array',
        title: '轮播',
        default: [],
        maxItems: 3,
        'x-visibleWhen': { field: 'enabled', equals: true },
        items: {
          type: 'object',
          title: '幻灯片',
          default: {},
          additionalProperties: false,
          properties: {
            title: {
              type: 'string',
              title: '标题',
              default: '',
              maxLength: 80,
            },
            image: {
              type: 'string',
              title: '图片',
              default: '/images/default.webp',
              'x-ui': 'media',
            },
            width: {
              type: 'number',
              title: '宽度',
              default: 600,
              minimum: 400,
              maximum: 900,
            },
          },
        },
      },
      profile: {
        type: 'object',
        title: '作者栏',
        default: {},
        additionalProperties: false,
        properties: {
          name: { type: 'string', title: '姓名', default: '', maxLength: 80 },
          social: {
            type: 'array',
            title: '社交链接',
            default: [],
            maxItems: 2,
            items: {
              type: 'string',
              title: '地址',
              default: '',
              'x-ui': 'media',
            },
          },
        },
      },
    },
  });
}
test('递归默认值补全对象且每个新增列表项互不影响', () => {
  const definition = schema();
  const first = themeDefault(definition.properties.slides.items!),
    second = themeDefault(definition.properties.slides.items!);
  assert.deepEqual(first, {
    title: '',
    image: '/images/default.webp',
    width: 600,
  });
  (first as Record<string, unknown>).title = '第一张';
  assert.equal((second as Record<string, unknown>).title, '');
  const theme = {
    settingsSchema: definition,
    config: { options: validateThemeOptions(definition, {}), revision: 0 },
  } as InstalledTheme;
  const local = initialThemeOptions(theme);
  (local.profile as ThemeOptions).name = '修改';
  assert.equal((theme.config.options.profile as ThemeOptions).name, '');
});
test('嵌套字段、数组边界和本地媒体地址与后端校验一致', () => {
  const definition = schema(),
    valid = validateThemeOptions(definition, {
      slides: [{ title: '幻灯片', image: '/照片/封面.webp', width: 600 }],
    });
  const cases: ThemeOptions[] = [
    valid,
    {
      ...valid,
      slides: [
        { title: '', image: 'https://example.com/cover.webp', width: 600 },
      ],
    },
    {
      ...valid,
      slides: [{ title: '', image: '//example.com/cover.webp', width: 600 }],
    },
    { ...valid, slides: [{ title: '', image: '/bad\\host', width: 600 }] },
    { ...valid, slides: [{ title: '', image: '/cover.webp', width: 901 }] },
    {
      ...valid,
      slides: Array(4).fill({ title: '', image: '/cover.webp', width: 600 }),
    },
    {
      ...valid,
      profile: { name: '', social: ['/one.webp', '/two.webp', '/three.webp'] },
    },
    { ...valid, profile: { name: '', social: [], unknown: 'value' } },
  ];
  for (const options of cases) {
    let accepted = true;
    try {
      validateThemeOptions(definition, options);
    } catch {
      accepted = false;
    }
    assert.equal(
      Object.keys(themeOptionErrors(definition, options)).length === 0,
      accepted,
      JSON.stringify(options),
    );
  }
  assert.match(
    themeOptionErrors(definition, {
      ...valid,
      slides: [{ title: '', image: '/cover.webp', width: 901 }],
    })['slides.0.width'],
    /不能大于/,
  );
});
test('条件只改变显示，不丢弃隐藏字段和其中的本地编辑', () => {
  const definition = schema(),
    options = validateThemeOptions(definition, {
      enabled: false,
      slides: [{ title: '保留草稿', image: '/cover.webp', width: 600 }],
    });
  const before = JSON.stringify(options);
  assert.equal(themeFieldVisible(definition.properties.slides, options), false);
  assert.equal(JSON.stringify(options), before);
  (options.slides as ThemeOptions[])[0].image = 'javascript:bad';
  assert.equal(
    hiddenThemeErrors(
      definition,
      options,
      themeOptionErrors(definition, options),
    )[0].label,
    '轮播',
  );
  options.enabled = true;
  assert.equal(themeFieldVisible(definition.properties.slides, options), true);
});
test('旧配置迁移结果可本地编辑，不改来源并报告嵌套重置与移除', () => {
  const definition = schema(),
    previous = {
      enabled: true,
      slides: [
        {
          title: '保留标题',
          image: 'javascript:bad',
          width: 600,
          old: 'removed',
        },
      ],
      profile: { name: '旧作者', social: [] },
    };
  const before = JSON.stringify(previous),
    result = migrateThemeOptions(definition, previous);
  assert.equal(JSON.stringify(previous), before);
  assert.ok(result.resetFields.includes('slides[0].image'));
  assert.ok(result.removedFields.includes('slides[0].old'));
  assert.equal((result.options.slides as ThemeOptions[])[0].title, '保留标题');
  assert.deepEqual(themeOptionErrors(definition, result.options), {});
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import {
  inspectSettingsSchema,
  migrateThemeOptions,
  validateThemeOptions,
} from '../packages/theme-tools/src/settings.ts';
import {
  initialThemeOptions,
  themeDefault,
  themeFieldMatches,
  themeConfigurationLabel,
  themeOptionErrors,
} from '../apps/admin/src/theme-form.ts';
import type {
  InstalledTheme,
  ThemeOptions,
} from '../packages/contracts/src/themes.ts';

const schema = inspectSettingsSchema({
  type: 'object',
  additionalProperties: false,
  properties: {
    accent: {
      type: 'string',
      title: '强调色',
      default: '#236957',
      'x-ui': 'color',
      'x-group': '基础外观',
    },
    showBanner: {
      type: 'boolean',
      title: '显示首页横幅',
      default: true,
      'x-group': '首页横幅',
    },
    banners: {
      type: 'array',
      title: '横幅图片',
      default: [],
      'x-group': '首页横幅',
      'x-visibleWhen': { field: 'showBanner', equals: true },
      items: {
        type: 'object',
        title: '图片',
        default: {},
        additionalProperties: false,
        properties: {
          title: { type: 'string', title: '标题', default: '', maxLength: 30 },
          image: {
            type: 'string',
            title: '图片地址',
            default: '',
            'x-ui': 'media',
          },
          mobile: {
            type: 'string',
            title: '手机图片',
            default: '',
            'x-ui': 'media',
          },
        },
      },
    },
    background: {
      type: 'object',
      title: '页面背景',
      default: {},
      'x-group': '基础外观',
      additionalProperties: false,
      properties: {
        light: {
          type: 'string',
          title: '亮色背景',
          default: '#ffffff',
          'x-ui': 'color',
        },
        dark: {
          type: 'string',
          title: '暗色背景',
          default: '#111111',
          'x-ui': 'color',
        },
        image: {
          type: 'string',
          title: '背景图片',
          default: '',
          'x-ui': 'media',
        },
        positioning: {
          type: 'object',
          title: '图片位置',
          default: { vertical: 'top' },
          additionalProperties: false,
          properties: {
            vertical: {
              type: 'string',
              title: '垂直位置',
              default: 'center',
              enum: ['top', 'center'],
              'x-enumLabels': ['靠上', '居中'],
            },
            fixed: { type: 'boolean', title: '固定背景', default: false },
          },
        },
      },
    },
  },
});

test('Dream 旧版嵌套配置升级逐项继承、补齐新项且不修改来源', () => {
  const previous: ThemeOptions = {
    accent: '#06b6d4',
    showBanner: false,
    banners: [
      { title: '第一张', image: '/first.webp' },
      { title: '第二张', image: '/second.webp', obsolete: '旧项' },
    ],
    background: {
      light: '#f0f0f0',
      dark: 'invalid',
      image: '/wallpaper.webp',
      positioning: { vertical: 'top' },
    },
    unused: true,
  };
  const original = structuredClone(previous),
    migrated = migrateThemeOptions(schema, previous);
  assert.deepEqual(previous, original);
  assert.deepEqual(migrated.options.banners, [
    { title: '第一张', image: '/first.webp', mobile: '' },
    { title: '第二张', image: '/second.webp', mobile: '' },
  ]);
  assert.deepEqual(migrated.options.background, {
    light: '#f0f0f0',
    dark: '#111111',
    image: '/wallpaper.webp',
    positioning: { vertical: 'top', fixed: false },
  });
  assert.equal(migrated.options.showBanner, false);
  assert.deepEqual(migrated.resetFields, ['background.dark']);
  assert.deepEqual(migrated.removedFields, ['unused', 'banners[1].obsolete']);
  (migrated.options.banners as ThemeOptions[])[0].title = '新草稿';
  assert.deepEqual(previous, original);
});

test('读取部分旧配置和新增列表项时递归补全默认值，保留输入供校验', () => {
  const options: ThemeOptions = {
    background: { positioning: { vertical: 'top' } },
    banners: [{ title: '保留', image: '/photo.webp' }],
  };
  const theme = {
    settingsSchema: schema,
    config: { options },
  } as InstalledTheme;
  const draft = initialThemeOptions(theme);
  assert.equal((draft.background as ThemeOptions).light, '#ffffff');
  assert.deepEqual((draft.background as ThemeOptions).positioning, {
    vertical: 'top',
    fixed: false,
  });
  assert.equal((draft.banners as ThemeOptions[])[0].mobile, '');
  assert.equal(Object.keys(themeOptionErrors(schema, draft)).length, 0);
  const first = themeDefault(schema.properties.background),
    second = themeDefault(schema.properties.background);
  ((first as ThemeOptions).positioning as ThemeOptions).vertical = 'center';
  assert.equal(
    ((second as ThemeOptions).positioning as ThemeOptions).vertical,
    'top',
  );
  (draft.banners as ThemeOptions[])[0].title = '修改';
  assert.equal((options.banners as ThemeOptions[])[0].title, '保留');
});

test('配置查找覆盖嵌套标题、说明、显示名称和分组，路径以站长语言展示', () => {
  assert.equal(
    themeFieldMatches('background', schema.properties.background, '背景 靠上'),
    true,
  );
  assert.equal(
    themeFieldMatches('background', schema.properties.background, 'BACKGROUND'),
    true,
  );
  assert.equal(
    themeFieldMatches('banners', schema.properties.banners, '手机图片'),
    true,
  );
  assert.equal(
    themeFieldMatches('banners', schema.properties.banners, '不存在的配置'),
    false,
  );
  assert.equal(
    themeConfigurationLabel(schema, 'banners.1.mobile'),
    '横幅图片 / 第 2 项 / 手机图片',
  );
  assert.equal(
    themeConfigurationLabel(schema, 'banners[1].mobile'),
    '横幅图片 / 第 2 项 / 手机图片',
  );
});

const require = createRequire(import.meta.url);
const { Window } = require('happy-dom');
const window = new Window({ url: 'http://localhost/' });
for (const name of [
  'document',
  'Document',
  'ShadowRoot',
  'navigator',
  'HTMLElement',
  'Element',
  'SVGElement',
  'Node',
  'Event',
  'MouseEvent',
])
  Object.defineProperty(globalThis, name, {
    value: window[name],
    configurable: true,
  });
Object.defineProperty(globalThis, 'window', {
  value: window,
  configurable: true,
});
const vue = await import('vue');
const { parse, compileScript } = require('@vue/compiler-sfc');
const components = new Map<string, any>();
async function component(name: string): Promise<any> {
  if (components.has(name)) return components.get(name);
  const filename = new URL(
    `../apps/admin/src/components/${name}.vue`,
    import.meta.url,
  );
  if (name === 'ThemeFields') await component('ThemeField');
  const { descriptor } = parse(await readFile(filename, 'utf8'), {
    filename: filename.pathname,
  });
  const compiled = compileScript(descriptor, {
    id: `test-${name}`,
    inlineTemplate: true,
  });
  const code = ts.transpileModule(compiled.content, {
    compilerOptions: {
      target: ts.ScriptTarget.ES2023,
      module: ts.ModuleKind.CommonJS,
    },
  }).outputText;
  const exports: any = {};
  runInNewContext(code, {
    exports,
    document: window.document,
    console,
    require: (path: string) =>
      path === 'vue'
        ? vue
        : path.endsWith('.vue')
          ? {
              default: components.get(
                path.replace('./', '').replace('.vue', ''),
              ) || { template: '<div />' },
              __esModule: true,
            }
          : createRequire(filename)(path),
  });
  components.set(name, exports.default);
  return exports.default;
}
async function mount(
  options: ThemeOptions,
  errors: Record<string, string> = {},
) {
  const ThemeFields = await component('ThemeFields');
  const state = vue.reactive({ options, errors, disabled: false });
  const target = document.createElement('div');
  document.body.appendChild(target);
  const exposed = vue.ref<any>();
  const app = vue.createApp({
    render: () =>
      vue.h(ThemeFields, {
        ref: exposed,
        schema,
        modelValue: state.options,
        errors: state.errors,
        disabled: state.disabled,
        'onUpdate:modelValue': (value: ThemeOptions) => {
          state.options = value;
        },
      }),
  });
  app.mount(target);
  return {
    target,
    state,
    exposed,
    close: () => {
      app.unmount();
      target.remove();
    },
  };
}
const input = async (element: HTMLInputElement, value: string) => {
  element.value = value;
  element.dispatchEvent(new window.Event('input', { bubbles: true }));
  await vue.nextTick();
};
const button = (target: HTMLElement, text: string) =>
  [...target.querySelectorAll<HTMLButtonElement>('button')].find(
    (element) => element.textContent?.trim() === text,
  )!;

test('表单切换分组和搜索保留已编辑值及控件，搜索回车不触发保存', async () => {
  const h = await mount(
    validateThemeOptions(schema, {
      banners: [{ title: '原文', image: '/one.webp' }],
    }),
  );
  try {
    const title = h.target.querySelector<HTMLInputElement>(
      '#theme-field-banners-0-title',
    )!;
    await input(title, '未保存标题');
    button(h.target, '基础外观').click();
    await vue.nextTick();
    assert.equal(
      (h.state.options.banners as ThemeOptions[])[0].title,
      '未保存标题',
    );
    const search = h.target.querySelector<HTMLInputElement>(
      'input[type="search"]',
    )!;
    await input(search, '手机图片');
    assert.match(h.target.textContent || '', /找到 1 项配置/);
    assert.ok(
      h.target.querySelector('#theme-field-banners-0-title') === title,
      'same control',
    );
    const enter = new window.KeyboardEvent('keydown', {
      key: 'Enter',
      cancelable: true,
      bubbles: true,
    });
    search.dispatchEvent(enter);
    assert.equal(enter.defaultPrevented, true);
    await input(search, '没有这种配置');
    assert.match(h.target.textContent || '', /没有找到相关配置/);
    button(h.target, '显示全部').click();
    await vue.nextTick();
    assert.equal(title.value, '未保存标题');
    h.state.disabled = true;
    await vue.nextTick();
    await input(title, '禁止修改');
    assert.equal(
      (h.state.options.banners as ThemeOptions[])[0].title,
      '未保存标题',
    );
  } finally {
    h.close();
  }
});

test('错误汇总可聚焦，定位可清除筛选并展开条件隐藏的嵌套字段', async () => {
  const options = validateThemeOptions(schema, {
    showBanner: false,
    banners: [{ title: '已隐藏', image: '/one.webp' }],
  });
  (options.banners as ThemeOptions[])[0].image = 'javascript:bad';
  const h = await mount(options, themeOptionErrors(schema, options));
  try {
    assert.equal(h.target.querySelector('#theme-field-banners-0-image'), null);
    await input(
      h.target.querySelector<HTMLInputElement>('input[type="search"]')!,
      '强调色',
    );
    h.exposed.value.focusErrors();
    assert.ok(
      document.activeElement === h.target.querySelector('[role="alert"]'),
      'summary focus',
    );
    h.target.querySelector<HTMLAnchorElement>('[role="alert"] a')!.click();
    await vue.nextTick();
    await new Promise<void>((resolve) => setImmediate(resolve));
    const field = h.target.querySelector<HTMLInputElement>(
      '#theme-field-banners-0-image',
    )!;
    assert.ok(field);
    assert.ok(document.activeElement === field, 'error field focus');
    assert.equal(field.getAttribute('aria-invalid'), 'true');
    assert.equal(
      field.getAttribute('aria-describedby'),
      'theme-field-banners-0-image-error',
    );
    assert.equal(h.state.options.showBanner, false);
    await input(field, '/corrected.webp');
    assert.equal(
      Object.keys(themeOptionErrors(schema, h.state.options)).length,
      0,
    );
  } finally {
    h.close();
  }
});

test('主题素材选择使用独立对话框，已选视频地址写回配置并恢复按钮焦点', async () => {
  components.set(
    'AssetLibrary',
    vue.defineComponent({
      emits: ['select'],
      setup(_, { emit }) {
        return () =>
          vue.h(
            'button',
            {
              type: 'button',
              onClick: () =>
                emit('select', { url: '/media/banner.mp4', kind: 'video' }),
            },
            '选取测试视频',
          );
      },
    }),
  );
  const h = await mount(
    validateThemeOptions(schema, { banners: [{ title: '首页', image: '' }] }),
  );
  try {
    const trigger = button(
      h.target.querySelector<HTMLElement>(
        '[data-theme-path="banners.0.image"]',
      )!,
      '从素材库选择',
    );
    trigger.click();
    await vue.nextTick();
    await new Promise<void>((resolve) => setImmediate(resolve));
    await vue.nextTick();
    await new Promise<void>((resolve) => setImmediate(resolve));
    const dialog = document.querySelector<HTMLDialogElement>(
      '.theme-asset-dialog',
    )!;
    assert.ok(dialog);
    assert.ok(dialog.open);
    assert.equal(dialog.closest('form'), null);
    button(dialog, '选取测试视频').click();
    await vue.nextTick();
    assert.equal(
      (h.state.options.banners as ThemeOptions[])[0].image,
      '/media/banner.mp4',
    );
    assert.equal(document.querySelector('.theme-asset-dialog'), null);
    assert.ok(document.activeElement === trigger);
  } finally {
    h.close();
  }
});

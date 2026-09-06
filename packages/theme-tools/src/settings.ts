import type {
  ThemeSetting,
  ThemeSettingsSchema,
  ThemeOptions,
  ThemeOption,
} from '../../contracts/src/themes.ts';
import { fail } from './errors.ts';
const forbidden = new Set(['__proto__', 'prototype', 'constructor']);
function object(value: unknown): value is Record<string, unknown> {
  return (
    !!value &&
    typeof value === 'object' &&
    !Array.isArray(value) &&
    [Object.prototype, null].includes(Object.getPrototypeOf(value))
  );
}
function valueFor(
  key: string,
  field: ThemeSetting,
  value: unknown,
  depth = 0,
): ThemeOption {
  const bad = () =>
    fail(
      'THEME_OPTIONS_INVALID',
      `配置项“${field.title || key}”不符合允许的格式或范围`,
    );
  if (depth > 5) bad();
  if (field.type === 'array') {
    if (
      !Array.isArray(value) ||
      value.length < (field.minItems ?? 0) ||
      value.length > (field.maxItems ?? 100) ||
      !field.items
    )
      bad();
    return (value as unknown[]).map((item, i) =>
      valueFor(`${key}[${i}]`, field.items!, item, depth + 1),
    );
  }
  if (field.type === 'object') {
    if (
      !object(value) ||
      !field.properties ||
      Object.keys(value).some(
        (k) => forbidden.has(k) || !Object.hasOwn(field.properties!, k),
      )
    )
      bad();
    return Object.fromEntries(
      Object.entries(field.properties!).map(([k, f]) => [
        k,
        valueFor(
          `${key}.${k}`,
          f,
          Object.hasOwn(value as object, k)
            ? (value as Record<string, unknown>)[k]
            : f.default,
          depth + 1,
        ),
      ]),
    );
  }
  if (typeof value !== field.type) bad();
  if (
    typeof value === 'number' &&
    (!Number.isFinite(value) ||
      value < (field.minimum ?? -1e9) ||
      value > (field.maximum ?? 1e9))
  )
    bad();
  if (typeof value === 'string') {
    if (
      value.length < (field.minLength ?? 0) ||
      value.length > (field.maxLength ?? 2000)
    )
      bad();
    if (field.pattern && !new RegExp(field.pattern, 'u').test(value)) bad();
    if (field['x-ui'] === 'color' && !/^#[a-fA-F0-9]{6}$/.test(value)) bad();
    if (field['x-ui'] === 'media' && value) {
      if (
        value.startsWith('/') &&
        !value.startsWith('//') &&
        !/[\\\r\n]/.test(value)
      ) {
        /* local public resource */
      } else {
        try {
          const url = new URL(value);
          if (
            !['http:', 'https:'].includes(url.protocol) ||
            url.username ||
            url.password
          )
            bad();
        } catch {
          bad();
        }
      }
    }
  }
  if (field.enum && !field.enum.includes(value as any)) bad();
  return value as string | boolean | number;
}
export function inspectSettingsSchema(value: unknown): ThemeSettingsSchema {
  const budget = { count: 0 };
  inspectObject(value, 0, budget);
  return value as ThemeSettingsSchema;
}
function inspectObject(
  value: unknown,
  depth: number,
  budget: { count: number },
): void {
  if (depth > 5) fail('THEME_SCHEMA_INVALID', '配置嵌套不能超过五层');
  if (
    !object(value) ||
    value.type !== 'object' ||
    value.additionalProperties !== false ||
    !object(value.properties) ||
    Object.keys(value).some(
      (key) =>
        !['type', 'additionalProperties', 'properties', 'required'].includes(
          key,
        ),
    ) ||
    Object.keys(value.properties).length > 200
  )
    fail('THEME_SCHEMA_INVALID', '配置 schema 必须是禁止额外字段的受限对象');
  const properties = value.properties;
  for (const [key, unknownField] of Object.entries(properties)) {
    if (
      !/^[a-zA-Z][a-zA-Z0-9_]{0,59}$/.test(key) ||
      forbidden.has(key) ||
      !object(unknownField)
    )
      fail('THEME_SCHEMA_INVALID', '配置字段名称或定义无效');
    if (++budget.count > 200)
      fail('THEME_SCHEMA_INVALID', '配置字段总数不能超过200');
    const f = unknownField;
    if (
      Object.keys(f).some(
        (key) =>
          ![
            'type',
            'title',
            'description',
            'default',
            'enum',
            'x-enumLabels',
            'minimum',
            'maximum',
            'minLength',
            'maxLength',
            'pattern',
            'x-ui',
            'x-group',
            'items',
            'properties',
            'additionalProperties',
            'required',
            'minItems',
            'maxItems',
            'x-visibleWhen',
          ].includes(key),
      ) ||
      !['string', 'number', 'boolean', 'object', 'array'].includes(
        String(f.type),
      ) ||
      typeof f.title !== 'string' ||
      !f.title.trim() ||
      f.title.length > 100 ||
      !Object.hasOwn(f, 'default')
    )
      fail('THEME_SCHEMA_INVALID', '配置字段类型、标题或默认值无效');
    for (const key of ['description', 'x-group'])
      if (
        f[key] !== undefined &&
        (typeof f[key] !== 'string' || f[key].length > 300)
      )
        fail('THEME_SCHEMA_INVALID', '配置说明过长或格式无效');
    if (
      f['x-ui'] !== undefined &&
      ![
        'color',
        'text',
        'select',
        'range',
        'media',
        'textarea',
        'content',
      ].includes(String(f['x-ui']))
    )
      fail('THEME_SCHEMA_INVALID', '不支持此配置控件');
    if (
      f['x-ui'] &&
      ((['color', 'text', 'media', 'textarea', 'content'].includes(
        String(f['x-ui']),
      ) &&
        f.type !== 'string') ||
        (f['x-ui'] === 'range' && f.type !== 'number'))
    )
      fail('THEME_SCHEMA_INVALID', '配置控件与字段类型不匹配');
    for (const key of ['minimum', 'maximum', 'minLength', 'maxLength'])
      if (
        f[key] !== undefined &&
        (typeof f[key] !== 'number' ||
          !Number.isFinite(f[key]) ||
          Math.abs(f[key]) > 1e9 ||
          (key.endsWith('Length') &&
            (!Number.isInteger(f[key]) || f[key] < 0 || f[key] > 2000)))
      )
        fail('THEME_SCHEMA_INVALID', '配置范围无效');
    if (
      (f.minimum !== undefined || f.maximum !== undefined) &&
      f.type !== 'number'
    )
      fail('THEME_SCHEMA_INVALID', '数值范围只能用于数值字段');
    if (
      (f.minLength !== undefined ||
        f.maxLength !== undefined ||
        f.pattern !== undefined) &&
      f.type !== 'string'
    )
      fail('THEME_SCHEMA_INVALID', '文本约束只能用于文本字段');
    if (
      ((f.minimum as number) ?? -1e9) > ((f.maximum as number) ?? 1e9) ||
      ((f.minLength as number) ?? 0) > ((f.maxLength as number) ?? 2000)
    )
      fail('THEME_SCHEMA_INVALID', '配置下限不能大于上限');
    if (f.pattern !== undefined) {
      // One bounded character class, with literal prefix/suffix, has no ambiguous repetition.
      // Merely banning nested groups is insufficient: adjacent bounded repeats can still backtrack exponentially.
      if (
        typeof f.pattern !== 'string' ||
        f.pattern.length > 120 ||
        !/^\^[A-Za-z0-9_# .-]*(?:\[[A-Za-z0-9_# -]+\](?:\{\d{1,4}(?:,\d{1,4})?\})?)?[A-Za-z0-9_ .-]*\$$/.test(
          f.pattern,
        )
      )
        fail(
          'THEME_SCHEMA_INVALID',
          'pattern 仅支持首尾锚定、单一字符类及有界重复',
        );
      const repeat = f.pattern.match(/\{(\d+)(?:,(\d+))?\}/);
      if (
        repeat &&
        (Number(repeat[1]) > 2000 ||
          Number(repeat[2] ?? repeat[1]) > 2000 ||
          Number(repeat[2] ?? repeat[1]) < Number(repeat[1]))
      )
        fail('THEME_SCHEMA_INVALID', 'pattern 重复范围无效');
      try {
        new RegExp(f.pattern, 'u');
      } catch {
        fail('THEME_SCHEMA_INVALID', '配置 pattern 无效');
      }
    }
    if (
      f.enum !== undefined &&
      (!Array.isArray(f.enum) ||
        !f.enum.length ||
        f.enum.length > 30 ||
        f.enum.some((v) => typeof v !== f.type))
    )
      fail('THEME_SCHEMA_INVALID', '枚举必须是相同类型的非空列表');
    if (
      f['x-enumLabels'] !== undefined &&
      (!Array.isArray(f.enum) ||
        !Array.isArray(f['x-enumLabels']) ||
        f['x-enumLabels'].length !== f.enum.length ||
        f['x-enumLabels'].some(
          (label) =>
            typeof label !== 'string' || !label.trim() || label.length > 100,
        ))
    )
      fail('THEME_SCHEMA_INVALID', '枚举显示名称必须逐项对应且不超过100字符');
    if (f.enum !== undefined && ['array', 'object'].includes(String(f.type)))
      fail('THEME_SCHEMA_INVALID', '枚举仅支持标量');
    if (f['x-ui'] === 'select' && !f.enum)
      fail('THEME_SCHEMA_INVALID', '选择控件需要枚举');
    if (f['x-visibleWhen'] !== undefined) {
      const condition = f['x-visibleWhen'];
      if (
        !object(condition) ||
        Object.keys(condition).some((k) => !['field', 'equals'].includes(k)) ||
        typeof condition.field !== 'string' ||
        condition.field === key ||
        !Object.hasOwn(properties, condition.field) ||
        !['string', 'boolean', 'number'].includes(typeof condition.equals) ||
        !object(properties[condition.field]) ||
        (properties[condition.field] as Record<string, unknown>).type !==
          typeof condition.equals
      )
        fail('THEME_SCHEMA_INVALID', '条件显示必须引用同级标量字段');
    }
    if (f.type === 'object') {
      inspectObject(
        {
          type: 'object',
          additionalProperties: f.additionalProperties,
          properties: f.properties,
          ...(f.required !== undefined ? { required: f.required } : {}),
        },
        depth + 1,
        budget,
      );
    } else if (
      f.properties !== undefined ||
      f.additionalProperties !== undefined ||
      f.required !== undefined
    )
      fail('THEME_SCHEMA_INVALID', '对象字段只能用于对象类型');
    if (f.type === 'array') {
      for (const key of ['minItems', 'maxItems'])
        if (
          f[key] !== undefined &&
          (typeof f[key] !== 'number' ||
            !Number.isInteger(f[key]) ||
            f[key] < 0 ||
            f[key] > 100)
        )
          fail('THEME_SCHEMA_INVALID', '数组长度范围无效');
      if (((f.minItems as number) ?? 0) > ((f.maxItems as number) ?? 100))
        fail('THEME_SCHEMA_INVALID', '数组长度范围无效');
      inspectObject(
        {
          type: 'object',
          additionalProperties: false,
          properties: { item: f.items },
        },
        depth + 1,
        budget,
      );
    } else if (
      f.items !== undefined ||
      f.minItems !== undefined ||
      f.maxItems !== undefined
    )
      fail('THEME_SCHEMA_INVALID', '数组字段只能用于数组类型');
    const typed = f as unknown as ThemeSetting;
    valueFor(key, typed, f.default);
    if (typed.enum) for (const v of typed.enum) valueFor(key, typed, v);
  }
  if (
    value.required !== undefined &&
    (!Array.isArray(value.required) ||
      value.required.some(
        (key) => typeof key !== 'string' || !Object.hasOwn(properties, key),
      ))
  )
    fail('THEME_SCHEMA_INVALID', 'required 引用了不存在的配置字段');
}
export function validateThemeOptions(
  schema: ThemeSettingsSchema,
  input: unknown,
): ThemeOptions {
  inspectSettingsSchema(schema);
  let serialized: string;
  try {
    serialized = JSON.stringify(input);
  } catch {
    fail('THEME_OPTIONS_INVALID', '配置不能包含循环引用');
  }
  if (!serialized! || new TextEncoder().encode(serialized!).length > 128 * 1024)
    fail('THEME_OPTIONS_INVALID', '主题配置不能超过128KiB');
  if (
    !object(input) ||
    Object.keys(input).some(
      (key) => forbidden.has(key) || !Object.hasOwn(schema.properties, key),
    )
  )
    fail('THEME_OPTIONS_INVALID', '主题配置包含未声明字段');
  const options: ThemeOptions = {};
  for (const [key, field] of Object.entries(schema.properties))
    options[key] = valueFor(
      key,
      field,
      Object.hasOwn(input, key) ? input[key] : field.default,
    );
  if (new TextEncoder().encode(JSON.stringify(options)).length > 128 * 1024)
    fail('THEME_OPTIONS_INVALID', '主题配置不能超过128KiB');
  return options;
}

/** Produce a reviewable draft; never mutate a saved configuration or execute migration code. */
export function migrateThemeOptions(
  schema: ThemeSettingsSchema,
  previous: ThemeOptions,
): { options: ThemeOptions; resetFields: string[]; removedFields: string[] } {
  inspectSettingsSchema(schema);
  const resetFields: string[] = [],
    removedFields: string[] = [];
  const migrate = (
    field: ThemeSetting,
    value: unknown,
    path: string,
    depth: number,
  ): ThemeOption => {
    if (value === undefined) return valueFor(path, field, field.default, depth);
    if (field.type === 'object' && object(value)) {
      for (const key of Object.keys(value))
        if (!Object.hasOwn(field.properties!, key))
          removedFields.push(`${path}.${key}`);
      return Object.fromEntries(
        Object.entries(field.properties!).map(([key, next]) => [
          key,
          migrate(next, value[key], `${path}.${key}`, depth + 1),
        ]),
      );
    }
    if (
      field.type === 'array' &&
      Array.isArray(value) &&
      value.length <= (field.maxItems ?? 100) &&
      value.length >= (field.minItems ?? 0)
    )
      return value.map((item, index) =>
        migrate(field.items!, item, `${path}[${index}]`, depth + 1),
      );
    try {
      return valueFor(path, field, value, depth);
    } catch {
      resetFields.push(path);
      return valueFor(path, field, field.default, depth);
    }
  };
  for (const key of Object.keys(previous))
    if (!Object.hasOwn(schema.properties, key)) removedFields.push(key);
  const options = Object.fromEntries(
    Object.entries(schema.properties).map(([key, field]) => [
      key,
      migrate(field, previous[key], key, 0),
    ]),
  );
  return {
    options: validateThemeOptions(schema, options),
    resetFields,
    removedFields,
  };
}

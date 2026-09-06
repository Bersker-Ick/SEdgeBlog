import type {
  InstalledTheme,
  ThemeOptions,
  ThemeOption,
  ThemeSettingsSchema,
  ThemeSetting,
} from '../../../packages/contracts/src/themes.ts';
export function themeDefault(field: ThemeSetting): ThemeOption {
  return fillThemeDefaults(field, field.default);
}
function fillThemeDefaults(
  field: ThemeSetting,
  value: ThemeOption,
): ThemeOption {
  if (
    field.type === 'object' &&
    value &&
    typeof value === 'object' &&
    !Array.isArray(value)
  ) {
    return Object.fromEntries([
      ...Object.entries(value),
      ...Object.entries(field.properties || {}).map(([name, child]) => [
        name,
        fillThemeDefaults(child, value[name] ?? child.default),
      ]),
    ]);
  }
  if (field.type === 'array' && Array.isArray(value) && field.items)
    return value.map((entry) => fillThemeDefaults(field.items!, entry));
  return JSON.parse(JSON.stringify(value));
}
export function initialThemeOptions(theme: InstalledTheme): ThemeOptions {
  return JSON.parse(
    JSON.stringify(
      Object.fromEntries(
        Object.entries(theme.settingsSchema.properties).map(([name, field]) => [
          name,
          fillThemeDefaults(field, theme.config.options[name] ?? field.default),
        ]),
      ),
    ),
  );
}
export function themeFieldVisible(
  field: ThemeSetting,
  siblings: ThemeOptions,
): boolean {
  return (
    !field['x-visibleWhen'] ||
    siblings[field['x-visibleWhen'].field] === field['x-visibleWhen'].equals
  );
}

/** Search field definitions, including nested controls, without changing draft values. */
export function themeFieldMatches(
  name: string,
  field: ThemeSetting,
  query: string,
): boolean {
  const terms = query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean);
  const words: string[] = [];
  function collect(key: string, setting: ThemeSetting) {
    words.push(
      key,
      setting.title,
      setting.description || '',
      setting['x-group'] || '',
      ...(setting['x-enumLabels'] || []),
    );
    for (const [child, nested] of Object.entries(setting.properties || {}))
      collect(child, nested);
    if (setting.items) collect('', setting.items);
  }
  collect(name, field);
  const text = words.join(' ').toLocaleLowerCase();
  return terms.every((term) => text.includes(term));
}

export function themeConfigurationLabel(
  schema: ThemeSettingsSchema,
  path: string,
): string {
  let properties = schema.properties,
    field: ThemeSetting | undefined;
  return path
    .replace(/\[(\d+)\]/g, '.$1')
    .split('.')
    .map((part) => {
      if (/^\d+$/.test(part)) {
        field = field?.items;
        properties = field?.properties || {};
        return `第 ${Number(part) + 1} 项`;
      }
      field = properties[part];
      properties = field?.properties || {};
      return field?.title || part;
    })
    .join(' / ');
}

export function themeFieldId(path: string): string {
  return `theme-field-${path.replace(/\./g, '-')}`;
}

export function themePathContains(path: string, child: string): boolean {
  return child === path || child.startsWith(`${path}.`);
}
export function themeOptionErrors(
  schema: ThemeSettingsSchema,
  options: ThemeOptions,
): Record<string, string> {
  const errors: Record<string, string> = {};
  function check(
    field: ThemeSetting,
    value: ThemeOption | undefined,
    path: string,
    depth: number,
  ) {
    if (depth > 5) {
      errors[path] = '配置层级超过限制。';
      return;
    }
    if (field.type === 'array') {
      if (!Array.isArray(value)) {
        errors[path] = '请重新读取此列表。';
        return;
      }
      if (
        value.length < (field.minItems ?? 0) ||
        value.length > (field.maxItems ?? 100)
      )
        errors[path] =
          `请保留 ${field.minItems ?? 0} 至 ${field.maxItems ?? 100} 项。`;
      if (field.items)
        value.forEach((item, index) =>
          check(field.items!, item, `${path}.${index}`, depth + 1),
        );
      return;
    }
    if (field.type === 'object') {
      if (!value || typeof value !== 'object' || Array.isArray(value)) {
        errors[path] = '请重新读取此组配置。';
        return;
      }
      object(field.properties || {}, field.required || [], value, path, depth);
      return;
    }
    if (
      typeof value !== field.type ||
      (typeof value === 'number' && !Number.isFinite(value))
    ) {
      errors[path] =
        field.type === 'number'
          ? '请输入有效数字。'
          : field.type === 'boolean'
            ? '请选择开启或关闭。'
            : '请输入文字。';
      return;
    }
    if (field.enum && (value === undefined || !field.enum.includes(value)))
      errors[path] = '请从可用选项中选择。';
    if (typeof value === 'number') {
      if (value < (field.minimum ?? -1e9))
        errors[path] = `不能小于 ${field.minimum ?? -1e9}。`;
      if (value > (field.maximum ?? 1e9))
        errors[path] = `不能大于 ${field.maximum ?? 1e9}。`;
    }
    if (typeof value === 'string') {
      if (value.length < (field.minLength ?? 0))
        errors[path] = `至少输入 ${field.minLength} 个字符。`;
      if (value.length > (field.maxLength ?? 2000))
        errors[path] = `最多输入 ${field.maxLength ?? 2000} 个字符。`;
      if (field.pattern) {
        try {
          if (!new RegExp(field.pattern, 'u').test(value))
            errors[path] = '请按此项要求填写。';
        } catch {
          errors[path] = '配置规则无法读取，请检查主题版本。';
        }
      }
      if (field['x-ui'] === 'color' && !/^#[\da-f]{6}$/i.test(value))
        errors[path] = '请输入六位十六进制颜色，例如 #236957。';
      if (
        field['x-ui'] === 'media' &&
        value &&
        !(
          value.startsWith('/') &&
          !value.startsWith('//') &&
          !/[\\\r\n]/.test(value)
        )
      ) {
        try {
          const url = new URL(value);
          if (
            !['http:', 'https:'].includes(url.protocol) ||
            url.username ||
            url.password
          )
            throw Error();
        } catch {
          errors[path] =
            '请使用站内图片路径或不含账号密码的 HTTP、HTTPS 地址。';
        }
      }
    }
  }
  function object(
    properties: Record<string, ThemeSetting>,
    required: string[],
    values: ThemeOptions,
    prefix: string,
    depth: number,
  ) {
    for (const [name, field] of Object.entries(properties)) {
      const path = prefix ? `${prefix}.${name}` : name;
      if (values[name] === undefined && !required.includes(name)) continue;
      check(field, values[name], path, depth + 1);
    }
    for (const name of Object.keys(values))
      if (
        !Object.hasOwn(properties, name) ||
        ['__proto__', 'constructor', 'prototype'].includes(name)
      )
        errors[prefix || name] = '配置含有不支持的字段，请重新读取主题。';
  }
  object(schema.properties, schema.required || [], options, '', -1);
  if (new TextEncoder().encode(JSON.stringify(options)).length > 128 * 1024)
    errors._form = '配置内容超过 128 KiB，请减少列表或文字。';
  return errors;
}

export function hiddenThemeErrors(
  schema: ThemeSettingsSchema,
  options: ThemeOptions,
  errors: Record<string, string>,
): { path: string; label: string; message: string }[] {
  const result: { path: string; label: string; message: string }[] = [];
  function visit(
    properties: Record<string, ThemeSetting>,
    values: ThemeOptions,
    prefix: string,
    parents: string[],
  ) {
    for (const [name, field] of Object.entries(properties)) {
      const path = prefix ? `${prefix}.${name}` : name,
        label = [...parents, field.title];
      if (!themeFieldVisible(field, values)) {
        const error = Object.entries(errors).find(
          ([key]) => key === path || key.startsWith(path + '.'),
        );
        if (error)
          result.push({ path, label: label.join(' / '), message: error[1] });
        continue;
      }
      const value = values[name];
      if (
        field.type === 'object' &&
        value &&
        typeof value === 'object' &&
        !Array.isArray(value)
      )
        visit(field.properties || {}, value, path, label);
      if (
        field.type === 'array' &&
        Array.isArray(value) &&
        field.items?.type === 'object'
      )
        value.forEach((item, index) => {
          if (item && typeof item === 'object' && !Array.isArray(item))
            visit(field.items!.properties || {}, item, `${path}.${index}`, [
              ...label,
              `第 ${index + 1} 项`,
            ]);
        });
    }
  }
  visit(schema.properties, options, '', []);
  return result;
}

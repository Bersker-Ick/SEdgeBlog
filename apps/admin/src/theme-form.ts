import type {
  InstalledTheme,
  ThemeOptions,
  ThemeSettingsSchema,
} from '../../../packages/contracts/src/themes';

export function initialThemeOptions(theme: InstalledTheme): ThemeOptions {
  return Object.fromEntries(
    Object.entries(theme.settingsSchema.properties).map(([name, field]) => [
      name,
      theme.config.options[name] ?? field.default,
    ]),
  );
}

/** Read the shared schema's constraints; the server remains authoritative. */
export function themeOptionErrors(
  schema: ThemeSettingsSchema,
  options: ThemeOptions,
): Record<string, string> {
  const errors: Record<string, string> = {};
  for (const [name, field] of Object.entries(schema.properties)) {
    const value = options[name];
    if (value === undefined && !schema.required?.includes(name)) continue;
    if (
      typeof value !== field.type ||
      (typeof value === 'number' && !Number.isFinite(value))
    ) {
      errors[name] =
        field.type === 'number'
          ? '请输入有效数字。'
          : field.type === 'boolean'
            ? '请选择开启或关闭。'
            : '请输入文字。';
      continue;
    }
    if (field.enum && !field.enum.includes(value))
      errors[name] = '请从可用选项中选择。';
    else if (typeof value === 'number') {
      if (field.minimum !== undefined && value < field.minimum)
        errors[name] = `不能小于 ${field.minimum}。`;
      if (field.maximum !== undefined && value > field.maximum)
        errors[name] = `不能大于 ${field.maximum}。`;
    } else if (typeof value === 'string') {
      if (field.minLength !== undefined && value.length < field.minLength)
        errors[name] = `至少输入 ${field.minLength} 个字符。`;
      if (field.maxLength !== undefined && value.length > field.maxLength)
        errors[name] = `最多输入 ${field.maxLength} 个字符。`;
      if (field.pattern) {
        try {
          if (!new RegExp(field.pattern).test(value))
            errors[name] = '请按此项要求填写。';
        } catch {
          errors[name] = '此主题的配置规则无法读取，请检查主题版本。';
        }
      }
      if (field['x-ui'] === 'color' && !/^#[\da-f]{6}$/i.test(value))
        errors[name] = '请输入六位十六进制颜色，例如 #236957。';
      if (field['x-ui'] === 'media' && value) {
        if (
          value.startsWith('/') &&
          !value.startsWith('//') &&
          !/[\\\r\n]/.test(value)
        )
          continue;
        try {
          const url = new URL(value);
          if (
            !['http:', 'https:'].includes(url.protocol) ||
            url.username ||
            url.password
          )
            errors[name] =
              '请使用站内图片路径或不含账号密码的 HTTP、HTTPS 地址。';
        } catch {
          errors[name] =
            '请输入以 / 开头的站内图片路径、完整图片地址，或从媒体选择。';
        }
      }
    }
  }
  return errors;
}

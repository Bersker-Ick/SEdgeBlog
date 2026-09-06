export class ThemeError extends Error {
  readonly code: string;
  constructor(code: string, message: string) {
    super(message);
    this.name = 'ThemeError';
    this.code = code;
  }
}
export function fail(code: string, message: string): never {
  throw new ThemeError(code, message);
}

/**
 * Structural types for the slice of the Playwright API this suite uses.
 *
 * `@playwright/test` is not a repository dependency, and the root tsconfig
 * includes tests/**\/*.ts, so the suite declares the surface it needs instead of
 * importing those types. That keeps `npx tsc --noEmit` and `npm run verify`
 * clean on a machine where Playwright is not installed, while the runner still
 * fails loudly (see loadPlaywright) when the dependency really is missing.
 *
 * The declarations are intentionally narrow: anything not listed here is a
 * compile error rather than an unchecked assumption.
 */

export interface Locator {
  click(options?: { timeout?: number; force?: boolean }): Promise<void>;
  fill(value: string, options?: { timeout?: number }): Promise<void>;
  focus(options?: { timeout?: number }): Promise<void>;
  type(
    value: string,
    options?: { timeout?: number; delay?: number },
  ): Promise<void>;
  press(key: string, options?: { timeout?: number }): Promise<void>;
  textContent(options?: { timeout?: number }): Promise<string | null>;
  innerText(options?: { timeout?: number }): Promise<string>;
  isVisible(options?: { timeout?: number }): Promise<boolean>;
  count(): Promise<number>;
  first(): Locator;
  nth(index: number): Locator;
  allTextContents(): Promise<string[]>;
  getAttribute(name: string): Promise<string | null>;
  waitFor(options?: { state?: string; timeout?: number }): Promise<void>;
  locator(selector: string, options?: { hasText?: string }): Locator;
  getByRole(
    role: string,
    options?: { name?: string; exact?: boolean },
  ): Locator;
}

export interface Response {
  url(): string;
  status(): number;
  ok(): boolean;
  text(): Promise<string>;
  json(): Promise<unknown>;
  request(): Request;
}

export interface Request {
  url(): string;
  method(): string;
  postData(): string | null;
}

export interface Download {
  suggestedFilename(): string;
  url(): string;
  path(): Promise<string>;
  failure(): Promise<string | null>;
}

export interface Cookie {
  name: string;
  value: string;
  domain: string;
  path: string;
  httpOnly: boolean;
  secure: boolean;
  sameSite: string;
  expires: number;
}

export interface Page {
  goto(
    url: string,
    options?: { waitUntil?: string; timeout?: number },
  ): Promise<Response | null>;
  reload(options?: { waitUntil?: string; timeout?: number }): Promise<unknown>;
  waitForURL(
    url: string | RegExp,
    options?: { waitUntil?: string; timeout?: number },
  ): Promise<unknown>;
  waitForLoadState(
    state?: string,
    options?: { timeout?: number },
  ): Promise<unknown>;
  waitForSelector(
    selector: string,
    options?: { state?: string; timeout?: number },
  ): Promise<unknown>;
  waitForFunction(
    pageFunction: string | ((...args: never[]) => unknown),
    arg?: unknown,
    options?: { timeout?: number; polling?: number | string },
  ): Promise<unknown>;
  waitForResponse(
    urlOrPredicate: string | ((response: Response) => boolean),
    options?: { timeout?: number },
  ): Promise<Response>;
  // The page-function form is serialized and re-evaluated inside the browser,
  // so its parameter type is documentation for the caller, not a guarantee.
  evaluate<R>(pageFunction: (arg: any) => R, arg?: any): Promise<R>;
  evaluate<R>(pageFunction: () => R): Promise<R>;
  evaluate<R>(pageFunction: string, arg?: unknown): Promise<R>;
  locator(selector: string, options?: { hasText?: string }): Locator;
  getByRole(
    role: string,
    options?: { name?: string; exact?: boolean },
  ): Locator;
  keyboard: {
    type(text: string, options?: { delay?: number }): Promise<void>;
    press(key: string, options?: { delay?: number }): Promise<void>;
    insertText(text: string): Promise<void>;
  };
  url(): string;
  title(): Promise<string>;
  waitForTimeout(timeout: number): Promise<void>;
  waitForEvent(
    event: string,
    options?: { timeout?: number; predicate?: (value: unknown) => boolean },
  ): Promise<unknown>;
  context(): BrowserContext;
  close(options?: { runBeforeUnload?: boolean }): Promise<void>;
  on(event: string, handler: (...args: never[]) => void): void;
  screenshot(options?: {
    fullPage?: boolean;
    timeout?: number;
  }): Promise<Buffer>;
  route(
    pattern: string,
    handler: (route: Route, request: Request) => Promise<void> | void,
  ): Promise<void>;
  unroute(pattern: string): Promise<void>;
}

export interface BrowserContext {
  newPage(): Promise<Page>;
  pages(): Page[];
  on(event: string, handler: (page: Page) => void): void;
  cookies(urls?: string | string[]): Promise<Cookie[]>;
  addCookies(cookies: unknown[]): Promise<void>;
  setOffline(offline: boolean): Promise<void>;
  waitForEvent(
    event: string,
    options?: { timeout?: number; predicate?: (value: unknown) => boolean },
  ): Promise<unknown>;
}

export interface Route {
  abort(errorCode?: string): Promise<void>;
  fulfill(options: unknown): Promise<void>;
  continue(options?: unknown): Promise<void>;
}

export interface TestInfo {
  project: { name: string };
  title: string;
  titlePath?: unknown;
  timeout: number;
  status?: string;
  error?: { message?: string } | null;
  retry: number;
  attach(
    name: string,
    options: { body: string; contentType: string },
  ): Promise<void>;
}

export interface TestFixtures {
  page: Page;
  context: BrowserContext;
  browser: { newContext(options?: unknown): Promise<BrowserContext> };
}

export interface TestType {
  (
    title: string,
    body: (fixtures: TestFixtures, info: TestInfo) => Promise<void>,
  ): void;
  beforeEach(hook: (args: TestFixtures) => Promise<void>): void;
  afterEach(hook: (args: TestFixtures, info: TestInfo) => Promise<void>): void;
  use(options: Record<string, unknown>): void;
  setTimeout(timeout: number): void;
  describe(title: string, body: () => void): void;
}

export interface Matchers {
  toBeTruthy(): void;
  toBeFalsy(): void;
  toBe(expected: unknown): void;
  toEqual(expected: unknown): void;
  toContain(expected: unknown): void;
  toContainText(expected: string | RegExp): void;
  toHaveLength(expected: number): void;
  toBeGreaterThan(expected: number): void;
  toBeGreaterThanOrEqual(expected: number): void;
  toBeLessThan(expected: number): void;
  toBeLessThanOrEqual(expected: number): void;
  toBeNull(): void;
  toMatch(expected: string | RegExp): void;
  toHaveText(expected: string | RegExp): void;
  toHaveCount(expected: number): void;
  toHaveAttribute(name: string, expected: string | RegExp): void;
  toHaveValue(expected: string): void;
  toBeVisible(options?: { timeout?: number }): void;
  toBeHidden(options?: { timeout?: number }): void;
  toBeEnabled(): void;
  toBeDisabled(): void;
  toHaveURL(expected: string | RegExp): void;
  not: Matchers;
}

export interface ExpectType {
  (value: unknown, message?: string): Matchers;
  soft(value: unknown, message?: string): Matchers;
}

export interface PlaywrightTest {
  test: TestType;
  expect: ExpectType;
}

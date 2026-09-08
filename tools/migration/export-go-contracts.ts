import { mkdir, writeFile, readFile } from 'node:fs/promises';
import ts from 'typescript';
import { createHash } from 'node:crypto';
import { z } from 'zod';
import * as contracts from '../../packages/contracts/src/index.ts';

const output = 'apps/core-go/internal/contracts';
const nodes: Record<string, any> = {};
const names: Record<string, string> = {};
const ids = new WeakMap<object, string>();
const bindings: Record<
  string,
  { source: string; sha256: string; locations: string[] }
> = {};
const bindingLock = JSON.parse(
  await readFile('tools/migration/go-bindings.lock.json', 'utf8'),
) as Record<string, string>;
const superSources: Record<string, string> = {};
for (const file of ['index.ts', 'extensions.ts']) {
  const source = ts.createSourceFile(
    file,
    await readFile(`packages/contracts/src/${file}`, 'utf8'),
    ts.ScriptTarget.Latest,
    true,
  );
  function visit(n: ts.Node) {
    if (
      ts.isVariableDeclaration(n) &&
      [
        'ContentInputSchema',
        'SiteSettingsSchema',
        'PublishedExtensionsSchema',
      ].includes(n.name.getText(source)) &&
      n.initializer
    ) {
      const name = n.name.getText(source);
      function find(node: ts.Node) {
        if (
          ts.isCallExpression(node) &&
          ts.isPropertyAccessExpression(node.expression) &&
          node.expression.name.text === 'superRefine'
        )
          superSources[name] = node.arguments[0].getText(source);
        ts.forEachChild(node, find);
      }
      find(n.initializer);
    }
    ts.forEachChild(n, visit);
  }
  visit(source);
}
function bind(fn: Function | undefined, path: string, kind: string): string {
  const source = fn?.toString() || '';
  let name = '';
  if (!fn && kind === 'custom') {
    if (path === 'ContentInputSchema') name = 'content-consistency';
    if (path === 'SiteSettingsSchema') name = 'site-consistency';
    if (path === 'PublishedExtensionsSchema')
      name = 'published-extensions-consistency';
  } else if (source.includes('input.trim()')) name = 'trim';
  else if (source.includes('input.toLowerCase()')) name = 'lowercase';
  else if (source.includes('isBundledMediaReference'))
    name = source.includes('!v||') ? 'safe-url' : 'media-url';
  else if (source.includes('function Boolean')) name = 'truthy';
  else if (source.includes('api|admin|_media')) name = 'public-path';
  else if (source.includes('path.replace')) name = 'normalize-path';
  else if (source.includes('value.action!==')) name = 'media-group-required';
  else if (source.includes('new Set(') && source.includes('.id)'))
    name = 'unique-ids';
  else if (source.includes('value.name!==')) name = 'media-patch-nonempty';
  else if (source.includes('count+=items.length')) name = 'navigation-budget';
  else if (source.includes('function isPublicHttpUrl'))
    name = 'public-http-url';
  else if (source.includes('!url.search&&!url.hash')) name = 'api-url';
  else if (source.includes('isPublicHttpUrl') && source.includes('?!'))
    name = 'navigation-url';
  else if (source.includes('isPublicHttpUrl') && source.includes('!value||'))
    name = 'optional-public-url';
  else if (source.includes('p.slice(2).split')) name = 'package-path';
  else if (source.includes('boundedThemeOptions'))
    name = 'theme-options-budget';
  else if (source.includes('__proto__') && source.includes('includes(k)'))
    name = 'safe-option-key';
  else if (source.includes('Object.keys(x).length>0')) name = 'nonempty-object';
  if (!name) throw new Error(`Unbound ${kind} at ${path}: ${source}`);
  // Superrefine is a Zod closure; its named source contract is reviewed in Go.
  const text = source || superSources[path];
  if (!text) throw new Error(`No source for ${path}`);
  const digest = createHash('sha256').update(text).digest('hex');
  if (bindingLock[digest] !== name)
    throw new Error(
      `Go binding requires manual source review: ${name} ${path} ${digest}`,
    );
  const key =
    name + ':' + createHash('sha256').update(text).digest('hex').slice(0, 12);
  if (!bindings[key])
    bindings[key] = {
      source: text,
      sha256: createHash('sha256').update(text).digest('hex'),
      locations: [],
    };
  bindings[key].locations.push(path);
  return name;
}
function check(def: any, path: string): any {
  const result: any = { kind: def.check };
  for (const key of ['minimum', 'maximum', 'value', 'inclusive', 'format'])
    if (def[key] !== undefined) result[key] = def[key];
  if (def.pattern) {
    result.pattern = def.pattern.source;
    result.flags = def.pattern.flags;
  }
  if (def.error) result.message = def.error({});
  if (def.check === 'custom') result.binding = bind(def.fn, path, 'custom');
  if (def.check === 'overwrite')
    result.binding = bind(def.tx, path, 'overwrite');
  if (
    ![
      'max_length',
      'min_length',
      'string_format',
      'number_format',
      'greater_than',
      'less_than',
      'custom',
      'overwrite',
    ].includes(def.check)
  )
    throw new Error(`Unsupported check ${def.check} at ${path}`);
  return result;
}
function node(schema: any, path: string): string {
  const existing = ids.get(schema);
  if (existing) return existing;
  const id = 'n' + idsCount++;
  ids.set(schema, id);
  const def = schema._zod.def;
  const result: any = { type: def.type, location: path };
  nodes[id] = result;
  if (def.coerce) result.coerce = true;
  if (def.type === 'object') {
    result.fields = Object.entries(def.shape).map(([name, child]) => ({
      name,
      node: node(child, path + '.' + name),
    }));
    result.strict = def.catchall?._zod.def.type === 'never';
    if (def.catchall && !result.strict)
      throw new Error(`Unbound catchall ${path}`);
  } else if (['optional', 'nullable', 'default'].includes(def.type)) {
    result.inner = node(def.innerType, path + '.inner');
    if (def.type === 'default') result.default = def.defaultValue;
  } else if (def.type === 'lazy')
    result.inner = node(def.getter(), path + '.lazy');
  else if (def.type === 'array')
    result.element = node(def.element, path + '[]');
  else if (def.type === 'union') {
    result.options = def.options.map((child: any, index: number) =>
      node(child, path + '|' + index),
    );
    if (def.discriminator) result.discriminator = def.discriminator;
  } else if (def.type === 'literal') result.values = def.values;
  else if (def.type === 'enum') result.values = Object.values(def.entries);
  else if (def.type === 'pipe') {
    result.input = node(def.in, path + '.in');
    result.output = node(def.out, path + '.out');
  } else if (def.type === 'transform')
    result.binding = bind(def.transform, path, 'transform');
  else if (def.type === 'record') {
    result.key = node(def.keyType, path + '.key');
    result.value = node(def.valueType, path + '.value');
  } else if (!['string', 'number', 'boolean', 'never', 'unknown'].includes(def.type))
    throw new Error(`Unsupported type ${def.type} at ${path}`);
  result.checks = (def.checks || []).map((entry: any) =>
    check(entry._zod.def, path),
  );
  if (def.check && def.type === 'string')
    result.checks.unshift(check(def, path));
  return id;
}
let idsCount = 0;
// Name superRefine-bearing roots before schemas which lazily reference them.
for (const name of [
  'ContentInputSchema',
  'SiteSettingsSchema',
  'PublishedExtensionsSchema',
])
  names[name] = node((contracts as any)[name], name);
for (const [name, value] of Object.entries(contracts))
  if (value instanceof z.ZodType) names[name] = node(value, name);
await mkdir(output, { recursive: true });
await writeFile(
  `${output}/schema.generated.json`,
  JSON.stringify({ version: 1, names, nodes }, null, 2) + '\n',
);
await writeFile(
  'tests/fixtures/migration/go-contract-bindings.json',
  JSON.stringify(bindings, null, 2) + '\n',
);
function sample(schema: any, depth = 0): any {
  const d = schema._zod.def;
  if (depth > 12) return {};
  if (d.type === 'default') return d.defaultValue;
  if (d.type === 'optional') return undefined;
  if (d.type === 'nullable') return null;
  if (d.type === 'unknown') return null;
  if (d.type === 'lazy') return sample(d.getter(), depth + 1);
  if (d.type === 'pipe')
    return sample(d.in._zod.def.type === 'transform' ? d.out : d.in, depth + 1);
  if (d.type === 'object')
    return Object.fromEntries(
      Object.entries(d.shape)
        .map(([key, child]) => [key, sample(child, depth + 1)])
        .filter(([, value]) => value !== undefined),
    );
  if (d.type === 'record') return {};
  if (d.type === 'union') return sample(d.options[0], depth + 1);
  if (d.type === 'literal') return d.values[0];
  if (d.type === 'enum') return Object.values(d.entries)[0];
  if (d.type === 'boolean') return false;
  if (d.type === 'array') {
    const min =
      d.checks?.find((c: any) => c._zod.def.check === 'min_length')?._zod.def
        .minimum || 0;
    return Array.from({ length: min }, () => sample(d.element, depth + 1));
  }
  if (d.type === 'number') {
    for (const n of [1, 0, 5, 10, 24, 40, 64, 100, 480, 1024])
      if (schema.safeParse(n).success) return n;
  }
  if (d.type === 'string') {
    for (const s of [
      '',
      'x',
      '/sample',
      'https://example.org/a',
      '2026-01-02T03:04:05.000Z',
      '10000000-0000-4000-8000-000000000001',
      'a'.repeat(64),
      'a'.repeat(40),
      '1',
      'sha256:' + 'a'.repeat(64),
      '1.0.0',
      './theme.json',
      'org.theme',
      '#123456',
      'a@example.org',
    ])
      if (schema.safeParse(s).success) return s;
  }
  throw new Error(`No valid generated sample for ${d.type}`);
}
const vectors: any[] = [];
function vector(name: string, id: string, input: any) {
  const schema = (contracts as any)[name] as z.ZodType;
  const result = schema.safeParse(input);
  vectors.push({
    name,
    id,
    input,
    success: result.success,
    ...(result.success
      ? { outputJSON: JSON.stringify(result.data) }
      : {
          issues: result.error.issues.map((issue) => ({
            path: issue.path,
            code: issue.code,
            message: issue.message,
          })),
        }),
  });
}
for (const [name, schema] of Object.entries(contracts))
  if (schema instanceof z.ZodType) {
    const positive = sample(schema);
    if (name === 'MediaUpdateSchema') positive.alt = '';
    if (name === 'WritingBatchSchema') positive.patch = { tags: [] };
    if (name === 'AgentBatchSchema') positive.batch.patch = { tags: [] };
    if (!schema.safeParse(positive).success)
      throw new Error(
        `Invalid generated positive sample ${name}: ${JSON.stringify(schema.safeParse(positive))}`,
      );
    vector(name, 'generated-positive', positive);
    for (const [index, input] of [null, true, [], '', {}, 1].entries())
      vector(name, `wrong-shape-${index}`, input);
    if (positive && typeof positive === 'object' && !Array.isArray(positive)) {
      vector(name, 'unknown-property', { ...positive, unexpected: true });
      for (const key of Object.keys(positive)) {
        const removed = { ...positive };
        delete removed[key];
        vector(name, `missing-${key}`, removed);
        vector(name, `null-${key}`, { ...positive, [key]: null });
      }
    }
  }
const content = { title: ' title ', path: '/sample/', body: '# 正文' };
for (const [index, attribution] of [null, false, 42, 'opaque', [1, null], { nested: { arbitrary: true } }].entries())
  vector('SubscriptionInputSchema', `unknown-attribution-${index}`, {
    email: 'a@example.org', operationId: '10000000-0000-4000-8000-000000000001', attribution,
  });
for (const [id, patch] of Object.entries({
  trim: { tags: [' 标签 '], title: '\uFEFF  title  ' },
  utf16: { title: '😀'.repeat(121) },
  reserved: { path: '/admin/a' },
  badpath: { path: '//foo' },
  url: { cover: 'https://user:pass@example.org' },
  link: { kind: 'link' },
  source: { features: { sourceName: '来源' } },
  html: { format: 'html', body: '<b>x</b>' },
  length: { title: '' },
  number: { baseRevision: 1.5 },
}))
  vector('ContentInputSchema', id, { ...content, ...patch });
for (const [id, input] of Object.entries({
  duplicateAuthors: {
    authors: [
      { id: 'a', name: 'A' },
      { id: 'a', name: 'B' },
    ],
  },
  missingParent: { categoryDefinitions: [{ name: 'a', parent: 'b' }] },
  categoryCycle: {
    categoryDefinitions: [
      { name: 'a', parent: 'b' },
      { name: 'b', parent: 'a' },
    ],
  },
  navigationDepth: {
    navigation: [
      {
        label: 'a',
        href: '/',
        children: [
          {
            label: 'b',
            href: '/',
            children: [{ label: 'c', href: '/', children: [] }],
          },
        ],
      },
    ],
  },
  navigationURL: { navigation: [{ label: 'a', href: '//evil.example' }] },
  apiQuery: { apiUrl: 'https://example.org/?a=1' },
}))
  vector('SiteSettingsSchema', id, input);
const uuid = '10000000-0000-4000-8000-000000000001';
const urls = [
  '',
  'https://example.org',
  'HTTP://EXAMPLE.ORG/a',
  'https://user:pass@example.org',
  'https://example.org:65536',
  'https://[::1]/',
  'https://[bad]/',
  'https://example.org/%20',
  'https://%65xample.org/',
  'https://例子.测试/路径',
  'https://a..b/',
  'https://127.1/',
  'https://0x7f000001/',
  'https://999.999.999.999/',
  'https://foo^bar/',
  '//example.org',
  '/relative',
  'javascript:alert(1)',
  ' https://example.org',
  'https://example.org\n',
  'https://example.org\\bad',
  'https://example.org/?q=1#part',
  `/_media/${uuid}/${uuid}.webp?q=1#part`,
  'https://example.org/%zz',
  'https://@example.org',
  'https://:@example.org',
  'https:////example.org/a',
  'https://例子。测试',
  'https://💩.la',
  'https://xn--/',
  'https://a\u200db.org',
  'https://１２７。０。０。１/',
  'https://09/',
  'https://foo.123/',
];
for (const [index, input] of urls.entries())
  for (const name of ['SafeUrl', 'MediaUrlSchema', 'PublicUrlSchema'])
    vector(name, `url-${index}`, input);
for (const [index, input] of [
  '/',
  '/目录/😀',
  '/a///',
  '/api',
  '/apiary',
  '/_media/x',
  '/release.json',
  '/合法/路径/',
  '/x\n',
  '/foo.bar',
].entries())
  vector('PathSchema', `path-${index}`, input);
for (const [index, title] of [
  '😀'.repeat(240),
  '😀'.repeat(241),
  '\ud800',
  ' a\udfff ',
  '\ud800\ud800',
  '  \t\r\n',
  '\u0085x\u0085',
].entries())
  vector('ContentInputSchema', `string-${index}`, { ...content, title });
vector('ContentInputSchema', 'trim-array-boundary', {
  ...content,
  tags: [' ', '😀'.repeat(61)],
});
for (const [index, value] of [
  null,
  '',
  '  ',
  '2',
  '1.5',
  '0x10',
  '0b10',
  '0o10',
  '+2',
  'Infinity',
  '-Infinity',
  'NaN',
  [],
  [true],
  [false],
  [null],
  [[2]],
  ['2'],
  [''],
  [1, 2],
  {},
  -1,
  0,
  1.5,
  101,
  true,
  false,
].entries())
  vector('MediaQuerySchema', `coerce-${index}`, {
    page: value,
    pageSize: value,
  });
for (const [index, value] of [
  0, -1, 1.5, 9007199254740991, 9007199254740992, -9007199254740992,
].entries())
  vector('LikeInputSchema', `number-${index}`, {
    operationId: uuid,
    liked: true,
    sequence: value,
  });
for (const [index, value] of [
  'a@example.org',
  ' A@EXAMPLE.ORG ',
  '.a@example.org',
  'a..b@example.org',
  'a+b@example.org',
  'a@localhost',
  'a@b.c',
  '用户@example.org',
  'a@example.org\n',
].entries())
  vector('ModerationSettingsSchema', `email-${index}`, {
    blockedEmails: [value],
  });
vector('MediaUpdateSchema', 'strict-and-refine', {
  baseRevision: 1,
  unknown: true,
});
vector('MediaBatchSchema', 'group-required', {
  action: 'group',
  selections: [{ id: uuid, revision: 1 }],
});
vector('MediaBatchSchema', 'duplicate-ids', {
  action: 'archive',
  selections: [
    { id: uuid, revision: 1 },
    { id: uuid, revision: 2 },
  ],
});
vector('WritingBatchSchema', 'duplicate-ids', {
  operationId: uuid,
  action: 'update',
  selections: [
    { id: uuid, revision: 1 },
    { id: uuid, revision: 2 },
  ],
  patch: {},
});
vector('WritingBatchSchema', 'empty-patch', {
  operationId: uuid,
  action: 'update',
  selections: [{ id: uuid, revision: 1 }],
  patch: {},
});
const manifest = sample(contracts.ThemeManifestSchema);
for (const [index, entry] of [
  './ok/path',
  './bad/../path',
  './bad//path',
  './bad/./path',
  '../bad',
  '/absolute',
  './ok/',
].entries())
  vector('ThemeManifestSchema', `package-path-${index}`, {
    ...manifest,
    entry,
  });
const theme = sample(contracts.ThemeSnapshotSchema);
const options = [
  { z: 'a', a: { second: 2, first: true }, array: [1, 'x', false] },
  JSON.parse('{"__proto__":"x"}'),
  { constructor: 1 },
  { prototype: 1 },
  { '0bad': 1 },
  { ok: null },
  { x: { x: { x: { x: { x: { x: { x: true } } } } } } },
  { x: '😀'.repeat(1001) },
  { x: '\ud800' },
  { x: Array(101).fill(1) },
];
for (const [index, value] of options.entries())
  vector('ThemeSnapshotSchema', `theme-budget-${index}`, {
    ...theme,
    options: value,
  });
const published = {
  schemaVersion: 1,
  plugins: [],
  capabilities: [],
  feeds: [],
  music: [],
};
vector('PublishedExtensionsSchema', 'duplicate-plugins', {
  ...published,
  plugins: [
    { id: 'feeds', version: '1.0.0', revision: 1 },
    { id: 'feeds', version: '1.0.0', revision: 2 },
  ],
});
vector('PublishedExtensionsSchema', 'music-without-plugin', {
  ...published,
  music: [{ title: 'title', url: 'https://example.org/a.mp3' }],
});
vector('PublishedExtensionsSchema', 'collection-without-plugin', {
  ...published,
  collections: { links: { title: 'Links', pageSize: 10 } },
});
vector('PublishedExtensionsSchema', 'feeds-without-plugin', {
  ...published,
  feeds: [
    {
      id: 'a',
      sourceId: 's',
      sourceTitle: 'Source',
      title: 'Title',
      url: 'https://example.org',
      excerpt: '',
      publishedAt: '2026-01-01T00:00:00Z',
    },
  ],
});
for (const [index, value] of [
  '2024-02-29T00:00:00Z',
  '2025-02-29T00:00:00Z',
  '2026-01-01T00:00Z',
  '2026-01-01T00:00:00+00:00',
  '2026-01-01T24:00:00Z',
  '0000-02-29T00:00:00Z',
  '2026-01-01T00:00:00.123456789Z',
].entries())
  vector('ContentInputSchema', `datetime-${index}`, {
    ...content,
    publishedAt: value,
  });
await writeFile(
  'tests/fixtures/migration/go-contract-vectors.json',
  JSON.stringify(vectors, null, 2) + '\n',
);
console.log(
  JSON.stringify({
    schemas: Object.keys(names).length,
    nodes: Object.keys(nodes).length,
    bindings: Object.keys(bindings).length,
  }),
);

await writeFile(`${output}/agent-catalog.generated.json`, JSON.stringify(contracts.agentOperations.map(op => ({...op, inputSchema: z.toJSONSchema((contracts as any)[op.schemaName], {io: 'input', unrepresentable: 'any'})})), null, 2) + '\n');

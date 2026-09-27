// Flat config for the Node/Vue side of the workspace. The Go core under
// apps/core-go owns its own toolchain (`npm run check:go`, `npm run test:go`)
// and is not covered here.
//
// Scope choices, all deliberate:
//
//   - typescript-eslint and eslint-plugin-vue `recommended`, no type-aware
//     rule sets. `npm run check` (tsc / vue-tsc) already owns type errors, and
//     type-aware linting would need a second tsconfig graph for the Astro site
//     and for the theme scripts the root tsconfig excludes.
//   - No formatting rules. Prettier owns formatting (`.prettierrc.json`), so
//     the `vue/html-*` layout family and the ts stylistic rules would only
//     restate the formatter's decisions with different defaults.
//   - `.astro` is not parsed. This config ships no Astro parser; theme
//     templates are covered by two zero-dependency scans instead:
//     `npm run check:themes` (visitor text must never reach `set:html`) and
//     `npm run theme -- check themes/<name>`.
//
// Every relaxation below exists because the rule fights an established
// convention in this repository, or because `tsc`/Prettier already own it. The
// comment on each one says which convention is being preserved, so a future
// change can revisit the decision instead of inheriting it.

import js from '@eslint/js';
import globals from 'globals';
import tseslint from 'typescript-eslint';
import pluginVue from 'eslint-plugin-vue';

export default tseslint.config(
  {
    // Build output, caches, private state, packaged artifacts and the
    // non-JavaScript sources (Go, Python, raw design material).
    ignores: [
      '**/node_modules/**',
      '**/dist/**',
      '**/coverage/**',
      '**/.local/**',
      '**/.git/**',
      '**/.astro/**',
      '**/.sedge/**',
      '**/.sedge-toolchain/**',
      '**/.cache/**',
      '**/.vite/**',
      '**/playwright-report/**',
      '**/test-results/**',
      '**/__pycache__/**',
      '**/*.astro',
      '**/*.zip',
      'apps/core-go/**',
      'integrations/ai/**',
      '资料/**',
    ],
  },

  js.configs.recommended,
  ...tseslint.configs.recommended,
  ...pluginVue.configs['flat/recommended'],

  {
    name: 'sedge/base',
    languageOptions: {
      ecmaVersion: 2023,
      sourceType: 'module',
      // Node is the runtime for every non-browser file in this repo, so the
      // Node set is the base and the browser set is added per area below.
      globals: globals.node,
    },
    rules: {
      // `any` is the deliberate annotation at every trust boundary here:
      // parsed JSON, Hono context objects, SQLite rows, and the codegen
      // vector writers under tools/migration. Replacing the existing ~950 with
      // real types is a refactor with its own risk, and `tsc --strict` already
      // checks everything around the annotation. Revisit together with typed
      // contracts, not with the lint introduction.
      '@typescript-eslint/no-explicit-any': 'off',

      // `catch {}` with no body is this repo's way of saying "this failure is
      // already handled": an optional record that may be absent, a best-effort
      // cleanup, an ignore-and-continue on a probe. It is not a defect.
      'no-empty': ['error', { allowEmptyCatch: true }],

      // Attaching `cause` to a domain error would make the raw SDK or driver
      // exception reachable from the error the API returns. The project rule
      // is to log a translated message and never surface vendor exceptions
      // (see AGENTS.md on secrets and raw SDK errors), so the symptom error
      // deliberately drops the cause.
      'preserve-caught-error': 'off',

      // Control characters are matched on purpose: `\x00` rejects NUL in
      // object keys, URLs and slugs, and `\x1f` is a shell-quoting guard in
      // the object-key driver. The rule exists to catch *accidental*
      // invisible characters, which is the opposite of these uses.
      'no-control-regex': 'off',

      // Short conditionals are written as an expression
      // (`error ? fail(error) : done(data)`) instead of an if/else block.
      // Short-circuit and ternary expressions are the point of the rule; a
      // bare value statement is still reported.
      '@typescript-eslint/no-unused-expressions': [
        'error',
        { allowShortCircuit: true, allowTernary: true },
      ],

      // Underscore-prefixed bindings mark an intentionally unused required
      // parameter or a placeholder tuple slot. Unused *parameters* are exempt
      // entirely: callbacks, position-based options and interface
      // implementations carry them to match a signature, not because they are
      // dead code. `ignoreRestSiblings` covers the omit-a-key idiom
      // (`const { baseRevision, ...clean } = input`). Unused imports and
      // unused locals stay errors.
      '@typescript-eslint/no-unused-vars': [
        'error',
        {
          args: 'none',
          varsIgnorePattern: '^_',
          ignoreRestSiblings: true,
          caughtErrors: 'none',
          destructuredArrayIgnorePattern: '^_',
        },
      ],
    },
  },

  {
    // Vue SFCs. The TypeScript parser has to be handed to the SFC parser
    // explicitly so `<script setup lang="ts">` is parsed as TypeScript rather
    // than as JavaScript, and the admin SPA needs the browser globals.
    name: 'sedge/vue',
    files: ['**/*.vue'],
    languageOptions: {
      parserOptions: { parser: tseslint.parser },
      globals: { ...globals.browser },
    },
  },

  {
    // The admin SPA owns its own component naming: `Login`, `Preview`,
    // `Media` and the rest are named for the screen or route they serve, and
    // the router maps them by path rather than by component name. Renaming the
    // files would ripple into the route table and the view tests for no
    // correctness gain. Third-party and theme components keep the rule.
    name: 'sedge/vue-naming',
    files: ['apps/admin/**/*.vue'],
    rules: {
      'vue/multi-word-component-names': 'off',

      // Every prop here is declared by a type-based `defineProps` wrapped in
      // `withDefaults`, and an optional prop that is intentionally left absent
      // (`initialVersionId`, `kind`, `excludeId`) has no entry in the defaults
      // object. The rule reads the defaults object as the complete prop list
      // and reports all of them; the call sites already guard on undefined.
      'vue/require-default-prop': 'off',
    },
  },

  {
    // Prettier formats the templates (it handles `.vue` natively). These rules
    // restate layout decisions the formatter already made, with defaults that
    // disagree with it, so they flagged templates Prettier had approved.
    name: 'sedge/vue-formatting',
    files: ['**/*.vue'],
    rules: {
      'vue/html-closing-bracket-newline': 'off',
      'vue/html-indent': 'off',
      'vue/html-self-closing': 'off',
      'vue/max-attributes-per-line': 'off',
      'vue/mustache-interpolation-spacing': 'off',
      'vue/singleline-html-element-content-newline': 'off',
      'vue/multiline-html-element-content-newline': 'off',
      'vue/attributes-order': 'off',
    },
  },

  {
    // The browser E2E harness and specs run inside Playwright, not inside
    // Node's test runner, so they get the browser globals too.
    name: 'sedge/browser-tests',
    files: ['tests/browser/**/*.ts', 'playwright.config.ts'],
    languageOptions: {
      globals: { ...globals.browser },
    },
  },
);

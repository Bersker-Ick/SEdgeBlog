import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';

const source = fileURLToPath(new URL('../compose.go.yml', import.meta.url));
const hosted = fileURLToPath(
  new URL('../deploy/go/compose.hosted.yml', import.meta.url),
);

/** Drop the `build:` block of every service so the hosted copy can be compared line by line. */
function stripBuildBlocks(lines: string[]): string[] {
  const kept = [];
  for (let i = 0; i < lines.length; i += 1) {
    if (lines[i] === '    build:') {
      i += 1;
      while (
        i < lines.length &&
        (/^ {6}/.test(lines[i]) || lines[i].trim() === '')
      )
        i += 1;
      i -= 1;
      continue;
    }
    kept.push(lines[i]);
  }
  return kept;
}

/**
 * Only the two image references may differ in fallback behaviour: the hosted copy demands
 * them (`:?`) where upstream has a local build tag as default. Every other default — memory,
 * port, gid — must stay byte-identical, so those are left untouched on purpose.
 */
const imageVars = 'SEDGE_CORE_IMAGE|SEDGE_RUNNER_IMAGE';
const normalize = (text: string): string =>
  text.replace(new RegExp(`\\$\\{(${imageVars}):[?-][^}]*\\}`, 'g'), '${$1}');

const effective = (text: string): string[] =>
  normalize(text)
    .split('\n')
    .map((line: string) => line.replace(/\s+$/, ''))
    .filter(
      (line: string) => line.trim() !== '' && !line.trim().startsWith('#'),
    );

const firstDifference = (left: string[], right: string[]): string => {
  for (let i = 0; i < Math.max(left.length, right.length); i += 1) {
    if (left[i] !== right[i])
      return `line ${i + 1}\n  compose.go.yml:          ${left[i]}\n  compose.hosted.yml:      ${right[i]}`;
  }
  return 'no line differs, but the two sequences have different lengths';
};

test('1Panel hosted compose stays a copy of compose.go.yml minus build', async () => {
  const [upstream, panel] = await Promise.all([
    readFile(source, 'utf8'),
    readFile(hosted, 'utf8'),
  ]);
  assert.match(
    panel,
    /^name: sedgeblog-go$/m,
    'the hosted copy must keep the project name: container and self-check names follow it',
  );
  assert.doesNotMatch(
    panel,
    /^\s+build:/m,
    'a panel build would run on the server and produce unreproducible images',
  );
  const expected = effective(stripBuildBlocks(upstream.split('\n')).join('\n'));
  const actual = effective(panel);
  assert.ok(
    expected.length > 20,
    'sanity: the upstream file should parse into a non-trivial service list',
  );
  assert.deepEqual(actual, expected, firstDifference(expected, actual));
});

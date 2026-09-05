import { readFile } from 'node:fs/promises';
import assert from 'node:assert/strict';

const fixture = JSON.parse(await readFile(new URL('../../tests/fixtures/comments/scenarios.json', import.meta.url), 'utf8'));
assert.equal(fixture.dataOrigin, 'synthetic');
assert.equal(fixture.usage, 'test-only');
assert.equal(fixture.productionImportAllowed, false);
const subjects = new Set(fixture.subjects.map(s => s.id));
assert.equal(subjects.size, fixture.subjects.length);
const comments = new Map(fixture.comments.map(c => [c.id, c]));
assert.equal(comments.size, fixture.comments.length);
for (const comment of fixture.comments) {
  assert(subjects.has(comment.subjectId));
  assert(['approved', 'pending', 'hidden'].includes(comment.status));
  assert(comment.id.startsWith('fixture-'));
  assert(!Number.isNaN(Date.parse(comment.createdAt)));
  if (comment.privateEmail) assert(comment.privateEmail.endsWith('@example.invalid'));
  const visited = new Set([comment.id]);
  let current = comment;
  while (current.parentId) {
    assert(!visited.has(current.parentId), 'Cyclic comment tree');
    visited.add(current.parentId);
    const parent = comments.get(current.parentId);
    assert(parent, 'Missing parent');
    assert.equal(parent.subjectId, comment.subjectId, 'Cross-subject seed comment');
    current = parent;
  }
}
assert.equal(new Set(fixture.scenarios.map(s => s.id)).size, fixture.scenarios.length);
for (const scenario of fixture.scenarios) {
  assert(subjects.has(scenario.subjectId));
  assert(Object.keys(scenario.expected).length > 0);
}
console.log(JSON.stringify({ fixtureStructureValidated: true, comments: comments.size, scenarios: fixture.scenarios.length, businessApiTestsRun: false }));

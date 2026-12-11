import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import { newFindings } from './go-lint.mjs';

async function load(name) {
  const url = new URL(`./fixtures/go-lint-${name}.json`, import.meta.url);
  return JSON.parse(await readFile(url, 'utf8')).Issues;
}

const [base, head] = await Promise.all([load('base'), load('head')]);
const compare = (before, after) => newFindings(before, after, '/baseline', '/head');

test('ignores an existing finding even when its worktree and position change', () => {
  assert.deepEqual(compare(base.slice(0, 1), head.slice(0, 1)), []);
});

test('reports a body-only increase from complexity 1 to 17 at the unchanged declaration', () => {
  const [finding] = compare(base, [head[1]]);
  assert.equal(finding.file, 'backend/body.go');
  assert.equal(finding.line, 3);
  assert.match(finding.message, /complexity 17/);
});

test('reports the additional copy of an existing errcheck finding', () => {
  const findings = compare(base, [head[0], head[2]]);
  assert.equal(findings.length, 1);
  assert.equal(findings[0].linter, 'errcheck');
  assert.equal(findings[0].line, 26);
});

test('does not report a removed finding', () => {
  assert.deepEqual(compare(base, [head[0]]), []);
});

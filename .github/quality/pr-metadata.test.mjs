import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import { validateMetadata } from './pr-metadata.mjs';

const fixture = new URL('./fixtures/pr-metadata.json', import.meta.url);
const { issues, cases } = JSON.parse(await readFile(fixture, 'utf8'));

for (const { name, body, errors } of cases) {
  test(name, async () => {
    assert.deepEqual(await validateMetadata(body, async (number) => issues[number]), errors);
  });
}

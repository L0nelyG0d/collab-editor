import { readFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';

const types = new Set(['feature', 'bug', 'spec', 'product', 'documentation']);
const areas = new Set(['frontend', 'backend', 'infra', 'ci-cd', 'security', 'observability']);

export async function validateMetadata(body, findIssue) {
  const numbers = new Set(
    Array.from((body ?? '').matchAll(/\b(?:Closes|Refs)[ \t]+#([1-9]\d*)\b/gi), ([, number]) => number),
  );
  if (!numbers.size) return ['Add a same-repository issue reference such as Closes #50 or Refs #50.'];

  const errors = [];
  for (const number of numbers) {
    const issue = await findIssue(number);
    if (!issue || issue.pull_request) {
      errors.push(`#${number} does not resolve to an issue in this repository.`);
      continue;
    }
    const labels = new Set(issue.labels.map(({ name }) => name));
    if (![...types].some((label) => labels.has(label))) errors.push(`Issue #${number} needs a type label.`);
    if (![...areas].some((label) => labels.has(label))) errors.push(`Issue #${number} needs an area label.`);
  }
  return errors;
}

async function main() {
  const event = JSON.parse(await readFile(process.env.GITHUB_EVENT_PATH, 'utf8'));
  const errors = await validateMetadata(event.pull_request.body, async (number) => {
    const url = `${process.env.GITHUB_API_URL}/repos/${process.env.GITHUB_REPOSITORY}/issues/${number}`;
    const result = await fetch(url, {
      headers: {
        Accept: 'application/vnd.github+json',
        Authorization: `Bearer ${process.env.GITHUB_TOKEN}`,
      },
    });
    if (result.status === 404) return null;
    if (!result.ok) throw new Error(`GitHub issue lookup failed for #${number} (HTTP ${result.status}).`);
    return result.json();
  });
  for (const error of errors) console.error(error);
  process.exitCode = errors.length ? 1 : 0;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) await main();

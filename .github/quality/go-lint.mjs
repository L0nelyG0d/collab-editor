import { readFile } from 'node:fs/promises';
import { relative, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

export function newFindings(base, head, baseRoot, headRoot) {
  function path(issue, root) {
    return relative(root, resolve(root, issue.Pos.Filename));
  }

  function key(issue, file) {
    return JSON.stringify([issue.FromLinter, file, issue.Text]);
  }

  const remaining = new Map();
  for (const issue of base) {
    const id = key(issue, path(issue, baseRoot));
    remaining.set(id, (remaining.get(id) ?? 0) + 1);
  }

  const findings = [];
  for (const issue of head) {
    const file = path(issue, headRoot);
    const id = key(issue, file);
    const count = remaining.get(id) ?? 0;
    if (count) {
      remaining.set(id, count - 1);
    } else {
      findings.push({ file, line: issue.Pos.Line, message: issue.Text, linter: issue.FromLinter });
    }
  }
  return findings;
}

async function loadIssues(file) {
  const report = JSON.parse(await readFile(file, 'utf8'));
  if (report.Issues === null) return [];
  if (!Array.isArray(report.Issues)) throw new Error(`Missing Issues array in ${file}`);
  return report.Issues;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const [baseFile, baseRoot, headFile, headRoot] = process.argv.slice(2);
  const [base, head] = await Promise.all([loadIssues(baseFile), loadIssues(headFile)]);
  const findings = newFindings(base, head, baseRoot, headRoot);
  for (const { file, line, message, linter } of findings) {
    console.error(`${file}:${line}: ${message} (${linter})`);
  }
  console.log(`${findings.length} new Go lint finding(s).`);
  process.exitCode = findings.length ? 1 : 0;
}

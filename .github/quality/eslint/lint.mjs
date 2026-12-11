import { execFileSync } from 'node:child_process';
import { relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { ESLint } from 'eslint';

function git(...args) {
  return execFileSync('git', args, { encoding: 'utf8' });
}

const base = process.env.BASE_SHA && git('merge-base', process.env.BASE_SHA, 'HEAD').trim();
const files = base
  ? git('diff', '--name-only', '-z', '--no-renames', '--diff-filter=ACMRT', base, 'HEAD', '--', 'frontend/src')
      .split('\0')
      .filter((path) => /\.tsx?$/.test(path))
  : ['frontend/src/**/*.{ts,tsx}'];

if (!files.length) {
  console.log('No changed frontend TypeScript files.');
} else {
  const eslint = new ESLint({
    allowInlineConfig: false,
    overrideConfigFile: fileURLToPath(new URL('./eslint.config.mjs', import.meta.url)),
    globInputPaths: !base,
  });
  const results = await eslint.lintFiles(files);
  if (base) {
    const existing = new Set(git('ls-tree', '-r', '--name-only', '-z', base, 'frontend/src').split('\0'));
    for (const result of results) {
      const file = relative(process.cwd(), result.filePath);
      if (!result.errorCount || !existing.has(file)) continue;
      const [previous] = await eslint.lintText(git('show', `${base}:${file}`), { filePath: file });
      const remaining = previous.messages.map(({ message }) => message);
      result.messages = result.messages.filter(({ message }) => {
        const index = remaining.indexOf(message);
        if (index < 0) return true;
        remaining.splice(index, 1);
        return false;
      });
      result.errorCount = result.messages.filter(({ severity }) => severity === 2).length;
      result.fatalErrorCount = result.messages.filter(({ fatal }) => fatal).length;
      result.warningCount = result.messages.filter(({ severity }) => severity === 1).length;
    }
  }

  const formatter = await eslint.loadFormatter('stylish');
  process.stdout.write(await formatter.format(results));
  process.exitCode = results.some(({ errorCount }) => errorCount > 0) ? 1 : 0;
}

#!/usr/bin/env node
// Frontend bundle budget (#192): gzip sizes of the built app, checked in CI
// after `vite build` so the first-visit payload cannot grow unnoticed.
//
//   node scripts/bundle-budget.mjs [dist] [--report]
//
// dist defaults to frontend/dist. --report prints the sizes and never fails.
//
// initial  every script and stylesheet index.html loads (entry, module
//          preloads, CSS): what the login and home pages need
// lazy     each other JS or CSS chunk (the editor route and its vendors)
// total    all JS and CSS, which the PWA precaches on the first visit
//
// Sizes are gzip level 9 (zlib, like the .gz siblings the server sends).
// No npm dependency: Node's zlib only.
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { gzipSync } from 'node:zlib';
import { fileURLToPath } from 'node:url';

// Budgets in bytes of gzip: today's size + 10 %, rounded up to 1 KB.
// Measured on 2026-12-14 at 5762c0b (CI log of PR #272): initial 94.33 KB,
// largest lazy chunk 76.36 KB (vendor-prosemirror), total 284.73 KB. Raise
// one only on purpose, in a pull request that says why.
export const BUDGETS = {
  initial: 104 * 1024,
  lazyChunk: 84 * 1024,
  total: 314 * 1024,
};

const ASSET = /\.(?:js|css)$/;

export function gzipBytes(buf) {
  return gzipSync(buf, { level: 9 }).length;
}

// Paths of the scripts, module preloads and stylesheets index.html loads,
// relative to dist ("/assets/a.js" -> "assets/a.js").
export function initialAssets(html) {
  const refs = new Set();
  for (const tag of html.match(/<(?:script|link)\b[^>]*>/gi) ?? []) {
    const isLink = /^<link/i.test(tag);
    const rel = /\brel\s*=\s*["']?([^"'\s>]+)/i.exec(tag)?.[1]?.toLowerCase();
    if (isLink && rel !== 'modulepreload' && rel !== 'stylesheet') continue;
    const url = /\b(?:src|href)\s*=\s*["']([^"']+)["']/i.exec(tag)?.[1];
    if (!url || /^[a-z]+:\/\//i.test(url)) continue;
    const path = url.replace(/^\.?\//, '').split(/[?#]/)[0];
    if (ASSET.test(path)) refs.add(path);
  }
  return refs;
}

function walk(dir, root = dir, out = []) {
  for (const name of readdirSync(dir)) {
    const full = join(dir, name);
    if (statSync(full).isDirectory()) walk(full, root, out);
    else if (ASSET.test(name)) out.push(relative(root, full).split('\\').join('/'));
  }
  return out;
}

// Measures dist: every JS and CSS file with its raw and gzip size and
// whether index.html loads it.
export function measure(dist) {
  const initial = initialAssets(readFileSync(join(dist, 'index.html'), 'utf8'));
  const files = walk(dist)
    .filter((p) => !/^(?:sw|workbox-[^/]*|registerSW)\.js$/.test(p))
    .sort()
    .map((path) => {
      const buf = readFileSync(join(dist, path));
      return { path, raw: buf.length, gzip: gzipBytes(buf), initial: initial.has(path) };
    });
  const missing = [...initial].filter((p) => !files.some((f) => f.path === p));
  const sum = (list) => list.reduce((n, f) => n + f.gzip, 0);
  const lazy = files.filter((f) => !f.initial);
  return {
    files,
    missing,
    initial: sum(files.filter((f) => f.initial)),
    lazyChunk: lazy.reduce((m, f) => Math.max(m, f.gzip), 0),
    total: sum(files),
  };
}

// Returns the budget breaches of m, as messages.
export function check(m, budgets = BUDGETS) {
  const over = [];
  if (m.missing.length) over.push(`index.html loads files that are not in dist: ${m.missing.join(', ')}`);
  for (const key of ['initial', 'lazyChunk', 'total']) {
    if (m[key] > budgets[key]) over.push(`${key}: ${kb(m[key])} gzip, budget ${kb(budgets[key])}`);
  }
  return over;
}

const kb = (n) => (n === Infinity ? 'none' : `${(n / 1024).toFixed(2)} KB`);

export function format(m) {
  const rows = m.files.map(
    (f) => `${f.initial ? 'initial' : 'lazy   '}  ${kb(f.gzip).padStart(10)}  ${kb(f.raw).padStart(10)}  ${f.path}`,
  );
  return [
    'load       gzip        raw         file',
    ...rows,
    '',
    `initial (what index.html loads): ${kb(m.initial)}  budget ${kb(BUDGETS.initial)}`,
    `largest lazy chunk:              ${kb(m.lazyChunk)}  budget ${kb(BUDGETS.lazyChunk)}`,
    `total JS and CSS (precached):    ${kb(m.total)}  budget ${kb(BUDGETS.total)}`,
  ].join('\n');
}

function main(argv) {
  const report = argv.includes('--report');
  const dist = argv.find((a) => !a.startsWith('--')) ?? 'frontend/dist';
  const m = measure(dist);
  console.log(format(m));
  const over = check(m);
  if (over.length === 0) return 0;
  console.error(`\nBundle budget exceeded (#192):\n- ${over.join('\n- ')}`);
  return report ? 0 : 1;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  process.exitCode = main(process.argv.slice(2));
}

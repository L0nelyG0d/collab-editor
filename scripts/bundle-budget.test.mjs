// Tests for scripts/bundle-budget.mjs (#192): node --test scripts/bundle-budget.test.mjs
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomBytes } from 'node:crypto';
import { check, gzipBytes, initialAssets, measure } from './bundle-budget.mjs';

const INDEX = `<!doctype html><html><head>
<link rel="manifest" href="/manifest.webmanifest">
<link rel="icon" href="/favicon.svg">
<script type="module" crossorigin src="/assets/index-A1.js"></script>
<link rel="modulepreload" crossorigin href="/assets/vendor-react-B2.js">
<link rel="stylesheet" crossorigin href="/assets/index-C3.css">
<script id="vite-plugin-pwa:register-sw" src="/registerSW.js"></script>
<script src="https://example.com/remote.js"></script>
</head><body></body></html>`;

function fakeDist(extraEntryBytes = 0) {
  const dist = mkdtempSync(join(tmpdir(), 'budget-'));
  mkdirSync(join(dist, 'assets'));
  writeFileSync(join(dist, 'index.html'), INDEX);
  const entry = Buffer.concat([Buffer.from('console.log("entry");'.repeat(50)), randomBytes(extraEntryBytes)]);
  writeFileSync(join(dist, 'assets/index-A1.js'), entry);
  writeFileSync(join(dist, 'assets/vendor-react-B2.js'), 'export const react = 1;'.repeat(200));
  writeFileSync(join(dist, 'assets/index-C3.css'), 'body{margin:0}'.repeat(100));
  writeFileSync(join(dist, 'assets/EditorPage-D4.js'), 'export const editor = 1;'.repeat(400));
  writeFileSync(join(dist, 'assets/font.woff2'), randomBytes(5000));
  writeFileSync(join(dist, 'sw.js'), 'self.addEventListener("fetch",()=>{});');
  writeFileSync(join(dist, 'registerSW.js'), 'navigator.serviceWorker.register("/sw.js")');
  return dist;
}

test('initialAssets keeps the scripts, module preloads and stylesheets of index.html', () => {
  assert.deepEqual(
    [...initialAssets(INDEX)].sort(),
    ['assets/index-A1.js', 'assets/index-C3.css', 'assets/vendor-react-B2.js', 'registerSW.js'],
  );
});

test('measure splits initial and lazy files, counts registerSW.js and ignores fonts and the service worker', () => {
  const dist = fakeDist();
  try {
    const m = measure(dist);
    assert.deepEqual(
      m.files.map((f) => [f.path, f.initial]),
      [
        ['assets/EditorPage-D4.js', false],
        ['assets/index-A1.js', true],
        ['assets/index-C3.css', true],
        ['assets/vendor-react-B2.js', true],
        ['registerSW.js', true],
      ],
    );
    const gz = Object.fromEntries(m.files.map((f) => [f.path, f.gzip]));
    assert.equal(
      m.initial,
      gz['assets/index-A1.js'] + gz['assets/index-C3.css'] + gz['assets/vendor-react-B2.js'] + gz['registerSW.js'],
    );
    assert.equal(m.lazyChunk, gz['assets/EditorPage-D4.js']);
    assert.equal(m.total, m.initial + m.lazyChunk);
    assert.deepEqual(m.missing, []);
  } finally {
    rmSync(dist, { recursive: true, force: true });
  }
});

test('200 KB more in the entry chunk breaks a budget set 10 % above today', () => {
  const base = fakeDist();
  const grown = fakeDist(200 * 1024);
  try {
    const today = measure(base);
    const budgets = {
      initial: Math.ceil(today.initial * 1.1),
      lazyChunk: Math.ceil(today.lazyChunk * 1.1),
      total: Math.ceil(today.total * 1.1),
    };
    assert.deepEqual(check(today, budgets), []);
    const over = check(measure(grown), budgets);
    assert.equal(over.length, 2);
    assert.match(over[0], /^initial: /);
    assert.match(over[1], /^total: /);
  } finally {
    rmSync(base, { recursive: true, force: true });
    rmSync(grown, { recursive: true, force: true });
  }
});

test('a file index.html loads but the build lacks is a failure', () => {
  const dist = fakeDist();
  try {
    rmSync(join(dist, 'assets/index-C3.css'));
    const over = check(measure(dist), { initial: Infinity, lazyChunk: Infinity, total: Infinity });
    assert.equal(over.length, 1);
    assert.match(over[0], /index-C3\.css/);
  } finally {
    rmSync(dist, { recursive: true, force: true });
  }
});

test('gzipBytes compresses repetitive text', () => {
  assert.ok(gzipBytes(Buffer.from('a'.repeat(10000))) < 100);
});

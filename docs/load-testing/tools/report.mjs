#!/usr/bin/env node
// Turns run results (summary.json from k6, samples.csv from tools/sample.mjs)
// into REPORT.md rows and SVG graphs. Node only, no packages.
//
//   node tools/report.mjs row <dir>...               one REPORT.md row; several dirs = shards of one run
//   node tools/report.mjs timeline <dir> <out.svg>   CPU, throughput, VUs and latency over one run
//   node tools/report.mjs tiers <out.svg> <dir>...   p95 latencies and throughput across runs
//   node tools/report.mjs compare <out.svg> <dir>...  one tier before and after a change, in run order
import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'

// ---- data ----------------------------------------------------------------

export function loadRun(dir) {
  const summary = JSON.parse(readFileSync(join(dir, 'summary.json'), 'utf8'))
  const csvPath = join(dir, 'samples.csv')
  const samples = existsSync(csvPath) ? parseCSV(readFileSync(csvPath, 'utf8')) : []
  return { dir, summary, plan: summary.plan || {}, samples, label: dir.replace(/\/+$/, '').split('/').pop() }
}

export function parseCSV(text) {
  const [head, ...lines] = text.trim().split('\n')
  const cols = head.split(',')
  return lines.map((l) => {
    const v = l.split(',')
    return Object.fromEntries(cols.map((c, i) => [c, v[i] === '' || v[i] === undefined ? null : Number(v[i])]))
  })
}

const metric = (run, name, stat) => run.summary.metrics?.[name]?.values?.[stat] ?? null
const peak = (run, col) => {
  const vals = run.samples.map((s) => s[col]).filter((v) => v !== null && Number.isFinite(v))
  return vals.length ? Math.max(...vals) : null
}
/** Mean of a column over the hold (from the end of the ramp-up to the end of the hold). */
const holdMean = (run, col) => {
  const from = (run.plan.rampUpS || 0) + 10
  const to = (run.plan.rampUpS || 0) + (run.plan.holdS || 0)
  const vals = run.samples.filter((s) => s.t >= from && s.t <= to).map((s) => s[col]).filter((v) => v !== null)
  return vals.length ? vals.reduce((a, b) => a + b, 0) / vals.length : null
}

const f = (v, d = 0) => (v === null || v === undefined || Number.isNaN(v) ? 'n/a' : Number(v).toLocaleString('en-US', { minimumFractionDigits: d, maximumFractionDigits: d }))

/** A k6 value of an execution segment: 0, 1, 0.25, 25% or 1/4. */
function fraction(v) {
  const s = String(v).trim()
  if (s.endsWith('%')) return Number(s.slice(0, -1)) / 100
  const [a, b] = s.split('/')
  return b === undefined ? Number(a) : Number(a) / Number(b)
}

/** The bounds of an execution segment: "1/4:1/2" is [0.25, 0.5], none is [0, 1]. */
export function segmentBounds(seg) {
  if (!seg) return [0, 1]
  const [from, to] = String(seg).includes(':') ? String(seg).split(':') : ['0', String(seg)]
  return [fraction(from), fraction(to)]
}

/** How many of n VUs a segment runs. k6 gives the rounding to the earlier segments (checked with k6 2.4 on equal shards), so the shards add up to n. */
export function segmentVUs(n, seg) {
  const [from, to] = segmentBounds(seg)
  return Math.ceil(to * n - 1e-9) - Math.ceil(from * n - 1e-9)
}

/** One REPORT.md row for one run, or for the shards of one run (sums and worst percentiles). */
export function row(runs) {
  const sum = (fn) => runs.reduce((a, r) => a + (fn(r) ?? 0), 0)
  const worst = (fn) => Math.max(...runs.map((r) => fn(r) ?? -Infinity))
  const p = runs[0].plan
  // plan.browserVUs is the tier's; a shard (execution segment) runs its
  // share of them. Unsegmented runs of one tier are generators that each ran
  // the browsers once (SCENARIOS split), so they count once.
  const browsersOf = (r) => segmentVUs(r.plan.browserVUs ?? 0, r.plan.executionSegment)
  const segmented = runs.some((r) => r.plan.executionSegment)
  const browserVUs = segmented ? sum(browsersOf) : sum((r) => r.plan.browserVUs) / runs.length
  const protocolPeak = sum((r) => (metric(r, 'vus', 'max') ?? 0) - browsersOf(r))
  const reqs = sum((r) => metric(r, 'http_reqs', 'count'))
  const failed = sum((r) => (metric(r, 'http_req_failed', 'rate') ?? 0) * (metric(r, 'http_reqs', 'count') ?? 0))
  const wsFail = sum((r) => metric(r, 'ws_errors', 'passes'))
  const wsAll = sum((r) => (metric(r, 'ws_errors', 'passes') ?? 0) + (metric(r, 'ws_errors', 'fails') ?? 0))
  const api = (s) => worst((r) => metric(r, 'http_req_duration{kind:api}', s))
  const cells = [
    p.tier + (runs.length > 1 ? ` (${runs.length} shards)` : ''),
    f(p.users),
    `${f(browserVUs)} + ${f(protocolPeak)} (plan ${f(p.concurrent)})`,
    `${f(sum((r) => holdMean(r, 'http_rps')), 1)} (plan ${f(p.httpPerS, 1)})`,
    `${f(sum((r) => holdMean(r, 'updates_ps')), 0)} (plan ${f(p.updatesPerS, 0)})`,
    `${f(api('med'), 1)} / ${f(api('p(95)'), 1)} / ${f(api('p(99)'), 1)}`,
    f(worst((r) => metric(r, 'http_req_duration{kind:auth}', 'p(95)'))),
    `${f(worst((r) => metric(r, 'ws_join_ms', 'p(95)')))} / ${f(worst((r) => metric(r, 'ws_ack_ms', 'p(95)')))}`,
    `${f(worst((r) => metric(r, 'browser_web_vital_lcp', 'p(95)')))} / ${f(worst((r) => metric(r, 'browser_web_vital_fcp', 'p(95)')))} / ${f(worst((r) => metric(r, 'browser_web_vital_inp', 'p(95)')))}`,
    `${f(reqs ? (failed / reqs) * 100 : null, 2)} % / ${f(wsAll ? (wsFail / wsAll) * 100 : null, 2)} %`,
    `${f(worst((r) => peak(r, 'cpu_pg')) / 100, 2)} cores / ${f(worst((r) => peak(r, 'pg_conns')))}`,
    `app ${f(worst((r) => peak(r, 'cpu_app')) / 100, 2)}, k6 ${f(worst((r) => peak(r, 'cpu_k6')) / 100, 2)}, browser ${f(worst((r) => peak(r, 'cpu_browser')) / 100, 2)}, machine ${f(worst((r) => peak(r, 'cpu_total')) / 100, 2)}`,
  ]
  return `| ${cells.join(' | ')} |`
}

export const ROW_HEADER =
  '| Run | Target users | Concurrent VUs: browser + protocol (peak) | HTTP req/s, hold mean | Sync UPDATE/s, hold mean | API p50 / p95 / p99 ms | Auth p95 ms | Join / ACK p95 ms | LCP / FCP / INP p95 ms | HTTP / socket errors | PostgreSQL CPU / connections (peak) | CPU peak (cores) |\n' +
  '|---|---:|---:|---:|---:|---|---:|---|---|---|---|---|'

// ---- SVG -----------------------------------------------------------------

// Reference categorical palette (light), validated with the dataviz
// validator; slots 2 to 4 are below 3:1 on white, so every line is labelled
// at its end and every graph has its numbers in REPORT.md.
const SERIES = ['#257de0', '#f47230', '#00b894', '#f2a600']
const INK = '#191919'
const INK2 = '#666666'
const GRID = '#e6e6e6'
const FONT = 'font-family="system-ui, -apple-system, Segoe UI, sans-serif"'

const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')

function niceMax(v) {
  if (!(v > 0)) return 1
  const p = 10 ** Math.floor(Math.log10(v))
  return [1, 2, 2.5, 5, 10].map((m) => m * p).find((m) => m >= v)
}

/** One line panel: series [{ name, points: [[x, y]] }], shared x range, its own y axis. */
function linePanel({ x0, y0, w, h, title, unit, series, xMax, xLabel }) {
  const yMax = niceMax(Math.max(0, ...series.flatMap((s) => s.points.map((p) => p[1]))))
  const X = (x) => x0 + (x / xMax) * w
  const Y = (y) => y0 + h - (y / yMax) * h
  const out = [`<text x="${x0}" y="${y0 - 12}" ${FONT} font-size="13" font-weight="600" fill="${INK}">${esc(title)}</text>`]
  const mant = yMax / 10 ** Math.floor(Math.log10(yMax))
  const ticks = mant === 2.5 || mant === 5 ? 5 : 4 // whole steps: 0.5 of 2.5, 1 of 5, 0.5 of 2
  for (let i = 0; i <= ticks; i++) {
    const v = (yMax / ticks) * i
    out.push(`<line x1="${x0}" x2="${x0 + w}" y1="${Y(v)}" y2="${Y(v)}" stroke="${GRID}" stroke-width="1"/>`)
    out.push(`<text x="${x0 - 6}" y="${Y(v) + 4}" ${FONT} font-size="11" fill="${INK2}" text-anchor="end">${f(v, yMax <= 5 ? 1 : 0)}</text>`)
  }
  out.push(`<text x="${x0 - 42}" y="${y0 + h / 2}" ${FONT} font-size="11" fill="${INK2}" text-anchor="middle" transform="rotate(-90 ${x0 - 42} ${y0 + h / 2})">${esc(unit)}</text>`)
  const step = 60 * Math.max(1, Math.ceil(xMax / 60 / 8)) // whole minutes
  for (let t = 0; t <= xMax; t += step) {
    out.push(`<text x="${X(t)}" y="${y0 + h + 15}" ${FONT} font-size="11" fill="${INK2}" text-anchor="middle">${t / 60}</text>`)
  }
  if (xLabel) out.push(`<text x="${x0 + w}" y="${y0 + h + 30}" ${FONT} font-size="11" fill="${INK2}" text-anchor="end">${esc(xLabel)}</text>`)
  // Legend at the right, in series order, with each series' peak: every
  // line is named next to the plot, never by colour alone.
  series.forEach((s, i) => {
    const pts = s.points.filter((p) => p[1] !== null && Number.isFinite(p[1]))
    const color = s.color || SERIES[i % SERIES.length]
    if (pts.length > 0) {
      const d = pts.map((p, j) => `${j ? 'L' : 'M'}${X(p[0]).toFixed(1)},${Y(p[1]).toFixed(1)}`).join('')
      out.push(`<path d="${d}" fill="none" stroke="${color}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"><title>${esc(s.name)}</title></path>`)
    }
    const top = pts.length ? Math.max(...pts.map((p) => p[1])) : null
    const ly = y0 + 6 + i * 16
    out.push(`<rect x="${x0 + w + 12}" y="${ly - 4}" width="8" height="8" rx="2" fill="${color}"/>`)
    out.push(`<text x="${x0 + w + 24}" y="${ly + 4}" ${FONT} font-size="11" fill="${INK}">${esc(s.name)}, peak ${f(top, top !== null && top < 10 ? 1 : 0)}</text>`)
  })
  return out.join('\n')
}

function svg(width, height, title, body) {
  return [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}" role="img" aria-label="${esc(title)}">`,
    `<rect width="${width}" height="${height}" fill="#ffffff"/>`,
    `<text x="24" y="28" ${FONT} font-size="15" font-weight="600" fill="${INK}">${esc(title)}</text>`,
    body,
    '</svg>',
    '',
  ].join('\n')
}

const col = (run, c, scale = 1) => run.samples.map((s) => [s.t, s[c] === null ? null : s[c] * scale])

/** CPU by part, throughput, VUs and live p95 over one run (small multiples, one y axis each). */
export function timeline(run) {
  const xMax = Math.max(60, ...run.samples.map((s) => s.t))
  const W = 760
  const panels = [
    { title: 'CPU by process (cores)', unit: 'cores', series: [
      { name: 'app', points: col(run, 'cpu_app', 0.01) },
      { name: 'PostgreSQL', points: col(run, 'cpu_pg', 0.01) },
      { name: 'k6', points: col(run, 'cpu_k6', 0.01) },
      { name: 'Chromium', points: col(run, 'cpu_browser', 0.01) },
    ] },
    { title: 'Throughput (per second)', unit: 'per second', series: [
      { name: 'HTTP req/s', points: col(run, 'http_rps') },
      { name: 'sync UPDATE/s', points: col(run, 'updates_ps') },
    ] },
    { title: 'Active k6 VUs', unit: 'VUs', series: [{ name: 'VUs', points: col(run, 'k6_vus') }] },
    { title: 'PostgreSQL client connections', unit: 'connections', series: [
      { name: 'open', points: col(run, 'pg_conns') },
      { name: 'active at the sample', points: col(run, 'pg_active') },
    ] },
    { title: 'p95 since the start of the run (ms)', unit: 'ms', xLabel: 'minutes since start', series: [
      { name: 'API p95', points: col(run, 'api_p95_ms_cum') },
      { name: 'ACK p95', points: col(run, 'ack_p95_ms_cum') },
      { name: 'join p95', points: col(run, 'join_p95_ms_cum') },
    ] },
  ]
  const p = run.plan
  const title = `${run.label}: tier ${p.tier}, ${f(p.concurrent)} protocol + ${f(p.browserVUs)} browser VUs planned`
  const body = panels.map((opts, i) => linePanel({ x0: 70, y0: 70 + i * 190, w: W - 270, h: 130, xMax, ...opts }))
  return svg(W, 70 + panels.length * 190, title, body.join('\n'))
}

/** Horizontal bars, one group per run: values [{ name, value }] share one x axis. */
function barPanel({ x0, y0, w, title, unit, groups }) {
  const names = groups[0].values.map((v) => v.name)
  const max = niceMax(Math.max(1, ...groups.flatMap((g) => g.values.map((v) => v.value ?? 0))))
  const barH = 12
  const gap = 2
  const groupH = names.length * (barH + gap) + 14
  const out = [`<text x="24" y="${y0 - 14}" ${FONT} font-size="13" font-weight="600" fill="${INK}">${esc(title)} (${esc(unit)})</text>`]
  for (let i = 0; i <= 5; i++) {
    const x = x0 + (w * i) / 5
    out.push(`<line x1="${x}" x2="${x}" y1="${y0 - 4}" y2="${y0 + groups.length * groupH - 10}" stroke="${GRID}"/>`)
    out.push(`<text x="${x}" y="${y0 + groups.length * groupH + 4}" ${FONT} font-size="11" fill="${INK2}" text-anchor="middle">${f((max * i) / 5)}</text>`)
  }
  groups.forEach((g, gi) => {
    const gy = y0 + gi * groupH
    out.push(`<text x="${x0 - 8}" y="${gy + (names.length * (barH + gap)) / 2 + 3}" ${FONT} font-size="12" fill="${INK}" text-anchor="end">${esc(g.label)}</text>`)
    g.values.forEach((v, vi) => {
      const y = gy + vi * (barH + gap)
      const bw = v.value === null ? 0 : Math.max(1, (v.value / max) * w)
      out.push(`<rect x="${x0}" y="${y}" width="${bw.toFixed(1)}" height="${barH}" rx="2" fill="${SERIES[vi % SERIES.length]}"><title>${esc(`${g.label} ${v.name}: ${f(v.value, 1)}`)}</title></rect>`)
      out.push(`<text x="${x0 + bw + 4}" y="${y + barH - 2}" ${FONT} font-size="10" fill="${INK2}">${esc(`${v.name} ${f(v.value, v.value !== null && v.value < 10 ? 1 : 0)}`)}</text>`)
    })
  })
  return { body: out.join('\n'), height: groups.length * groupH + 30 }
}

/** p95 latencies and throughput of several runs (tiers, or before/after). */
export function tiers(runs, title) {
  const groups = (pick) => runs.map((r) => ({ label: r.label, values: pick(r) }))
  const lat = barPanel({ x0: 150, y0: 70, w: 520, title: 'p95 latency', unit: 'ms', groups: groups((r) => [
    { name: 'API', value: metric(r, 'http_req_duration{kind:api}', 'p(95)') },
    { name: 'sync ACK', value: metric(r, 'ws_ack_ms', 'p(95)') },
    { name: 'join', value: metric(r, 'ws_join_ms', 'p(95)') },
    { name: 'login/register', value: metric(r, 'http_req_duration{kind:auth}', 'p(95)') },
  ]) })
  const y1 = 70 + lat.height + 40
  const thr = barPanel({ x0: 150, y0: y1, w: 520, title: 'Throughput over the hold, achieved vs planned', unit: 'per second', groups: groups((r) => [
    { name: 'HTTP achieved', value: holdMean(r, 'http_rps') },
    { name: 'HTTP planned', value: r.plan.httpPerS ?? null },
    { name: 'UPDATE achieved', value: holdMean(r, 'updates_ps') },
    { name: 'UPDATE planned', value: r.plan.updatesPerS ?? null },
  ]) })
  return svg(820, y1 + thr.height + 30, title, lat.body + '\n' + thr.body)
}

// ---- command line --------------------------------------------------------

const [cmd, ...args] = process.argv.slice(2)
const main = process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href
if (!main) {
  // imported (the unit tests): no command line
} else if (cmd === 'row') {
  console.log(ROW_HEADER)
  console.log(row(args.map(loadRun)))
} else if (cmd === 'timeline') {
  writeFileSync(args[1], timeline(loadRun(args[0])))
} else if (cmd === 'tiers') {
  writeFileSync(args[0], tiers(args.slice(1).map(loadRun), 'Local runs by tier: p95 latency and throughput'))
} else if (cmd === 'compare') {
  writeFileSync(args[0], tiers(args.slice(1).map(loadRun), 'Same tier, before and after (one change per run)'))
} else {
  console.error('usage: report.mjs row <dir>... | timeline <dir> <out.svg> | tiers <out.svg> <dir>... | compare <out.svg> <dir>...')
  process.exit(2)
}

#!/usr/bin/env node
// Samples the machine during a local or in-runner load test, every INTERVAL
// seconds, into a CSV that tools/graph.mjs draws (no packages, Linux only):
//
//   node docs/load-testing/tools/sample.mjs <out.csv> [--pg-container NAME] [--pg-user USER]
//
// Columns: seconds since start; CPU of the whole machine and of each part
// (100 = one core) from /proc, so it also sees the processes inside Docker
// containers: app (the Go backend, process name "backend" or "server"),
// postgres, k6 and the browser (Chromium); memory of each part (PSS, MiB); PostgreSQL connections (total and active, through `docker exec ...
// psql` when --pg-container is given); and, from k6's REST API on
// 127.0.0.1:6565 (run.sh's K6_ADDRESS), its VUs, per-second rates of HTTP
// requests, sync UPDATEs and errors, and the p95 of API requests, ACKs and
// joins since the start of the run. Stops on SIGINT/SIGTERM.
import { execFile } from 'node:child_process'
import { appendFileSync, readFileSync, readdirSync, writeFileSync } from 'node:fs'

const out = process.argv[2]
if (!out) {
  console.error('usage: sample.mjs <out.csv> [--pg-container NAME] [--pg-user USER]')
  process.exit(2)
}
const arg = (name, fallback) => {
  const i = process.argv.indexOf(name)
  return i > 0 ? process.argv[i + 1] : fallback
}
const pgContainer = arg('--pg-container', '')
const pgUser = arg('--pg-user', 'postgres')
const intervalS = Number(process.env.INTERVAL || 5)
const k6API = process.env.K6_API || 'http://127.0.0.1:6565'
const TICK = 100 // USER_HZ on Linux

/** The part of the system a process belongs to, from its name and command line. */
function partOf(comm, cmdline) {
  if (comm === 'k6') return 'k6'
  if (comm === 'postgres' || cmdline.startsWith('postgres:')) return 'pg'
  if (/^(chrome|chromium|headless_shell)/.test(comm) || /chrom(e|ium)/.test(cmdline.split(' ')[0])) return 'browser'
  if (comm === 'backend' || comm === 'server' || process.env.APP_PROCESS === comm) return 'app'
  return null
}

const PARTS = ['app', 'pg', 'k6', 'browser']

/** Per process: its part, CPU ticks so far and proportional memory (PSS, MiB). */
function readProcs() {
  const procs = new Map()
  for (const pid of readdirSync('/proc')) {
    if (!/^\d+$/.test(pid)) continue
    try {
      const stat = readFileSync(`/proc/${pid}/stat`, 'utf8')
      const comm = stat.slice(stat.indexOf('(') + 1, stat.lastIndexOf(')'))
      const cmdline = readFileSync(`/proc/${pid}/cmdline`, 'utf8').replace(/\0/g, ' ')
      const part = partOf(comm, cmdline)
      if (!part) continue
      const f = stat.slice(stat.lastIndexOf(')') + 2).split(' ')
      // PSS splits shared pages (PostgreSQL's shared buffers, Chromium's
      // shared libraries) between processes, so a part's sum is not inflated.
      const pss = /^Pss:\s+(\d+) kB/m.exec(readFileSync(`/proc/${pid}/smaps_rollup`, 'utf8'))
      procs.set(pid, { part, ticks: Number(f[11]) + Number(f[12]), mib: pss ? Number(pss[1]) / 1024 : 0 })
    } catch {
      // the process ended while we read it
    }
  }
  return procs
}

/** CPU (100 = one core) and memory of each part; a process that ended since the last sample is not counted. */
function byPart(procs, before, dt) {
  const cpu = Object.fromEntries(PARTS.map((p) => [p, 0]))
  const mem = Object.fromEntries(PARTS.map((p) => [p, 0]))
  for (const [pid, p] of procs) {
    const was = before.get(pid)
    cpu[p.part] += ((p.ticks - (was ? was.ticks : 0)) / TICK / dt) * 100
    mem[p.part] += p.mib
  }
  return { cpu, mem }
}

function readTotal() {
  const cpu = readFileSync('/proc/stat', 'utf8').split('\n')[0].trim().split(/\s+/).slice(1).map(Number)
  const idle = cpu[3] + cpu[4]
  return { busy: cpu.reduce((a, b) => a + b, 0) - idle, all: cpu.reduce((a, b) => a + b, 0) }
}

const cores = readFileSync('/proc/cpuinfo', 'utf8').split('\n').filter((l) => l.startsWith('processor')).length

function pgConnections() {
  if (!pgContainer) return Promise.resolve(['', ''])
  const sql = "select count(*), count(*) filter (where state = 'active') from pg_stat_activity where backend_type = 'client backend'"
  return new Promise((resolve) => {
    // pg_stat_activity covers every database; "postgres" always exists, while
    // psql's default (a database named like the user) may not (#202).
    execFile('docker', ['exec', pgContainer, 'psql', '-U', pgUser, '-d', 'postgres', '-tAc', sql], { timeout: 4000 }, (err, stdout) => {
      if (err) return resolve(['', ''])
      const [total, active] = stdout.trim().split('|')
      resolve([Number(total) - 1, Number(active) - 1]) // minus this query's own connection
    })
  })
}

async function k6Metrics() {
  try {
    const res = await fetch(`${k6API}/v1/metrics`, { signal: AbortSignal.timeout(2000) })
    const body = await res.json()
    const v = Object.fromEntries(body.data.map((m) => [m.id, m.attributes.sample]))
    return {
      vus: v.vus?.value ?? '',
      reqs: v.http_reqs?.count ?? 0,
      updates: v.ws_updates_sent?.count ?? 0,
      // A Rate's live sample is only its ratio: failed = ratio x requests.
      failed: Math.round((v.http_req_failed?.rate ?? 0) * (v.http_reqs?.count ?? 0)),
      iterations: v.iterations?.count ?? 0,
      // Trends: p95 since the start of the run (k6's live API keeps no window).
      apiP95: v['http_req_duration{kind:api}']?.['p(95)'] ?? '',
      ackP95: v.ws_ack_ms?.['p(95)'] ?? '',
      joinP95: v.ws_join_ms?.['p(95)'] ?? '',
    }
  } catch {
    return null
  }
}

const header = ['t', 'cpu_total', ...PARTS.map((p) => `cpu_${p}`), ...PARTS.map((p) => `mem_${p}_mib`),
  'pg_conns', 'pg_active', 'k6_vus', 'http_rps', 'updates_ps', 'http_failed_ps', 'iterations_ps',
  'api_p95_ms_cum', 'ack_p95_ms_cum', 'join_p95_ms_cum']
writeFileSync(out, header.join(',') + '\n')

const start = Date.now()
let prev = { procs: readProcs(), total: readTotal(), k6: await k6Metrics(), at: Date.now() }
let stopped = false
for (const sig of ['SIGINT', 'SIGTERM']) process.on(sig, () => { stopped = true })

const round = (n, d = 1) => (n === '' || n === null ? '' : Math.round(n * 10 ** d) / 10 ** d)

while (!stopped) {
  await new Promise((r) => setTimeout(r, intervalS * 1000))
  const [procs, total, k6, pg] = [readProcs(), readTotal(), await k6Metrics(), await pgConnections()]
  const dt = (Date.now() - prev.at) / 1000
  const allTicks = total.all - prev.total.all
  const row = [round((Date.now() - start) / 1000, 0), round(((total.busy - prev.total.busy) / allTicks) * 100 * cores)]
  const parts = byPart(procs, prev.procs, dt)
  for (const p of PARTS) row.push(round(parts.cpu[p]))
  for (const p of PARTS) row.push(round(parts.mem[p], 0))
  row.push(...pg)
  const rate = (k) => (k6 && prev.k6 ? round(Math.max(0, k6[k] - prev.k6[k]) / dt) : '')
  row.push(k6 ? k6.vus : '', rate('reqs'), rate('updates'), rate('failed'), rate('iterations'))
  row.push(...(k6 ? [round(k6.apiP95), round(k6.ackP95), round(k6.joinP95)] : ['', '', '']))
  appendFileSync(out, row.join(',') + '\n')
  prev = { procs, total, k6: k6 || prev.k6, at: Date.now() }
}

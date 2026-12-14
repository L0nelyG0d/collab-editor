// The load test: four protocol personas (REST + WebSocket sync) as open
// arrival-rate scenarios, and one k6/browser scenario with real Chromium.
// Every parameter comes from config.js; run it with ../run.sh.
import { browser } from 'k6/browser'
import exec from 'k6/execution'
import { Counter, Rate, Trend } from 'k6/metrics'

import { PERSONAS, estimate, thresholdsFor } from './config.js'
import {
  Api,
  BEHAVIOUR,
  SyncSocket,
  base64,
  between,
  cfg,
  confirmTarget,
  metrics,
  openDocument,
  pick,
  searchTerm,
  sentence,
  sessionMs,
  sessionUser,
  sleep,
  think,
  userName,
} from './lib.js'
import { standaloneParagraph } from './yjs.js'

const durationS = cfg.rampUpS + cfg.holdS

// ---- scenarios ---------------------------------------------------------

const scenarios = {}
PERSONAS.forEach((p) => {
  const plan = cfg.personas[p]
  if (plan.perHour === 0) return
  scenarios[p] = {
    executor: 'ramping-arrival-rate',
    exec: p,
    // One iteration is one user session; perHour new sessions start every hour.
    timeUnit: '1h',
    startRate: 0,
    stages: [
      { duration: `${cfg.rampUpS}s`, target: plan.perHour },
      { duration: `${cfg.holdS}s`, target: plan.perHour },
    ],
    preAllocatedVUs: plan.preAllocatedVUs,
    maxVUs: plan.maxVUs,
    // Sessions that started still finish (the last one runs up to 1.2 x SESSION).
    gracefulStop: `${Math.ceil(cfg.sessionS * 1.2 + 60)}s`,
    tags: { persona: p },
  }
})
if (cfg.browserVUs > 0) {
  scenarios.browser = {
    executor: 'constant-vus',
    exec: 'browserUser',
    vus: cfg.browserVUs,
    // Browsers measure the app under load: they start when the ramp-up ends.
    startTime: `${cfg.rampUpS}s`,
    duration: `${cfg.holdS}s`,
    gracefulStop: '60s',
    options: { browser: { type: 'chromium' } },
    tags: { persona: 'browser' },
  }
}

// Thresholds fail the run (exit code 99), and stop a production run on
// errors; values and reasons in README.md.
const thresholds = thresholdsFor(cfg)

export const options = {
  scenarios,
  thresholds,
  setupTimeout: `${Math.max(120, cfg.seedDocs * 3)}s`,
  summaryTrendStats: ['avg', 'min', 'med', 'p(95)', 'p(99)', 'max'],
  // Expected statuses (401/409 while signing in) are not failures; see Api.request.
  discardResponseBodies: false,
}

// ---- seed: shared documents for readers and editors --------------------

/**
 * Creates the shared documents once per run (idempotent with a fixed
 * RUN_ID): seed owners, documents with generated paragraphs, and general
 * access "editor" for even and "viewer" for odd documents.
 */
export async function setup() {
  const target = confirmTarget()
  const runID = cfg.runID || Math.random().toString(36).slice(2, 8).padEnd(6, '0')
  const docs = []
  const owners = Math.ceil(cfg.seedDocs / cfg.seedDocsPerOwner)
  for (let o = 0; o < owners; o++) {
    const api = new Api(userName(runID, 's', o))
    if (!api.signIn(Boolean(cfg.runID))) exec.test.abort(`setup: seed owner ${api.username} could not sign in`)
    const have = api.listDocuments().filter((d) => d.role === 'owner' && !d.trashedAt && d.title.startsWith('Seed '))
    const want = Math.min(cfg.seedDocsPerOwner, cfg.seedDocs - o * cfg.seedDocsPerOwner)
    for (let i = 0; i < want; i++) {
      const n = o * cfg.seedDocsPerOwner + i
      const title = `Seed ${String(n).padStart(4, '0')} ${sentence(3).slice(0, -1)}`
      let doc = have.find((d) => d.title.startsWith(`Seed ${String(n).padStart(4, '0')} `))
      const linkRole = n % 2 === 0 ? 'editor' : 'viewer'
      if (!doc) {
        doc = api.createDocument(title)
        if (!doc) exec.test.abort('setup: could not create a seed document')
        api.setLinkAccess(doc.id, linkRole)
        if (cfg.seedParagraphs > 0) {
          const sock = await openDocument(api, doc.id, { persona: 'setup' })
          if (!sock) exec.test.abort('setup: could not open a seed document')
          for (let p = 0; p < cfg.seedParagraphs; p++) await sock.put(sock.writer.paragraph(sentence(25)))
          sock.close()
        }
      }
      docs.push({ id: doc.id, linkRole })
    }
  }
  console.log(`setup: ${target} target, run ${runID}, ${docs.length} seed documents, ${cfg.users} users (lt${runID}u0..)`)
  return { runID, docs, seedOwner: userName(runID, 's', 0) }
}

// ---- personas ----------------------------------------------------------

/** Signs in the user of this session; false (and counted) when it fails. */
function startSession(data, persona) {
  const api = new Api(sessionUser(data.runID, PERSONAS.indexOf(persona), PERSONAS.length), `${persona}-${exec.scenario.iterationInTest}`)
  // A fresh RUN_ID has no accounts yet: register first. A reused one: log in first.
  const ok = api.signIn(Boolean(cfg.runID))
  metrics.sessionFailed.add(!ok, { persona })
  if (!ok) return null
  api.me()
  return api
}

/** 60 %: opens shared documents and reads them while others write. */
export async function reader(data) {
  const deadline = Date.now() + sessionMs()
  const api = startSession(data, 'reader')
  if (!api) return
  api.listDocuments()
  while (Date.now() < deadline) {
    const doc = pick(data.docs)
    if (!api.getDocument(doc.id)) break
    const sock = await openDocument(api, doc.id, { persona: 'reader' })
    if (!sock) {
      metrics.sessionFailed.add(true, { persona: 'reader' })
      break
    }
    sock.startPresence()
    await sock.stay(Math.min(between(BEHAVIOUR.readDwell) * 1000 * cfg.thinkScale, Math.max(0, deadline - Date.now())))
    sock.close()
    await think()
    api.listDocuments()
  }
  api.logout()
}

/** 25 %: types into a shared seed document or an own document. */
export async function editor(data) {
  const deadline = Date.now() + sessionMs()
  const api = startSession(data, 'editor')
  if (!api) return
  const docs = api.listDocuments()
  const shared = data.docs.filter((d) => d.linkRole === 'editor')
  const doc = Math.random() < BEHAVIOUR.sharedDocShare && shared.length > 0 ? pick(shared) : api.ownDocument(docs)
  if (!doc || !api.getDocument(doc.id)) {
    metrics.sessionFailed.add(true, { persona: 'editor' })
    return
  }
  const sock = await openDocument(api, doc.id, { persona: 'editor' })
  if (!sock) {
    metrics.sessionFailed.add(true, { persona: 'editor' })
    return
  }
  sock.startPresence()
  while (Date.now() < deadline && sock.isOpen) {
    const chars = Math.round(between(BEHAVIOUR.burstChars))
    let text = ''
    while (text.length < chars) text += sentence() + ' '
    await sock.type(text.slice(0, chars), Math.random() < BEHAVIOUR.newParagraph)
    await sock.stay(Math.min(between(BEHAVIOUR.editPause) * 1000 * cfg.thinkScale, Math.max(0, deadline - Date.now())))
  }
  sock.close()
  api.logout()
}

/** 10 %: searches and filters the document list and opens results. */
export async function power(data) {
  const deadline = Date.now() + sessionMs()
  const api = startSession(data, 'power')
  if (!api) return
  while (Date.now() < deadline) {
    const found = api.listDocuments({ q: searchTerm() })
    await think(BEHAVIOUR.powerThink)
    if (Math.random() < BEHAVIOUR.powerTrash) api.listDocuments({ trashed: true })
    if (Math.random() < BEHAVIOUR.powerOpen) {
      const doc = found.length > 0 ? pick(found) : pick(data.docs)
      api.getDocument(doc.id)
      api.request('GET', `/api/documents/${doc.id}/members`, undefined, 'GET /api/documents/{id}/members')
      api.request('GET', `/api/documents/${doc.id}/versions`, undefined, 'GET /api/documents/{id}/versions')
      await think(BEHAVIOUR.powerThink)
    }
  }
  api.logout()
}

const MAX_KEPT_VERSIONS = 40 // the server allows 50 per document

/** 5 %: versions (save, list, get, restore), sharing, duplicate and delete. */
export async function heavy(data) {
  const deadline = Date.now() + sessionMs()
  const api = startSession(data, 'heavy')
  if (!api) return
  const doc = api.ownDocument(api.listDocuments())
  if (!doc || !api.getDocument(doc.id)) {
    metrics.sessionFailed.add(true, { persona: 'heavy' })
    return
  }
  const sock = await openDocument(api, doc.id, { persona: 'heavy' })
  if (!sock) {
    metrics.sessionFailed.add(true, { persona: 'heavy' })
    return
  }
  const path = `/api/documents/${doc.id}`
  while (Date.now() < deadline && sock.isOpen) {
    await sock.type(sentence().slice(0, Math.round(between(BEHAVIOUR.burstChars))), true)
    await think()

    // Versions: save the current text, list, open one, restore it (the
    // editor applies a restored version as a new edit: one UPDATE).
    const saved = api.request('POST', `${path}/versions`, { name: `v ${sentence(2)}`, state: base64(standaloneParagraph(sentence())) }, 'POST /api/documents/{id}/versions')
    api.json(saved) // keep the body read for latency parity with the browser
    const list = api.request('GET', `${path}/versions`, undefined, 'GET /api/documents/{id}/versions')
    const versions = (list.status === 200 && api.json(list).versions) || []
    if (versions.length > 0) {
      const v = api.request('GET', `${path}/versions/${pick(versions).id}`, undefined, 'GET /api/documents/{id}/versions/{versionId}')
      if (v.status === 200) await sock.put(standaloneParagraph(`Restored: ${sentence(4)}`))
    }
    if (versions.length > MAX_KEPT_VERSIONS) {
      const oldest = versions[versions.length - 1]
      api.request('DELETE', `${path}/versions/${oldest.id}`, undefined, 'DELETE /api/documents/{id}/versions/{versionId}')
    }
    await think()

    // Sharing: general access on and off, a member added, listed, removed.
    api.setLinkAccess(doc.id, 'viewer')
    api.setLinkAccess(doc.id, 'none')
    const member = `${path}/members/${data.seedOwner}`
    api.request('PUT', member, { role: 'viewer' }, 'PUT /api/documents/{id}/members/{username}')
    api.request('GET', `${path}/members`, undefined, 'GET /api/documents/{id}/members')
    api.request('DELETE', member, undefined, 'DELETE /api/documents/{id}/members/{username}')
    await think()

    // Make a copy, then delete it for good (trash first, as the UI does).
    const copy = api.request('POST', `${path}/duplicate`, undefined, 'POST /api/documents/{id}/duplicate')
    if (copy.status === 201) {
      const id = api.json(copy).id
      api.request('DELETE', `/api/documents/${id}`, undefined, 'DELETE /api/documents/{id}')
      api.request('DELETE', `/api/documents/${id}?permanent=1`, undefined, 'DELETE /api/documents/{id}?permanent')
    }
    await think()
  }
  sock.close()
  api.logout()
}

// ---- browser: real Chromium ---------------------------------------------

const uiErrors = new Rate('browser_ui_errors')
// Requests the page sent to another origin than the target (MOCK_EXTERNAL=1
// fails the run on any; the app's CSP already limits connect-src to 'self').
const externalRequests = new Counter('browser_external_requests')
const hostOf = (url) => ((/^[a-z]+:\/\/([^/?#]+)/i.exec(url) || [])[1] || '').toLowerCase()
const targetHost = hostOf(cfg.baseURL)
const collabVisible = new Trend('collab_visible_ms', true)

/**
 * Logs in through the UI, opens a shared document from the dashboard, types,
 * waits until a collaborator's edit (a second user on the sync socket) shows
 * in the editor, reloads (both edits stay), then opens a seed document the
 * protocol VUs write. Any failed step or console error counts as a UI error.
 */
export async function browserUser(data) {
  const it = exec.scenario.iterationInTest
  const owner = new Api(userName(data.runID, 'b', it), `browser-${it}`)
  const guest = new Api(userName(data.runID, 'c', it), `browser-${it}`)
  if (!owner.signIn(Boolean(cfg.runID)) || !guest.signIn(Boolean(cfg.runID))) {
    uiErrors.add(true, { step: 'sign-in' })
    return
  }
  const title = `Browser ${it} ${sentence(2).slice(0, -1)}`
  const doc = owner.createDocument(title)
  if (!doc) {
    uiErrors.add(true, { step: 'create' })
    return
  }
  owner.request('PUT', `/api/documents/${doc.id}/members/${guest.username}`, { role: 'editor' }, 'PUT /api/documents/{id}/members/{username}')

  const context = await browser.newContext()
  const page = await context.newPage()
  const consoleErrors = []
  page.on('console', (msg) => {
    if (msg.type() === 'error') consoleErrors.push(msg.text())
  })
  page.on('request', (req) => {
    const url = req.url()
    if (/^(https?|wss?):/i.test(url) && hostOf(url) !== targetHost) {
      externalRequests.add(1)
      console.warn(`browser: request to another origin: ${url.slice(0, 80)}`)
    }
  })
  if (owner.headers['X-Forwarded-For']) await page.setExtraHTTPHeaders({ 'X-Forwarded-For': owner.headers['X-Forwarded-For'] })
  let step = 'login'
  let guestSock = null
  try {
    await page.goto(`${cfg.baseURL}/login`)
    await page.getByLabel('Username').fill(owner.username)
    await page.getByLabel('Password').fill(cfg.password)
    await page.getByRole('button', { name: 'Log in' }).click()
    step = 'dashboard'
    await page.getByRole('heading', { name: 'Documents' }).waitFor()
    await think()

    step = 'open'
    await page.getByRole('link', { name: title }).first().click()
    const editor = page.getByRole('textbox', { name: `Text of “${title}”` })
    await editor.waitFor()
    await page.waitForFunction((sel) => document.querySelector(sel)?.getAttribute('contenteditable') === 'true', { timeout: 15_000 }, '.ProseMirror')

    step = 'type'
    await editor.click()
    const typed = sentence(8)
    await page.keyboard.type(typed, { delay: Math.round(60_000 / cfg.typingCPM) })
    await page.getByText('Saved', { exact: true }).waitFor({ timeout: 15_000 })

    step = 'collaborator'
    guestSock = new SyncSocket(guest, doc.id, { persona: 'browser' })
    await guestSock.open()
    const marker = `collab-${it}-${Math.random().toString(36).slice(2, 8)}`
    const sent = Date.now()
    if (!(await guestSock.put(guestSock.writer.paragraph(marker)))) throw new Error('collaborator update not acked')
    await page.waitForFunction((m) => document.querySelector('.ProseMirror')?.textContent.includes(m), { timeout: 15_000, polling: 50 }, marker)
    collabVisible.add(Date.now() - sent)

    // A full load of the editor (a deep link or a reload): its LCP/FCP under
    // load, and both edits must still be there.
    step = 'reload'
    await page.reload()
    await page.waitForFunction((m) => document.querySelector('.ProseMirror')?.textContent.includes(m), { timeout: 15_000 }, marker)
    const after = await page.evaluate(() => document.querySelector('.ProseMirror')?.textContent || '')
    if (!after.includes(typed)) throw new Error('typed text missing after reload')

    // A shared seed document as the protocol VUs write it: it must render.
    step = 'seed'
    await page.goto(`${cfg.baseURL}/d/${pick(data.docs).id}`)
    await page.waitForFunction(() => (document.querySelector('.ProseMirror')?.textContent || '').length > 0, { timeout: 15_000 })
    uiErrors.add(consoleErrors.length > 0, { step: consoleErrors.length > 0 ? 'console' : 'none' })
    if (consoleErrors.length > 0) console.warn(`browser: console errors: ${consoleErrors.slice(0, 3).join(' | ')}`)
    await think()
  } catch (e) {
    uiErrors.add(true, { step })
    console.warn(`browser: step ${step} failed: ${e}`)
  } finally {
    if (guestSock) guestSock.close()
    await page.close()
    await context.close()
  }
  await sleep(1000)
}

// ---- summary -------------------------------------------------------------

function metric(data, name, stat) {
  const m = data.metrics[name]
  return m && m.values && m.values[stat] !== undefined ? m.values[stat] : null
}

const fmt = (v, digits = 0) => (v === null || v === undefined ? 'n/a' : Number(v).toFixed(digits))

/** Prints the numbers for REPORT.md and writes the full summary as JSON. */
export function handleSummary(data) {
  const est = estimate(cfg)
  const lines = [
    '',
    `Tier ${cfg.tier}: ${cfg.users} users, ${fmt(cfg.arrivalPerMin, 1)} sessions/min, ` +
      `${fmt(cfg.concurrent)} concurrent (protocol) + ${cfg.browserVUs} browser VUs`,
    `Planned: ~${fmt(est.httpPerS, 1)} HTTP req/s, ~${fmt(est.updatesPerS, 1)} sync updates/s at steady state`,
    '',
    ...Object.keys(data.metrics)
      .sort()
      .filter((k) => !k.startsWith('browser_') || k.startsWith('browser_web_vital') || k === 'browser_ui_errors' || k === 'browser_external_requests')
      .map((k) => {
        const v = data.metrics[k].values
        const th = data.metrics[k].thresholds
        const failed = th && Object.values(th).some((t) => !t.ok)
        const parts = Object.entries(v).map(([s, n]) => `${s}=${typeof n === 'number' ? (Number.isInteger(n) ? n : n.toFixed(3)) : n}`)
        return `${failed ? '✗' : th ? '✓' : ' '} ${k}: ${parts.join(' ')}`
      }),
    '',
    'REPORT.md row (fill DB CPU/connections, replicas and cost from the dashboards):',
    `| ${cfg.tier} | ${cfg.users} | ${cfg.browserVUs} + ${fmt(Math.max(0, (metric(data, 'vus', 'max') ?? 0) - cfg.browserVUs))} | ` +
      `${fmt(metric(data, 'http_reqs', 'rate'), 1)} | ` +
      `${fmt(metric(data, 'http_req_duration{kind:api}', 'med') ?? metric(data, 'http_req_duration', 'med'))} / ` +
      `${fmt(metric(data, 'http_req_duration{kind:api}', 'p(95)') ?? metric(data, 'http_req_duration', 'p(95)'))} / ` +
      `${fmt(metric(data, 'http_req_duration{kind:api}', 'p(99)') ?? metric(data, 'http_req_duration', 'p(99)'))} | ` +
      `${fmt(metric(data, 'ws_ack_ms', 'p(95)'))} | ` +
      `${fmt(metric(data, 'browser_web_vital_lcp', 'p(95)'))} / ${fmt(metric(data, 'browser_web_vital_fcp', 'p(95)'))} / ` +
      `${fmt(metric(data, 'browser_web_vital_inp', 'p(95)'))} | ` +
      `${fmt((metric(data, 'http_req_failed', 'rate') ?? 0) * 100, 2)} % | | | |`,
    '',
  ]
  const out = { stdout: lines.join('\n') }
  // The plan goes with the numbers, so tools/report.mjs can label and compare runs.
  const plan = {
    tier: cfg.tier,
    users: cfg.users,
    sessionS: cfg.sessionS,
    windowS: cfg.windowS,
    rampUpS: cfg.rampUpS,
    holdS: cfg.holdS,
    arrivalPerMin: cfg.arrivalPerMin,
    concurrent: cfg.concurrent,
    browserVUs: cfg.browserVUs,
    scenarios: cfg.scenarios,
    thinkScale: cfg.thinkScale,
    mockExternal: cfg.mockExternal,
    httpPerS: est.httpPerS,
    updatesPerS: est.updatesPerS,
    joinsPerS: est.joinsPerS,
    // The segment k6 actually ran (run.sh SHARD, from its flags), not a variable.
    executionSegment: exec.test.options.executionSegment || '',
  }
  if (__ENV.SUMMARY_FILE) out[__ENV.SUMMARY_FILE] = JSON.stringify({ plan, ...data }, null, 2)
  return out
}

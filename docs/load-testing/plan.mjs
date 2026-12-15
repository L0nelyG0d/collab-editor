#!/usr/bin/env node
// Prints the plan of the load test from k6/config.js, the same code k6 runs.
//
//   node docs/load-testing/plan.mjs          Little's Law table for all tiers (README.md)
//   node docs/load-testing/plan.mjs --run    the plan of the run that TIER, BASE_URL and
//                                            the other variables describe; exits 107, as k6
//                                            does, when a value is bad or the safety switch
//                                            refuses it (run.sh calls this)
import { PERSONAS, TIER_NAMES, estimate, loadConfig } from './k6/config.js'

const n = (v, d = 0) => Number(v).toLocaleString('en-US', { minimumFractionDigits: d, maximumFractionDigits: d })

function describe(cfg) {
  const est = estimate(cfg)
  const per = PERSONAS.filter((p) => cfg.personas[p].vus > 0)
    .map((p) => `${p} ${n(cfg.personas[p].vus, 1)}`)
    .join(', ')
  return [
    `Tier ${cfg.tier} against ${cfg.baseURL}`,
    `  ${n(cfg.users)} users, sessions of ${cfg.sessionS / 60} min in a ${cfg.windowS / 60}-min peak window`,
    `  arrival rate λ = ${n(cfg.arrivalPerMin, 2)} sessions/min; concurrent L = λW = ${n(cfg.concurrent, 1)} protocol VUs (${per}) + ${cfg.browserVUs} browser VUs`,
    `  ~${n(est.httpPerS, 1)} HTTP req/s, ~${n(est.updatesPerS, 1)} sync UPDATE/s (one per ${cfg.coalesceMs} ms window of a typist), ~${n(est.joinsPerS, 2)} socket joins/s at steady state`,
    `  ramp-up ${cfg.rampUpS}s, hold ${cfg.holdS}s, ${cfg.seedDocs} shared seed documents`,
  ].join('\n')
}

if (process.argv.includes('--run')) {
  try {
    console.log(describe(loadConfig(process.env)))
  } catch (e) {
    console.error(`plan: ${e.message}`)
    // The exit code of k6 when its init stage throws: run.sh exits with the
    // same code whether Node or k6 refused the run.
    process.exit(107)
  }
} else {
  console.log(
    '| Tier | Active users | Sessions/min (λ) | Concurrent VUs (L = λW): protocol + browser | Target HTTP req/s | Target sync UPDATE/s | One UPDATE per key (`COALESCE_MS=0`, before #181) |',
  )
  console.log('|---|---:|---:|---:|---:|---:|---:|')
  for (const tier of TIER_NAMES) {
    const cfg = loadConfig({ TIER: tier, CONFIRM_COST: 'yes' })
    const est = estimate(cfg)
    const perKey = estimate(loadConfig({ TIER: tier, CONFIRM_COST: 'yes', COALESCE_MS: '0' }))
    console.log(
      `| ${tier} | ${n(cfg.users)} | ${n(cfg.arrivalPerMin, 1)} | ${n(cfg.concurrent)} + ${cfg.browserVUs} | ${n(est.httpPerS)} | ${n(est.updatesPerS)} | ${n(perKey.updatesPerS)} |`,
    )
  }
}

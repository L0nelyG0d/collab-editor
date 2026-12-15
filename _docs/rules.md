# Deployment and Infrastructure Rules

Scope: deployment, CI/CD and infrastructure work for collab-editor.
Source of truth: `_docs/final-project-requirements.md`, especially Part 3 (§3.1–3.6), and the relevant provisions of Part 2.
Read these rules together with `_docs/AGENTS.md`, `_docs/process.md` and `_docs/team/devops.md`. Escalate conflicts; do not silently override the existing workflow.

## 1. Authorization and priorities (project-specific)

- Focus on AWS deployment and CI/CD. Do not start new Render/Vercel work; preserve existing work and resources unless separately authorized.
- Use AWS ECR + EKS as the target; alternative architectures require approval. Confirm actual service availability, region, quotas and pricing before provisioning.
- Current AWS CLI context: profile `collab`, region `ap-southeast-2`. Verify identity and region before cloud work; do not use unrelated credentials.
- Local implementation, configuration, tests and GitHub issue/PR work are authorized within the assigned issue and existing process. Architectural changes require human approval.
- Use the AWS Free Plan only. Never upgrade the plan or enable features that trigger an upgrade. Check remaining credits and estimate costs before provisioning.
- Obtain approval for the initial infrastructure plan and credit budget, and for any cloud changes outside that approved scope. Never delete unrelated resources; destructive production operations require separate approval.
- Work one issue at a time with bounded retry/token budgets. Reuse repository context and relevant skills; never skip required verification to save tokens.

## 2. GitHub and verification

- Every change must start from a properly labeled GitHub Issue; keep `_docs/tasks.md` synchronized. Resolve dependencies before implementation.
- Reconcile Issue #11 with the agreed AWS scope before implementing it. Use isolated branches, linked commits/PRs, QA and code review according to `process.md`; no direct pushes to `main`.
- Use `Refs #N` until the required post-deployment verification is complete; close issues according to the existing QA lifecycle.
- PRs must include issue linkage, spec changes, test reports, E2E evidence and security scan summaries, as applicable.
- Maintain versioned specs, ADRs and OpenAPI 3.1 as the contract. CI must detect contract drift and run applicable lint, typecheck, unit, integration, contract and E2E checks.
- Hard deadline: 17 December 2026, 23:59. Late commits do not count. Never fabricate tests, deployments or grading evidence.

## 3. Domain, TLS and edge (§3.1–3.3)

- Use a real registered domain. The course asks for a Kazakhstan domain (`.kz`), but the instructor allowed `.com` (2026-12-14); with `.kz`, verify DNS/hosting compliance before choosing the hosting and edge architecture.
- Separate production app, `api`, `dev` and protected `obs`/`grafana` hostnames. Configure SPF, DKIM and DMARC if sending transactional email.
- Automate TLS for all hostnames, enforce HTTPS redirects, TLS 1.2/1.3 and HSTS; verify certificate renewal and SSL Labs A/A+ (`docs/infra/tls-proof.png`).
- Use a maintained production ingress/reverse proxy with host/path routing, per-IP and per-route rate limits, body size caps, HSTS, X-Content-Type-Options, X-Frame-Options, CSP, compression and WebSocket/SSE passthrough as applicable.
- Preserve same-origin cookies, CSRF, Origin validation and WebSocket security; trust forwarding headers only from verified proxies.

## 4. Containers and orchestration (§3.4)

- Use hardened multi-stage Dockerfiles, minimal pinned images, non-root runtime and `.dockerignore`. Scan images with Trivy or Grype in CI; block critical CVEs.
- Use Helm or Kustomize with strictly separated DEV/PROD namespaces or clusters. Configure startup, liveness and readiness probes on every service, CPU/memory requests and limits, HPA and PDB.
- Preserve the existing Go + React single-image deployment unless an architectural change is approved.
- Current collaboration rooms and rate limits are process-local. Do not enable multiple replicas until cross-pod collaboration, authorization changes and shared rate limiting are verified. Track this as a separate issue; a temporary single replica is not proof of final HPA compliance.

## 5. IaC, CI/CD and secrets (§3.6, §2.3–2.4)

- Provision all cloud infrastructure (network, cluster, registry, DB, IAM, DNS/TLS) via Terraform/OpenTofu/Pulumi under `infra/`. Use protected encrypted remote state, locking, and PR plan previews. Do not log secret values or expose state.
- GitHub Actions + Helm/ArgoCD/Flux: deploy verified immutable images to DEV automatically, integrate the mobile-triggered orchestrator handoff, and require human approval for PROD promotion.
- Use rolling/canary/blue-green releases and automatic rollback for failed readiness or post-deploy error spikes. Verify deployed commit SHA and real application behavior.
- Use GitHub Actions OIDC with least-privilege environment-scoped roles; no long-lived cloud access keys. Store secrets in approved secret stores. Never commit `.env`, credentials or secrets; scan full Git history and images. Commit sanitized `.env.example` only.
- Use managed PostgreSQL with connection pooling, Redis/async queue to decouple heavy workloads, automated daily backups and a verified restore drill. Run forward-only, zero-downtime migrations as a pre-deploy job.

## 6. Observability and reliability (§3.5–3.6, §2.4)

- Use OpenTelemetry for traces, metrics and logs via ADOT or an approved equivalent collector/backend. Propagate trace IDs across ingress, API, DB, Redis/queue and external APIs.
- Correlate structured JSON logs with trace_id and user_id without leaking PII or secrets. Provide live RED and USE dashboards.
- Configure outage, elevated 5xx and p95 SLO phone alerts; attach AI On-Call Responder diagnostics (suspected cause, endpoint, recent deploy diff, recommended fix/rollback) using strictly read-only access.
- Run at least two controlled failure scenarios; prove graceful degradation/self-healing, phone alerts in under two minutes and accurate AI diagnostics. Produce a real blameless postmortem and runbooks for five failure modes.
- Implement WAF/DDoS mitigation and billing budget alerts. Alerts are not spending caps. Document idle versus peak load-test monthly costs and spot/preemptible options.

## 7. Load testing and agent skills (§2.2, §2.6)

- Build a separate configurable browser + protocol simulation suite for 1K, 5K, 10K, 25K, 50K, 75K and 100K target users; no health-only benchmarks.
- Parameterize ramp-up, arrival rate and weighted personas; use realistic auth, dynamic payloads, think times and Little's Law mapping to concurrent VUs/RPS. At high tiers combine real Chromium users with protocol VUs; mock metered APIs and approve load-test costs.
- Report all tiers: target users, browser/protocol VUs, achieved RPS, p50/p95/p99, frontend web vitals, errors, DB CPU/connections, pod replicas and costs. Preserve OTel graphs and bottleneck fixes with before/after evidence.
- Use relevant reviewed skills; contribute to the team's requirement of 10+ GitHub skills and 2–3 custom skills. Record sources and real usage in `docs/agents/SKILLS_INVENTORY.md`. Consult local Course Foundation notes and original sources as needed.

## 8. Required evidence and completion

- Maintain `README.md` (verified PROD/DEV URLs, architecture, quickstart), `infra/`, deployment manifests and `_docs/deploy.md` (setup, rollback, troubleshooting).
- Maintain `docs/infra/tls-proof.png`, OTel dashboard/alert evidence, `backup-restore-drill.md`, `RUNBOOKS.md`, `postmortem-01.md`, `finops.md`, and `docs/load-testing/REPORT.md`.
- Preserve deployment/orchestrator evidence for `presentation/dev-info.md` and infrastructure evidence for `presentation/infra-info.md` (max three pages each).
- Live-check home, deep links, health, register/login/logout, document create/edit/reload, persistence, two-user collaboration, reconnect and security behavior. Record actual results and deployed SHA.
- A task is done only when its acceptance criteria, relevant checks, QA/review, documentation and required live verification pass. Report unverified requirements and blockers explicitly; do not claim final compliance from configuration alone.

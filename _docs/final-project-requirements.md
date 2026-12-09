# Final Team Project Requirements: AI-Native Production Engineering

> **Team Size:** Maximum **4 students** (**4 students strongly preferred**). Solo projects are not permitted; teams of 3 require instructor approval.
>
> **Deadline:** **17 December, 23:59** (hard cutoff — an automated agent will audit commit timestamps; **commits after the deadline will not count**).
>
> **Mandatory GitHub Issue Policy:** **Everything must be done through properly tagged/labeled GitHub Issues.** No properly tagged GitHub Issue for a change = **does not count**.
>
> **Submission:** Upload a **`.txt` file** containing your **public GitHub repository link** to Moodle (**do NOT paste the link in the Moodle comments section**). The repo must include all source code and every deliverable below (**strictly zero `.env` files or secrets**).
>
> **Mission:** Go from raw market signal to a **validated, AI-native, load-tested, production-grade full-stack application** running on a real `.kz` domain with Kubernetes, OpenTelemetry observability, and mobile-triggered autonomous feature delivery.

---

## Course Foundation

This capstone synthesizes the complete **AI-Native Software Engineering** lifecycle covered in the course:

1. [AI-Native Development: Specifications, Loop and Graph Engineering](https://aishippingblog.com/p/ai-native-development-specifications)
2. [Build and Ship a Full-Stack App with AI Coding Assistants](https://aishippingblog.com/p/build-and-ship-a-full-stack-app-with)
3. [Deploy a Full-Stack App with AI Coding Assistants](https://aishippingblog.com/p/deploy-a-full-stack-app-with-ai-coding)
4. [DevOps and Observability for an AI-Built App](https://aishippingblog.com/p/devops-and-observability-for-an-ai)
5. [Coding Agent Building Blocks: Reusable Skills and Specialized Subagents](https://aishippingblog.com/p/coding-agent-building-blocks-reusable)

### Recommended 4-Person Team Structure

Every member must contribute to AI-native workflows and commits, but clear primary ownership prevents bottlenecks:

| Role | Primary Ownership |
| :--- | :--- |
| **Product & Growth Lead** | Idea validation (`gstack`), *Mom Test* CusDev interviews, pricing/sales experiments, analytics, fast user-feedback loops |
| **AI & Agent Systems Engineer** | Orchestrator & graph-engineered agent loop, GitHub & custom skills, mobile voice/text-to-dev pipeline, AI On-Call Responder |
| **Full-Stack & API Lead** | Spec & OpenAPI contract, backend/frontend architecture, 3+ external API integrations, test pyramid & QA automation |
| **Platform, SRE & Load Lead** | `.kz` domain, HTTPS/Reverse Proxy, ECR+EKS (or equivalent), OTel observability, IaC, 1K–100K user load-simulation suite |

---

# Part 1: Product — Validation, Market Proof & Fast Iteration

In the era of AI, writing code is cheap—**building something nobody wants or will pay for is the #1 failure mode.** You are prohibited from jumping straight into code without documented evidence of real market demand.

## 1.1 Product Selection: Two Tracks

Choose **one** of the following tracks:

### Track A (Preferred): Verified Revenue Product from TrustMRR
Pick a real, verified revenue-generating startup from **[TrustMRR](https://trustmrr.com)** (which verifies MRR directly via payment gateways like Stripe, Lemon Squeezy, Paddle, and Polar).
* **Your goal is NOT a blind clone.** Analyze its pricing, positioning, customer complaints (1–3 star reviews, Reddit/X/G2), and missing workflows.
* Build either:
  * A **sharper verticalized competitor** for a specific underserved niche,
  * A **localized Kazakhstan / CIS edition** adapted to local workflows, languages, and payment habits, or
  * An **AI-native reimagination** that eliminates manual friction the incumbent still suffers from.

### Track B: High-Scale Proven Application (1M+ Users)
If not selecting from TrustMRR, select **one** complex, proven product category from the list below (all established platforms with **1M+ users**) and build a **production-grade, deep vertical slice or AI-native challenger** (not a toy CRUD clone—you must tackle the core domain complexity listed):

| # | Reference App (1M+ Users) | Domain | Core Complexity You Must Tackle |
| :--- | :--- | :--- | :--- |
| 1 | **Notion** | Collaborative Workspace | Block-based document model, relational databases/views, granular RBAC permissions, real-time sync |
| 2 | **Linear** | Engineering Issue Tracker | Keyboard-first high-speed UX, state machines/cycles/triage, GitHub webhooks, optimistic UI sync |
| 3 | **Figma / FigJam** | Multiplayer Visual Canvas | Real-time multiplayer cursors & collaboration (WebSockets/CRDT), version history, threaded comments |
| 4 | **Calendly** | Scheduling Infrastructure | Timezone math, multi-calendar conflict detection, team round-robin routing, booking webhooks & payments |
| 5 | **Loom** | Async Video Messaging | Chunked video uploads, async transcoding pipeline, AI transcription/chapters, view analytics |
| 6 | **Duolingo** | Adaptive Learning Engine | Spaced-repetition scheduling, streaks/leaderboards under high concurrency, speech/exercise grading |
| 7 | **Splitwise** | Group Expense Ledger | Multi-currency double-entry ledger, debt-simplification graph algorithm, OCR receipt parsing, settlement flows |
| 8 | **Strava** | Fitness & Social Telemetry | GPS/GPX ingestion, geospatial route/segment leaderboards, social activity feed, wearable API sync |
| 9 | **Typeform** | Logic-Driven Forms & Funnels | Dynamic branching/conditional logic engine, partial-response capture, webhook fan-out, drop-off analytics |
| 10 | **Canva** | Design & Asset Studio | Template editor, asset library, background export/rendering workers, team brand kits & sharing |
| 11 | **Todoist / TickTick** | Smart Task & Time OS | Natural-language date/task parsing, complex recurrence rules, calendar sync, push reminders |
| 12 | **Airbnb** | Two-Sided Marketplace | Geospatial search, availability calendar locking (no double-bookings), dynamic pricing, escrow/review state machine |
| 13 | **Skyscanner / Booking** | Travel & Inventory Aggregator | Multi-provider API aggregation, aggressive caching, price-drop alerts, faceted search under heavy read load |
| 14 | **Substack / Beehiiv** | Creator Publishing & Newsletters | Bulk email delivery pipelines, paywalls & paid subscriptions, referral growth loops, open/click analytics |
| 15 | **Discord / Slack** | Real-Time Team Messaging | Channels/threads, live presence, WebSocket fan-out, full-text search, RBAC, bot & webhook API |
| 16 | **Revolut / YNAB** | Personal Finance & Budgeting | Multi-currency ledger, automated transaction categorization, budgeting rules, anomaly/spend alerts |
| 17 | **Shopify** | Multi-Tenant Commerce Engine | Custom merchant storefronts, inventory reservation locks, cart/checkout state, order fulfillment & webhooks |
| 18 | **Airtable** | Spreadsheet-Database Hybrid | Dynamic user-defined schemas, grid/kanban/calendar views, computed formulas, trigger-action automations |
| 19 | **Linktree / Stan Store** | Creator Commerce Hub | Ultra-fast cached public profile pages, digital product checkout, booking, email capture, click attribution |
| 20 | **Perplexity / NotebookLM** | Source-Grounded AI Research | Multi-format document ingestion, hybrid search/RAG pipeline, inline verifiable citations, shared notebooks |

---

## 1.2 AI-Assisted Product Validation (`gstack`)

You **must** use structured product-validation agent skills such as **[`garrytan/gstack`](https://github.com/garrytan/gstack)** (or an equivalent spec-review skill suite) *before* writing application code:

* Run `/office-hours` to pressure-test your wedge, target user, and problem framing.
* Run `/plan-ceo-review` to eliminate bloated scope and identify the core "10-star" workflow.
* Run `/plan-design-review` and `/plan-eng-review` to surface UX friction, data flows, and failure modes up front.
* **Required Repo Artifacts:** Commit all generated outputs (e.g., `docs/product/office-hours.md`, `docs/product/ceo-review.md`, `docs/product/design-review.md`, `docs/product/eng-review.md`) and show what you **cut or changed** based on the pushback.

## 1.3 Real Customer Development (*The Mom Test*)

Conduct real Customer Development interviews following Rob Fitzpatrick's ***The Mom Test***:

* **Minimum Quota:** At least **15 real target-user interviews** (classmates, friends, and family who are not genuine ICP users **do not count**).
* **Strict *Mom Test* Rules:**
  * Talk about *their* life, workflow, and past behavior—never pitch your app first.
  * Ask about specific past events (*"Walk me through the last time you dealt with X. How much time/money did it cost you?"*) instead of hypotheticals (*"Would you use/pay for an app that does Y?"* is **banned**).
  * Seek **real commitment and advancement** (time on a follow-up call, introduction to a colleague/boss, signing a pilot agreement, or a pre-payment deposit)—compliments are treated as zero signal.
* **Required Repo Artifacts:**
  * `docs/product/cusdev-script.md` (your non-leading interview guide).
  * `docs/product/cusdev-log.md` (anonymized structured notes/transcripts from all ≥ 15 interviews: persona, quotes, existing workaround, current spend, commitment obtained).
  * `docs/product/cusdev-synthesis.md` (top 3 validated pains, invalidated assumptions, and explicit spec changes triggered by interviews).

## 1.4 Proving Problem Existence & Willingness to Pay in the Era of AI

Because AI makes generating a generic MVP trivial, you must prove **demand and willingness to pay** using at least **3 of the following AI-era validation methods**:

1. **The "Anti-Wrapper / Kill-the-Prompt" Test:** Write a documented proof demonstrating why a user cannot simply replicate your core value by pasting a prompt into ChatGPT/Claude in 30 seconds (e.g., persistent workflow state, proprietary/local data integration, multi-player coordination, real-time triggers, compliance, or external system actions).
2. **Smoke Test / Fake-Door Landing Page with Real Friction:** Launch a live landing page with clear pricing tiers and measure **high-intent actions**—not just email signups (e.g., "Reserve Early Access" checkout intent clicks, paid pilot deposit, or booked 15-minute onboarding calls).
3. **Concierge / Wizard-of-Oz Pilot:** Manually deliver the product outcome to **5 real users** (using scripts, spreadsheets, Telegram/WhatsApp, or AI assistants behind the scenes) *before* automating it in code. Document what broke and what users actually valued.
4. **AI-Powered Market Pain Mining:** Systematically scrape/collect and analyze **100+ real user complaints** (1–3 star reviews from G2, App Store, 2GIS, Reddit, Trustpilot, or niche Telegram chats) for your chosen TrustMRR/1M+ competitor to quantify recurring unmet needs.
5. **Paid Micro-Distribution or Cold Outreach Experiment:** Run either a micro ad test (\$20–\$50) or **100 targeted cold DMs/emails** to your ICP; report open/reply rate, landing-page CTR, and conversion to demo/signup.
6. **Pre-Launch Pricing & Payment Proof:** Secure at least **3 Letters of Intent (LOIs)**, paid beta deposits (e.g., via Stripe/Kaspi/Polar test-to-live flow), or active weekly design-partner commitments.

## 1.5 Product Challenges: Ideation → Validation → V1 → Sales → Scaling → Fast Iteration

To push beyond an academic prototype into a real venture, every team must complete these lifecycle challenges:

* **Ideation — Competitive Teardown & Kill Gate:** Benchmark 3 real competitors (pricing, onboarding friction, retention hooks, unit economics). Define explicit **Kill/Pivot Criteria** up front; if CusDev invalidates your initial idea, you *must* pivot and document why.
* **First Version (V1) — 7-Day Walking Skeleton:** Ship a ruthlessly scoped, end-to-end live V1 to real users early (not on the final night). Every feature in V1 must trace directly to a validated CusDev pain point.
* **Sales & Real Acquisition:** Onboard at least **20 real external users** outside the course (or **5 active B2B/prosumer pilot teams**). Instrument a real acquisition-to-activation funnel (UTM links → Landing Page → Signup → Core "Aha!" Action → Day-7 Retention).
* **Scaling & Unit Economics:** Compute real **Unit Economics** (`docs/product/unit-economics.md`): LLM token + external API + cloud infra cost per active user at 1K, 10K, and 100K users vs. target ARPU, gross margin, and CAC payback. Build at least **one built-in growth loop** (e.g., shareable public artifacts, referral invites, or programmatic SEO pages).
* **Fast Iteration Loop (< 24h Feedback-to-Ship SLA):** Demonstrate at least **3 complete post-launch iteration cycles** where real user feedback (or analytics drop-off) is captured → validated → turned into a spec → shipped via your AI-native pipeline → announced back to users in a public `CHANGELOG.md` within **24 hours**.

---

# Part 2: Development — Pushing AI-Native Engineering to the Edge

Manual "vibe coding" is strictly unacceptable. Your codebase, agent harness, skills, and automated verification loops will be graded just as heavily as the running product.

## 2.1 Strict AI-Native Development Flow

Follow the full 4-pillar architecture from the course:

1. **Specification-Driven Development:**
   * Maintain versioned specs in `docs/specs/` (`PRD.md`, `ARCHITECTURE.md`, `DATA_MODEL.md`, acceptance criteria).
   * Maintain an **OpenAPI 3.1 contract** (`openapi.yaml`) as the **single source of truth** between backend and frontend (auto-generated typed clients/validators; CI fails on schema drift).
2. **Context Engineering:**
   * Maintain a clean, durable repository harness (`AGENTS.md` / `CLAUDE.md`, coding conventions, folder boundaries, exact build/lint/test commands, Architecture Decision Records in `docs/adr/`).
3. **Loop Engineering:**
   * Every automated coding task runs in a bounded, self-verifying loop: **Clear Goal → Implementation → Automated Proof (lint, typecheck, unit, integration, contract, E2E) → Guardrails → Hard Token/Iteration Budget**.
4. **Graph Engineering:**
   * Replace ad-hoc single-prompt sessions with an explicit multi-agent execution graph (defined below).

## 2.2 Skills Ecosystem (10+ GitHub Skills + 2–3 Custom Skills)

* **At Least 10 Open-Source Skills from GitHub:**
  * Install, configure, and actively use **at least 10 reusable `SKILL.md` skills** sourced from GitHub (e.g., `garrytan/gstack` skills, Playwright/browser QA skills, security/OWASP audit skills, OpenAPI/FastAPI/Next.js skills, Kubernetes/Terraform/OpenTelemetry skills, k6/load-testing skills, etc.).
  * Maintain `docs/agents/SKILLS_INVENTORY.md` listing each skill's source URL, purpose, and **evidence of real usage** (PRs, logs, or generated artifacts).
* **At Least 2–3 Custom Skills Built by Your Team:**
  * Author **2–3 original, high-leverage `SKILL.md` packages** stored in `.agents/skills/` (or `.claude/skills/`) tailored specifically to your product and stack—complete with clear trigger rules, step-by-step workflows, checklists, and helper scripts.
  * *Examples:* a Domain-Invariants Reviewer skill (checks financial/booking double-entry rules), an OpenAPI-to-Frontend Contract Drift Auditor, an OTel Incident Triage skill, or a Load-Test Bottleneck Analyzer skill.

## 2.3 Fully Managed Orchestrator & Graph-Engineered Agent Loop

Build a **fully managed, state-persisted multi-agent orchestrator** (e.g., LangGraph, Temporal, Mastra, or a custom deterministic state-graph runner invoking headless CLI agents like Claude Code / Codex / OpenCode in isolated git worktrees/sandboxes).

Your agent graph **must** include explicit nodes, conditional edges, retry budgets, and persisted run logs:

```mermaid
flowchart LR
    Intake["1. Intake & Necessity Validator"] -->|Rejected / Clarify| UserReply["Ask / Push Back"]
    Intake -->|Approved| PM["2. PM & Spec Agent"]
    PM --> EngRev["3. Architect / Eng Review"]
    EngRev --> Dev["4. Dev Agent (Isolated Branch Loop)"]
    Dev --> QA["5. QA & Security Agent (Tests + E2E)"]
    QA -->|Fail & Budget Left| Dev
    QA -->|Budget Exhausted| Escalate["Escalate to Human"]
    QA -->|All Checks Pass| DeployDev["6. Auto-Deploy to DEV + PR Evidence"]
    DeployDev -->|Human Approval Gate| DeployProd["7. Promote to PROD"]
```

* **Mandatory Orchestrator Guarantees:**
  * Durable run state & execution trace per task (stage timings, pass/fail transitions, token count, and dollar cost).
  * Hard budget limits (max retries, max tokens/cost per run) to prevent runaway loops.
  * Isolated execution (separate git branch/worktree or ephemeral container; zero direct pushes to `main`).
  * **GitHub Issue Traceability & Tagging:** Every task (including phone voice/text triggers) must start from or automatically create a **properly labeled/tagged GitHub Issue** (e.g., `product`, `spec`, `feature`, `bug`, `ai-agent`, `skills`, `e2e-test`, `integration-test`, `load-test`, `infra`, `security`, `phone-triggered`, etc. — not limited to these tags), and its PR/commits must reference it (`Closes #<issue-number>`). **No properly tagged GitHub Issue for a change = does not count.**
  * Evidence-rich PRs (linked GitHub Issue, spec diff, test report, E2E screenshots/traces, and security scan summary).

## 2.4 Mobile Feature Delivery (Text & Voice) + Production Phone Alerts

Push AI-native workflows to real-world operations by connecting your phone directly to your engineering graph and production monitors:

* **Phone-to-Dev Feature Pipeline (Text OR Voice):**
  * Send a feature request or bug fix from your phone via **text or voice message** (e.g., Telegram Bot, WhatsApp, or Slack mobile + Speech-to-Text via Whisper/Deepgram/Gemini).
  * The message triggers your **managed orchestrator** and autonomously runs through **every cycle**:
    1. **Necessity Validation:** Challenges low-value/out-of-scope ideas or asks clarifying questions directly in chat before spending dev tokens.
    2. **PM:** Drafts/updates the feature spec and acceptance criteria.
    3. **Dev:** Implements backend, frontend, and migrations in a clean branch.
    4. **QA:** Runs unit, integration, OpenAPI contract, and headless browser E2E tests.
    5. **Deploy to `dev`:** Automatically deploys the verified build to `dev.<yourdomain>.kz` and replies to your phone with the live preview URL, PR link, test summary, and token/cost report.
  * *Verification Requirement:* Preserve the full orchestrator run logs, linked `phone-triggered` GitHub Issue, merged/deployed PR link, and phone chat screenshots in `presentation/dev-info.md` for instructor grading and Q&A verification.
* **Production Outage & SLO Phone Alerts + AI On-Call Responder:**
  * If `prod` goes down, returns elevated 5xx rates, or breaches p95 latency SLOs, immediately push an alert to the team's phones (Telegram / Slack / PagerDuty / Opsgenie).
  * Wire an **AI-Assisted On-Call Responder** (per Course Part 4): using **strictly read-only** access to OTel logs, traces, metrics, and recent Git deploys, it attaches an automated diagnostic evidence packet (suspected root cause, affected endpoint, recent commit diff, and recommended rollback/fix) directly to the phone alert.

## 2.5 External API Integrations (Minimum 3)

Integrate **at least 3 real, non-trivial external APIs** central to your product value (trivial static APIs such as quote/weather demos do not qualify).
* *Examples:* Payments (Stripe / Kaspi / Polar / Lemon Squeezy), AI/Speech/Vision (Gemini / OpenAI / Deepgram / ElevenLabs), Auth/Identity (Google OAuth / Clerk / Auth0), Messaging (Telegram Bot API / Resend / Twilio), Geo/Maps (2GIS / Google Maps / Mapbox), Calendar/Storage/Search (Google Calendar / S3 / Algolia).
* **Required Engineering Standards:**
  * Explicit timeouts, retries with exponential backoff + jitter, and circuit breakers / graceful degradation when a third-party API fails.
  * Webhook signature verification and idempotency keys (where applicable).
  * Deterministic mocks/contract tests in CI so tests never depend on flaky live third-party networks.

## 2.6 Progressive Load Testing (1K → 100K Users) & Real User-Interaction Simulation Loop

You must stress-test your deployed system across **7 progressive load tiers**:

> **1,000 → 5,000 → 10,000 → 25,000 → 50,000 → 75,000 → 100,000 users**

* **Separate Real User-Interaction Simulation Loop (Mandatory & Configurable by Load):**
  * Benchmarking `GET /health` is **strictly forbidden**.
  * Build a **separate, configurable user-simulation suite** that combines **real browser/UI user interaction simulation** (clicking, typing, navigating, submitting forms, executing frontend JS, and measuring Core Web Vitals under load) with scalable API/protocol traffic across all 7 load tiers:
    * **Real User Interaction Repos & Agent Skills:** Leverage open-source GitHub repositories and agent skills built for configurable browser/user load simulation — such as **[Grafana `k6/browser`](https://grafana.com/docs/k6/latest/using-k6-browser/)** + **[`grafana/xk6-subcommand-agent`](https://github.com/grafana/xk6-subcommand-agent)** (native `SKILL.md` workflow to generate and scale Playwright user flows into `k6/browser` load scripts), **[`artilleryio/artillery-engine-playwright`](https://github.com/artilleryio/artillery-engine-playwright)**, or distributed **Locust / Playwright** hybrid runners.
    * **Configurable Load Parameters:** Your simulator must be parameterized by target user tier (`1K`, `5K`, `10K`, `25K`, `50K`, `75K`, `100K`), ramp-up duration, arrival rate, and weighted user personas (e.g., 60% browsers/readers, 25% active creators/mutators, 10% search/filter power users, 5% webhook/async heavy workflows).
    * **Hybrid Execution for High Scale:** Run real headless Chromium interaction users simultaneously alongside protocol-level virtual users at higher tiers (25K–100K) so you capture both **frontend degradation (LCP, INP, UI errors)** and **backend/DB saturation** without prohibitive load-generator hardware costs.
    * **Realistic State & Cost Safety:** Use real auth tokens, dynamic payloads, realistic think times, documented Little's Law math (Active Users → Concurrent VUs → Target RPS), and sandbox/mock switches for metered external APIs so you don't incur runaway third-party bills or violate ToS.
* **Required Load-Testing Deliverable (`docs/load-testing/REPORT.md`):**
  * Metrics table for **all 7 tiers**: Target Users, Concurrent VUs (Browser + Protocol), Achieved RPS, API p50/p95/p99 latency, Frontend Core Web Vitals (LCP/FCP under load), Error Rate %, DB CPU/Connections, Pod Replica Count (HPA), and Cost Estimate.
  * Screenshots/exports from your OpenTelemetry dashboards showing system behavior under load.
  * **Bottleneck & Tuning Log:** Identify the exact bottlenecks discovered (e.g., N+1 queries, missing DB indexes, PgBouncer connection exhaustion, uncached hot reads, synchronous external API blocking, frontend bundle/render stalls), prove the architectural fixes you applied, and show before/after graphs!

## 2.7 Advanced AI-Native Development Challenges (Push to the Edge)

To earn top marks, push your engineering system beyond the baseline with these production-grade AI-native practices:

* **Zero-Drift Contract Gates:** CI automatically rejects PRs if OpenAPI specs, frontend types, DB migrations, or acceptance tests fall out of sync.
* **Adversarial "Red-Team" QA Subagent:** Add a specialized security/chaos subagent that actively probes every PR for IDOR/broken auth, SQLi/XSS, race conditions, rate-limit bypass, and broken business invariants.
* **TDD Bug-to-Regression Loop:** When a bug is reported (from phone or prod alerts), the agent loop must first write a **reproducing failing test**, verify it fails, implement the fix, and verify green before opening the PR.
* **AI Agent FinOps Dashboard:** Track token usage, retry loops, failure rates, and **average dollar cost per shipped feature (`$/feature`)** across your orchestrator runs.
* **Anti-Slop Quality Gates:** Automated static analysis (linting, strict typing, dead-code detection, secret scanning via Gitleaks, SAST via Semgrep/CodeQL, and cyclomatic complexity ceilings) enforced before any agent PR can merge.
* **Deterministic Evals (Required if your product has AI features):** Maintain a golden test dataset and run automated evals (accuracy, citation grounding, latency, hallucination checks) in CI before promoting prompt/model changes.

---

# Part 3: Infrastructure — Production-Grade Cloud & SRE

Your application must run on real, internet-facing production infrastructure engineered to survive traffic spikes, container failures, and security probes—not a hobby PaaS one-click deploy.

## 3.1 Kazakhstan Domain (`.kz`)

* Purchase and register a real **Kazakhstan domain** (`.kz`, `.com.kz`, etc.) through an accredited registrar (e.g., PS.kz, Hoster.kz, KazNIC).
* Configure clean DNS architecture with environment and service separation:
  * `yourdomain.kz` / `app.yourdomain.kz` — Production frontend
  * `api.yourdomain.kz` — Production API
  * `dev.yourdomain.kz` — Autonomous mobile-deployed Dev/Staging environment
  * `obs.yourdomain.kz` (or `grafana.yourdomain.kz`) — Protected Observability portal
* Configure `SPF`, `DKIM`, and `DMARC` DNS records if your app sends transactional emails.
* *(Practical Note: Be aware of `.kz` DNS/hosting compliance policies when configuring authoritative DNS and edge routing so your domain resolves reliably globally and locally.)*

## 3.2 HTTPS Certificate (TLS Everywhere)

* Automated TLS certificates across **all** subdomains (e.g., Let's Encrypt via Kubernetes `cert-manager`, AWS ACM, or Caddy/Cloudflare Full Strict).
* Mandatory HTTP → HTTPS redirects, TLS 1.2/1.3 only, HSTS enabled, automatic renewal verified, and an **A or A+ rating** on SSL Labs (`docs/infra/tls-proof.png`).

## 3.3 Reverse Proxy / Ingress Layer

* Deploy a production Reverse Proxy / Kubernetes Ingress or Gateway layer (e.g., **NGINX Ingress Controller**, **Traefik**, **Envoy / Gateway API**, **Caddy**, or **AWS ALB + NGINX**).
* Must enforce:
  * Host/path-based routing across `prod`, `dev`, and `api`.
  * Per-IP and per-route rate limiting & request body size caps.
  * Security headers (`Strict-Transport-Security`, `X-Content-Type-Options`, `X-Frame-Options`, `Content-Security-Policy`).
  * Gzip/Brotli compression and WebSocket/SSE pass-through (if applicable).

## 3.4 Container Registry & Orchestration: AWS ECR + EKS (or Approved Equivalent)

* **Primary Target:** **AWS ECR** (Elastic Container Registry) + **AWS EKS** (Elastic Kubernetes Service).
* **Approved Production Equivalents:**
  * GCP Artifact Registry + **GKE**
  * Azure ACR + **AKS**
  * DigitalOcean Container Registry + **DOKS**, Hetzner + **k3s/Talos**, Yandex Cloud Container Registry + **Managed Kubernetes**, or AWS ECR + **ECS Fargate** (only if full autoscaling, service discovery, and sidecar/collector telemetry are implemented).
* **Mandatory Container & Cluster Standards:**
  * Multi-stage, hardened Dockerfiles (minimal base image, non-root user, pinned tags/digests, `.dockerignore`).
  * Container image vulnerability scanning in CI (**Trivy** or **Grype**; block critical CVEs).
  * Kubernetes manifests via **Helm** or **Kustomize** with strict separation of `dev` and `prod` namespaces (or clusters).
  * `livenessProbe`, `readinessProbe`, and `startupProbe` configured on every service.
  * Explicit CPU/memory `requests` & `limits`, **Horizontal Pod Autoscaler (HPA)**, and **Pod Disruption Budgets (PDB)**.

## 3.5 Observability: AWS Managed OpenTelemetry (ADOT) + Collector (or Equivalent)

Instrument the entire stack with **OpenTelemetry** for unified **Traces, Metrics, and Logs**:

* **Primary Target:** **AWS Distro for OpenTelemetry (ADOT) Collector** exporting to Amazon Managed Prometheus, Amazon Managed Grafana, and AWS X-Ray / CloudWatch.
* **Approved Equivalents:** OpenTelemetry Collector → **Grafana LGTM Stack** (Loki + Grafana + Tempo + Prometheus/Mimir), **SigNoz**, **Honeycomb**, or **Grafana Cloud**.
* **Mandatory Observability Proof:**
  * End-to-end distributed `trace_id` propagation from Reverse Proxy → API → Database queries → Redis/Queue → External API calls.
  * Structured JSON logs correlated with `trace_id` and `user_id` (zero PII/secrets leaked in logs!).
  * Live **RED** (Rate, Errors, Duration) and **USE** (Utilization, Saturation, Errors) dashboards.
  * Automated SLO alert rules wired directly to your **phone alerting channel** and **AI On-Call Responder**.

## 3.6 Real-World Production Infrastructure Challenges

Push your infrastructure to real-world startup/enterprise standards with the following production requirements:

* **Infrastructure as Code (Zero ClickOps):** Provision 100% of cloud infrastructure (VPC, cluster, registry, DB, IAM, DNS/TLS) using **Terraform / OpenTofu / Pulumi** stored in `infra/` with remote state locking and `plan` previews on PRs.
* **Zero-Downtime CI/CD & Safe Rollbacks:** Automated pipelines (GitHub Actions + ArgoCD/Flux or Helm) supporting rolling/canary/blue-green deploys with **automatic rollback** on failed readiness probes or post-deploy error spikes.
* **Production Data Layer Hardening:**
  * Managed PostgreSQL (RDS / Cloud SQL / CloudNativePG) with **connection pooling** (PgBouncer / RDS Proxy—essential for 10K–100K load!).
  * **Redis / Async Queue** (BullMQ, Celery, Temporal, or SQS) to decouple heavy/external workloads from HTTP request threads.
  * Automated daily backups + **documented restore drill** proving you can recover data cleanly (`docs/infra/backup-restore-drill.md`).
  * Forward-only, zero-downtime DB migrations run safely as a pre-deploy job.
* **Secrets & Supply-Chain Security:**
  * Zero hardcoded secrets in Git or Docker images. Use **AWS Secrets Manager / External Secrets Operator / Sealed Secrets / Vault**.
  * Keyless CI/CD cloud authentication using **GitHub Actions OIDC** (no long-lived static AWS access keys!).
* **Chaos Engineering & Live Game Day Drill:**
  * Intentionally trigger at least **2 controlled failure scenarios** before defense (e.g., kill a production pod, inject external API 503s, or saturate DB connections).
  * Prove: (1) graceful degradation / self-healing, (2) phone alert fires in **< 2 minutes**, and (3) AI On-Call Responder delivers an accurate diagnostic summary.
  * Write at least **1 real blameless Postmortem** (`docs/infra/postmortem-01.md`) and **Runbooks** (`docs/infra/RUNBOOKS.md`) for your top 5 failure modes.
* **Edge Protection & Cloud FinOps:**
  * WAF / DDoS mitigation (e.g., Cloudflare Proxy or AWS WAF) + billing budget alerts to prevent surprise cloud bills.
  * Provide a **Monthly Cloud Cost Breakdown** (`docs/infra/finops.md`) comparing idle baseline cost vs. peak load-test cost, including spot/preemptible optimization strategies.

---

# Submission, Live Defense & Evaluation Rubric

## Submission Rules, GitHub Issue Policy & Hard Deadline

* **Hard Deadline:** **17 December, 23:59**.
* **Automated Agent Commit Audit:** An automated grading agent will verify your repository's commit history, timestamps, PRs, and GitHub Issues. **Any commits made after 17 December, 23:59 will NOT count** toward evaluation.
* **Strict GitHub Issue Rule (No Properly Tagged Issue = No Count):**
  * **Every change in the project must be executed through a properly tagged/labeled GitHub Issue** (e.g., labels by area and type such as `product`, `spec`, `feature`, `bug`, `ai-agent`, `skills`, `e2e-test`, `integration-test`, `load-test`, `infra`, `security`, `phone-triggered`, etc. — not limited to these tags).
  * Every Pull Request and commit series must be linked to its GitHub Issue (e.g., `Closes #12`, `Refs #12`).
  * **No properly tagged GitHub Issue for the change → the change does not count.**
* **Public GitHub Repository Link (Submit as `.txt` File):**
  * Submit your **public GitHub repository URL inside a `.txt` file** uploaded to Moodle (e.g., `github-link.txt`). **Do NOT paste the link in the Moodle comments section** — links pasted in Moodle comments will not be accepted.
  * The repository must contain the full source code and all artifacts defined in the Repository Deliverables Checklist below.
  * **Security Mandate (No `.env` or Secrets):** Double-check both your working tree and full git commit history to ensure **zero `.env` files, API keys, private keys, database passwords, or cloud secrets** are exposed. Include only sanitized `.env.example` templates and verify with a secret scanner (e.g., `gitleaks`).

## Repository Deliverables Checklist

Your **public GitHub repository** must be cleanly structured and include:

- [ ] **Public GitHub Repo URL** — Accessible publicly, containing full application source code, `.env.example` only, and **zero `.env` files or leaked secrets**
- [ ] **GitHub Issues & Linked PRs** — 100% of changes tracked via **properly tagged/labeled GitHub Issues** (`Closes #<id>`), all finalized on or before **17 December, 23:59**
- [ ] `README.md` — Product overview, live URLs (`.kz` prod + dev), architecture diagram, and quickstart
- [ ] `AGENTS.md` / `CLAUDE.md` — Context-engineering harness and guardrails
- [ ] `docs/product/` — `gstack` outputs, *Mom Test* interview script/logs/synthesis, AI-era validation proof, unit economics, and `CHANGELOG.md`
- [ ] `docs/specs/` — PRD, Architecture, Data Model, `openapi.yaml`, and `docs/adr/`
- [ ] `docs/agents/` — `SKILLS_INVENTORY.md` (10+ GitHub skills), `.agents/skills/` (2–3 custom skills), orchestrator graph diagram & run traces, and `$/feature` FinOps log
- [ ] `docs/load-testing/` — Separate configurable real user-interaction simulation suite (`k6/browser`, Artillery-Playwright, or equivalent) + `REPORT.md` covering **1K, 5K, 10K, 25K, 50K, 75K, 100K** users with bottleneck fixes
- [ ] `infra/` & `docs/infra/` — Terraform/IaC, Helm/K8s manifests, OTel dashboards/alerts, TLS/DNS proof, backup-restore drill, chaos postmortem, runbooks, and FinOps report
- [ ] `presentation/` — Defense deck & grading infographics:
  - [ ] `presentation/final_presentation.pdf` — Main slide deck structured strictly according to **Part A: Presentation** (used for your 7-minute defense)
  - [ ] `presentation/product-info.md`, `presentation/dev-info.md`, `presentation/infra-info.md` — Separate infographic / visual summary documents for each part (**maximum 3 pages each**). **Do not present these during the 7-minute defense** — they are for your reference and for instructor grading.

## Grading Rubric (100 Points)

| Area | Weight | Key Grading Criteria |
| :--- | :---: | :--- |
| **Part 1: Product** | **30%** | TrustMRR or 1M+ app depth; `gstack` validation trail; ≥ 15 genuine *Mom Test* interviews; ≥ 3 AI-era demand/WTP proofs; real external users, unit economics, and < 24h iteration cycles |
| **Part 2: Development** | **40%** | Spec/Context/Loop/Graph rigor; OpenAPI contract; 10+ GitHub skills + 2–3 custom skills; managed graph orchestrator; phone voice/text → dev deploy & prod phone alert; ≥ 3 resilient external APIs; 1K–100K real user-interaction load simulation & bottleneck tuning |
| **Part 3: Infrastructure** | **30%** | Live `.kz` domain + HTTPS A/A+; hardened Reverse Proxy; ECR+EKS (or equivalent) with HPA/probes/Trivy; full OTel (ADOT/LGTM) traces+metrics+logs + AI On-Call Responder; IaC (zero ClickOps), DB pooling/backups, and Chaos Game Day postmortem |

## Live Final Defense Protocol (10 Minutes per Team)

Each team gets strictly **10 minutes** total (**7 minutes presentation + 3 minutes Q&A**):

### Part A: Presentation (7 Minutes — Strict Cutoff)
1. **Product — Origin, Approach & Results:** How you came up with the idea, your validation approach (`gstack`, *Mom Test* CusDev, AI-era experiments), and concrete validation/traction results.
2. **Application Architecture & AI Development Process:** Show the full application architecture and your step-by-step AI-native development pipeline—how you started, what stage follows what (Specs → Skills → Orchestrator Graph → QA → Mobile/CI-CD), and how every piece connects together.
3. **Single Most Important Feature Demo:** Demo **only 1 feature**—the single highest-value feature of your application. Do not waste time clicking through login screens or secondary CRUD pages.
4. **Infrastructure Diagram & Load-Test Results:** Present your production infrastructure as a clear visual diagram and walk through your 1K → 100K real user-interaction load-test results, breaking points, and optimizations.

### Part B: Q&A & Individual Verification (3 Minutes)
* Rapid-fire technical and product questions addressed **individually to each teammate** to validate real personal contributions, verify genuine engineering understanding of the system (not blindly AI-generated code), and confirm team ownership across Product, AI/Dev, and Infra.

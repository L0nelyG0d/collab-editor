# gstack /design-review (Refs #330)

## How this was run

| | |
|---|---|
| Skill | `design-review` from gstack, pinned commit `c4ac0b6`, installed with `scripts/install-skills.sh` |
| Target | The live site https://collabeditor.com on 2026-12-17, checked against `_docs/DESIGN.md`. Ali asked for this run on 2026-12-17. |
| Who ran it | A Claude Code agent on branch `issue-330-gstack-reviews` |
| Mode | **Report-only: Phases 1–6** (first impression, design-system extraction, page audit, interactions, consistency, report). Phases 7–9 fix the findings and commit each fix. They were **not run**, because design changes need the user's approval first (`_docs/AGENTS.md`). |
| Browser | The skill drives the Aside browser or gstack's `browse` binary, and neither is set up here. The same checks were made with the preinstalled Playwright Chromium: desktop 1280×800 and phone 360×740, computed fonts, touch-target sizes, input labels, horizontal overflow, first Tab focus, console errors. `gstack-design-measure.ts` was not run. |
| Pages | Public pages only: `/` redirects to `/login`. The signed-in pages (dashboard, editor) were **not audited live**: that needs an account on production, and no test account was created. The editor is judged from the production screenshot `docs/infra/chaos/drill-2/editor-works.png`. |

## Phase 1: first impression (`/login`, desktop)

- The site communicates **calm competence**: a plain form on the left, and on the right a sheet where two coloured cursors ("amara", "tomas") write a sentence.
- I notice that the animated sheet does the explaining: it shows live co-editing before any word says it.
- The first 3 things my eye goes to are: **"Log in" (serif heading)**, **the tilted sheet with coloured cursors**, **the blue "Log in" button**.
- One word: **"quiet"**.

## Phase 2: rendered design system vs `_docs/DESIGN.md`

| Item | DESIGN.md | Rendered | Verdict |
|---|---|---|---|
| Fonts | Literata (document, headings), Schibsted Grotesk (interface) | `Schibsted Grotesk Variable` 9 text nodes, `Literata Variable` 7 | ✅ 2 families, as specified |
| Primary action | blue `#2142C4` | "Log in" button in that blue | ✅ |
| Signature | ticks in each collaborator's ink | ink ticks and named cursors on the login sheet (pink, green) | ✅ |
| Desk background | `#DDE3EA` | right half of the login page | ✅ |

## Phase 3: page audit

| Check | Desktop | Phone 360 px |
|---|---|---|
| HTTP status, load | 200, about 3.7 s to network idle | 200, about 2.2 s |
| Headings | one `h1` ("Log in") | same |
| `lang` | `en` | `en` |
| Inputs without a label | 0 | 0 |
| Horizontal overflow | none | none |
| First Tab | Username input, `outline: solid 2px` | same |
| Console errors | 1: `401 (Unauthorized)` on the signed-out session check | same |
| Touch targets under 44 px | "Log in" button **78×42**; "Create an account" link **135×20** | same |

The editor (screenshot): one toolbar row, a centred white page with a single shadow, the "Saved" status top right, and the collaborator tick in the margin. It follows the layout in DESIGN.md.

## Phase 4: interactions

Checked: keyboard focus reaches the form first, and the focus ring is visible. Not checked: signing in, editing, sharing. Those need an account on production (see Pages above).

## Phase 5: cross-page consistency

`/login` and the editor screenshot use the same fonts, the same blue and the same ink signature. **No inconsistency found** on what was audited.

## Phase 6: findings

| # | Impact | Finding | Evidence |
|---|---|---|---|
| D1 | Medium | Touch targets below 44 px: the primary "Log in" button is 42 px high; "Create an account" is a 20 px text link | Playwright measure, desktop and 360 px |
| D2 | Low | A signed-out visit logs a `401` in the console. The session check is expected to fail, but it reads as an error to anyone debugging | Playwright console |
| D3 | Low | At 360 px the decorative sheet goes below the form and takes a full screen of scroll. Mid-animation, a cursor label can overlap the line above it | `phone.png` from this run |
| D4 | — | Not audited: dashboard, editor, share dialog and versions panel, live | Needs a test account on production |

**Scores (this run's judgement):** design 8/10 on the audited pages (deliberate system, one signature, consistent). AI-slop risk low: no gradients, no generic hero, no all-caps labels.

## What changed because of the pushback

**Nothing.** This was a report-only run: `/design-review` fixes findings with its own commits, and design changes need the user's approval first (`_docs/AGENTS.md`).

- D1–D3 are new. They were **not filed** as issues and **not fixed**.
- D4 is a gap in this review itself: the signed-in pages still need a live audit with a test account.

Status: **DONE_WITH_CONCERNS**.

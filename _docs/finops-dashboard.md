# AI agent FinOps dashboard

[#54](https://github.com/L0nelyG0d/collab-editor/issues/54) uses Claude Code
and Codex session logs as the run record. The tools use Python 3.10 or later
and its standard library. See the [JSONL contract](../tools/finops-dashboard/schema.md).

## Run locally

From the repository root, pass the Claude project directory for this checkout
and the Codex rollout files you want to include. Import only sessions you are
authorized to examine. Codex stores rollouts by date across projects, so select
the intended files before importing.

```sh
cd tools/finops-dashboard
umask 077
mkdir -p out
python3 import_claude.py "$CLAUDE_PROJECT_DIR"
python3 import_codex.py "$CODEX_ROLLOUT_FILE"
```

Each import replaces that source's existing events in out/events.jsonl and
preserves the other source. Pass all desired files for a source in one call.
Run the imports sequentially. Sidecar files record skipped malformed lines,
unreadable files and Claude snapshot duplicates. Input lines that are valid
JSON but carry no eligible usage are ignored.
Both importers count JSONL lines larger than 1 MiB (excluding the line ending) as skipped.

Export open and closed issues using the authenticated GitHub CLI. The export
contains issue numbers, labels and closure metadata. The scripts themselves are
offline.

```sh
gh api graphql --paginate --slurp -f query='
  query($endCursor: String) {
    repository(owner: "L0nelyG0d", name: "collab-editor") {
      issues(first: 50, after: $endCursor) {
        pageInfo { hasNextPage endCursor }
        nodes {
          number closedAt
          labels(first: 100) { nodes { name } }
          timelineItems(last: 1, itemTypes: [CLOSED_EVENT]) {
            nodes {
              ... on ClosedEvent {
                closer { __typename ... on PullRequest { merged } }
              }
            }
          }
        }
      }
    }
  }' > out/repository-issues.json
python3 delivered.py out/repository-issues.json
python3 report.py --closed-issues out/repository-issues.json --start 2026-12-01 --end 2026-12-11
# Or select issues independently of time:
python3 report.py --closed-issues out/repository-issues.json --issues 54 55
```

For shared logs, pass the complete issue export from the source repository to
both importers. Use a fresh output path when starting an import with repository
corroboration. Branch issue numbers absent from the export become `invalid`,
count as rejected fields, and remain unattributed. Open issues can be attributed
and still count as undelivered. Empty files, unreadable exports, and malformed
exports stop the import before it writes any output.

```sh
python3 import_claude.py "$CLAUDE_PROJECT_DIR" --repository-issues out/repository-issues.json --output out/shared/events.jsonl
python3 import_codex.py "$CODEX_ROLLOUT_FILE" --repository-issues out/repository-issues.json --output out/shared/events.jsonl
python3 report.py --events out/shared/events.jsonl --closed-issues out/repository-issues.json --out out/shared
```

Open the generated report.html locally or read report.json in the chosen output
directory. Both are static and generated without external assets or calls. For manual infrastructure spending,
place out/infra-costs.json beside the report or pass --infra with an array of
entries such as `{"issue":54,"timestamp":"2026-12-11T09:00:00Z","usd":"0.12"}`.
An absent file is reported as “not provided”. Supply only spend already
attributed to the issue and avoid duplicate entries.

## Calculation

A delivered issue is currently closed, has a feature or bug label, and its
latest GitHub closure event names a merged PR. Manual closures and missing
closure evidence are excluded. The denominator counts each delivered issue
once. The numerator includes all attributed known model and manual
infrastructure costs in the selected cohort, including retries, failures and
undelivered issues. Unattributed costs appear separately. Zero delivered
issues produces “n/a”.

Date ranges are inclusive UTC dates. They filter usage and manual costs by
timestamp and delivery by issue closure date. With a date bound, undated
events are counted as excluded. Issue cohorts filter by branch attribution.
Without a filter, all imported events and qualifying deliveries are included.
JSON includes exact decimal amounts for reconciliation. Costs are multiplied
and summed exactly, with no intermediate rounding; a total that would need
more than 1000 significant digits stops the report with an error instead of
being rounded. Each displayed USD amount is rounded to cents once (half up),
from its own exact value, so displayed rows may differ from the rounded total
by a cent.

## Privacy and limits

- Importers emit allowlisted metadata, numeric token counts and hashed opaque
  IDs. They exclude prompts, tool output, file contents, user paths, raw
  branch names, credentials and arbitrary error text. Keep source files
  outside the repository and keep generated data inside the ignored out/
  directory. Treat even derived session metadata as local.
- Pricing is an API-equivalent estimate using the listed standard rates.
  It does not recover subscription costs, credits, actual billing tiers or
  historical prices. An exact model match uses the listed API price when the
  provider is missing. A missing rate or model leaves tokens unpriced. Claude
  cache writes are unpriced because aggregate counts cannot distinguish TTLs.
  Codex input without a known cache split is also unpriced. Custom pricing
  files passed with `--pricing` require finite, nonnegative rates up to
  `1e20` USD per million tokens. The file must be a JSON object that maps
  each model name to an object of rates; any other shape (null, a list, a
  string, or a null/non-object model entry) stops the report with a one-line
  error. Use null for a single unavailable rate inside a model's object.
- Retry/failure rates use calls with explicit retry/outcome evidence as their
  respective denominators. Most session logs omit those fields and failures
  without usage may leave no importable model event. GitHub closure records
  establish delivery, not whether all its costs were captured.
- Model IDs must match a family in `MODEL_FAMILIES` in
  `tools/finops-dashboard/events.py` and use at most 64 lowercase ASCII
  characters. Each dash-separated segment is at most 12 characters and is a
  recognized family word, version or date. Snapshot dates must exist on the
  calendar. Yearless month-day suffixes may include February 29. Unknown IDs appear as "invalid"
  and their tokens remain unpriced. To add support for a new family, add a
  specific pattern that enumerates its permitted suffixes, add positive and
  rejection test cases, and add an official dated price entry if available.
- Session, parent and attempt IDs must be bounded hex or UUID strings before
  hashing. A run of 12 or more decimal digits is rejected even in a
  syntactically valid UUID. This preserves the existing filter for
  credential-like numeric identifiers. Only a valid issue number is extracted
  from a branch. Roles, providers, outcomes and retry/failure categories use
  fixed enums.
- Missing fields remain null. Rejected fields become the literal "invalid"
  and contribute to the selected cohort's rejected-field count. Invalid
  issue attribution is treated as unattributed. Invalid token counts do
  not enter pricing. Missing counts remain separate from zero tokens.
- If a prior local events file contains metadata rejected by the current
  allowlist, generate a new output file from both sources before reporting.

## Synthetic verification

```sh
cd tools/finops-dashboard
umask 077
python3 -m unittest discover -v
python3 import_claude.py fixtures/claude.jsonl --output out/fixture/events.jsonl
python3 import_codex.py fixtures/rollout-fixture.jsonl --output out/fixture/events.jsonl
python3 report.py --events out/fixture/events.jsonl --closed-issues fixtures/closed-issues.json \
  --infra fixtures/infra-costs.json --start 2026-12-11 --end 2026-12-11 --out out/fixture
```

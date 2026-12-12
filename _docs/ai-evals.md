# Deterministic AI On-Call Responder evals

Issue #55 evaluates the [AI On-Call Responder](alerts.md#ai-on-call-responder). The merge gate exercises the production diagnosis and packet formatter with synthetic alarm evidence. It captures the actual Gemini prompt through a local request opener and scores hand-written summary recordings. Live Gemini checks are outside the merge gate.

## Run locally

From the repository root with Python 3.13, using only the standard library:

```sh
python -m unittest discover -s evals -v
python evals/run_evals.py
```

The harness prints a case table, artifact counts against the manifest, and diagnostics, appends the same report to `GITHUB_STEP_SUMMARY` when set, and writes `evals/out/results.json`. Exit code 1 means an unexpected result. The workflow also compares the JSON from two runs byte for byte. Case order comes from filenames, clock fallbacks come from fixture timestamps, and a Python network attempt fails the run even when production catches the exception.

The self-test runs a deliberately broken fixture and checks that the harness exits with status 1.

## Versions and thresholds

The rubric is at version 3. The dataset, harness and prompt snapshot format are at version 1. The golden cases live in `evals/responder/cases/`, rubric settings in `evals/responder/rubric.json`, and baseline prompt digests in `evals/responder/prompt-snapshots.json`. The pinned `evals/responder/manifest.json` declares the dataset version and every case and recording ID. The harness checks that the case files and snapshots match those IDs and that recording files match both the manifest and the cases’ recording declarations. The manifest also pins each fixture's canonical JSON digest, so edits to evidence or assertions require a distinct, reviewable manifest change even when the rendered prompt remains the same.

- **Rule conformance is 100%.** Each case checks the cause category, affected component, suspect deploy, and required and forbidden action text in the rendered packet. Operators need the prescribed action (especially Helm history after a failed deploy) even when some evidence sources are unavailable.
- **A summary needs zero hard failures and a score of at least 0.8.** Hard checks reject secret-looking content, unknown commit SHAs, rollback advice for an unsuccessful deploy, output over Gemini's character limit, and markup or output over the prompt's six-line format. The length check scores the recording before Gemini's production truncation.
- **Soft checks are equally weighted.** They look for the cause category, the suspect SHA when applicable, and one recommended action. The score is the share of applicable checks passed. With two or three applicable checks, missing any check drops the score below 0.8.
- **Every recording must match its expectation.** The deliberate failures must trigger their named hard checks, and the table shows their diagnostics even on a green run. Each case must also match its pinned prompt SHA-256.

## Recording normalization

The hard checks normalize Unicode compatibility characters. SHA matching is case-insensitive and accepts evidence-backed 7–40 digit hex abbreviations or full SHAs, with common surrounding quotes or labels and an optional `0x` prefix. Common Cyrillic, Greek and Armenian look-alikes and non-ASCII decimal digits (for example Arabic-Indic) inside SHA-shaped words are mapped to ASCII hex for comparison. Their normalized value must match an abbreviation or full SHA from the ASCII evidence. A SHA inside backticks is still grounded, and the plain-text check separately rejects the markup.

The rollback check collapses whitespace and recognizes common English, Russian and Kazakh (Cyrillic and Latin script) recommendations to roll back or restore a prior release, English verbs followed by a Russian object (`Restore предыдущую версию`), and Russian advice that points back to a previous version named in an earlier sentence (`… Вернитесь к ней.`). It allows explicit warnings against rollback and inspection of Helm history. Advice to use history to choose a revision to restore or redeploy still counts as rollback advice. The secret check scans raw and normalized text, then examines values with recognized token prefixes for punctuation separators and line wraps. It also checks horizontal splits after provider-specific prefixes and keeps words separated after generic labels. Markdown emphasis is removed before the split check, so a wrapped marker fails both `no_secrets` and `plain_text`. A plain lowercase hostname after a generic label (`api key: docs.example.test`) is not a secret. A numeric prefix with a colon followed by ordinary words that add up to token length (`Ticket 123456:investigate upstream gateway errors`) is still flagged: the check prefers a false alarm to a missed token. Use synthetic markers for recording tests.

## Add a case

1. Copy a nearby JSON fixture into `evals/responder/cases/<case-id>.json` and make `id` match its filename. Keep `dataset_version` at 1 for the current schema. Point `requirement` to an alarm or responder rule in [alerts.md](alerts.md). The case schema requires `dataset_version`, `id`, `requirement`, `alarm`, `evidence`, and `expected`, and allows optional `processing_time` and `recording`. It rejects undeclared fields, missing required fields, and type mismatches before evaluating cases.
2. Use synthetic CloudWatch alarm fields and the current `Evidence` fields. Populate metrics as minute values, commits and deploys with their short and full SHAs, and deploys with `state` and `started_at`. Include the diff label, changed files, summarized app logs or their unavailability note, and source errors where applicable. For missing or invalid alarm times, set an explicit `processing_time`. Keep user data, service credentials and raw logs out of fixtures.
3. Set the expected cause category, affected component, suspect SHA (or `null`), and required and forbidden action strings. Pin the complete alarm-specific advice, including the RDS check for latency. Add optional `required_packet` strings for evidence or fallback behavior that should appear in the packet.
4. To score a recording, add `recording.expected` to the case and put the response in `evals/responder/recordings/<case-id>.txt`. Use plain text, put the single recommendation on the final `Next action:` line, and include the suspect SHA when one is expected. The rubric uses text patterns, so keep the action explicit. For an intentionally bad answer, use `"expected": "fail"` and specify the intended `expected_hard_failures`.
5. Add the case ID and its fixture digest to `manifest.json`, and add the recording ID if the case has a recording. Generate and review the snapshot change, then run the harness and its self-test. A removal also needs a manifest edit so it appears in review.

## Update prompt snapshots

When a prompt or its inputs change intentionally, run:

```sh
python evals/run_evals.py --update-snapshots
git diff -- evals/responder/prompt-snapshots.json
python evals/run_evals.py
```

Fixture edits require updating the matching `fixture_sha256` entry in `evals/responder/manifest.json` before regenerating snapshots. Compute the digest using the harness helper:

```sh
PYTHONPATH=evals python -c 'from pathlib import Path; import sys; from run_evals import fixture_digest, read_json; print(fixture_digest(read_json(Path(sys.argv[1]))))' evals/responder/cases/low-traffic.json
```

Review the evidence and assertions alongside the changed manifest digest. The harness independently requires the bad-timestamp fallback and low-traffic target error coverage. Coordinated edits to the fixture, manifest, and snapshot fail if they remove those cases or their required behavior. Every case must keep its base expectations (`affected_component`, `cause_category`, `forbidden_actions`, `required_actions`, `suspect_sha`), and the manifest's `packet_case_ids` lists the cases whose `required_packet` must stay, so dropping a packet assertion needs a second, separate manifest edit. Renaming a case changes the case list, digest and snapshot keys; reviewers check those diffs.

The update hashes the UTF-8 prompt extracted from the production Gemini request. It verifies case and recording inventory first, then regenerates the snapshot pins only when the rule and recording checks pass. Review changed hashes against the fixture or prompt edits before committing them.

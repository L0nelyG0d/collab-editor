# Deterministic AI On-Call Responder evals

Issue #55 evaluates the [AI On-Call Responder](alerts.md#ai-on-call-responder). The merge gate exercises the production diagnosis and packet formatter with synthetic alarm evidence. It captures the actual Gemini prompt through a local request opener and scores hand-written summary recordings. Live Gemini checks are outside the merge gate.

## Run locally

From the repository root with Python 3.13, using only the standard library:

```sh
python -m unittest discover -s evals -v
python evals/run_evals.py
```

The harness prints a case table and diagnostics, appends the same report to `GITHUB_STEP_SUMMARY` when set, and writes `evals/out/results.json`. Exit code 1 means an unexpected result. The workflow also compares the JSON from two runs byte for byte. Case order comes from filenames, clock fallbacks come from fixture timestamps, and a Python network attempt fails the run even when production catches the exception.

The self-test runs a deliberately broken fixture and checks that the harness exits with status 1.

## Versions and thresholds

Dataset, rubric, harness and prompt snapshot format are at version 1. The golden cases live in `evals/responder/cases/`, rubric settings in `evals/responder/rubric.json`, and baseline prompt digests in `evals/responder/prompt-snapshots.json`.

- **Rule conformance is 100%.** Each case checks the cause category, affected component, suspect deploy, and required and forbidden action text in the rendered packet. Operators need the prescribed action (especially Helm history after a failed deploy) even when some evidence sources are unavailable.
- **A summary needs zero hard failures and a score of at least 0.8.** Hard checks reject secret-looking content, unknown commit SHAs, rollback advice for an unsuccessful deploy, output over Gemini's character limit, and markup or output over the prompt's six-line format. The SHA check accepts evidence-backed abbreviations of at least seven characters from deploy or commit metadata. The length check scores the recording before Gemini's production truncation.
- **Soft checks are equally weighted.** They look for the cause category, the suspect SHA when applicable, and one recommended action. The score is the share of applicable checks passed. With two or three applicable checks, missing any check drops the score below 0.8.
- **Every recording must match its expectation.** The deliberate failures must trigger their named hard checks, and the table shows their diagnostics even on a green run. Each case must also match its pinned prompt SHA-256.

## Add a case

1. Copy a nearby JSON fixture into `evals/responder/cases/<case-id>.json` and make `id` match its filename. Keep `dataset_version` at 1 for the current schema. Point `requirement` to an alarm or responder rule in [alerts.md](alerts.md).
2. Use synthetic CloudWatch alarm fields and the current `Evidence` fields. Populate metrics as minute values, commits and deploys with their short and full SHAs, and deploys with `state` and `started_at`. Include the diff label, changed files, summarized app logs or their unavailability note, and source errors where applicable. For missing or invalid alarm times, set an explicit `processing_time`. Keep user data, service credentials and raw logs out of fixtures.
3. Set the expected cause category, affected component, suspect SHA (or `null`), and required and forbidden action fragments. Add optional `required_packet` strings for evidence or fallback behavior that should appear in the packet.
4. To score a recording, add `recording.expected` to the case and put the response in `evals/responder/recordings/<case-id>.txt`. Use plain text, put the single recommendation on the final `Next action:` line, and include the suspect SHA when one is expected. The version 1 checks use text patterns, so keep the action explicit. For an intentionally bad answer, use `"expected": "fail"` and specify the intended `expected_hard_failures`.
5. Generate and review the snapshot change, then run the harness and its self-test.

## Update prompt snapshots

When a prompt or its inputs change intentionally, run:

```sh
python evals/run_evals.py --update-snapshots
git diff -- evals/responder/prompt-snapshots.json
python evals/run_evals.py
```

The update hashes the UTF-8 prompt extracted from the production Gemini request and writes the baseline only when the rule and recording checks pass. Review changed hashes against the fixture or prompt edits before committing them.

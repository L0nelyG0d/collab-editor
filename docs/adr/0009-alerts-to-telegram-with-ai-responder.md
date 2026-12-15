# ADR-0009: Alerts to Telegram with a read-only AI responder

- Status: accepted
- Date: 2026-12
- Issues: #70, #71, #104–#109, #118, #155

## Context
The course asks for outage and SLO alerts on a phone and an AI on-call responder. The team already uses Telegram; paging tools cost money.

## Decision
Three CloudWatch alarms on ALB metrics (down, 5xx share, p95 latency) go through SNS to a Lambda that sends a Telegram page first, then a diagnosis: deterministic rules (`diagnose.py`) over read-only evidence (ALB metrics, recent deploys, error logs from Grafana Cloud Loki), optionally summarised by a model. The responder never changes production; rollback stays a human decision. Deterministic evals pin its answers (#155).

## Consequences
- Pages arrive in about two minutes at no cost; the diagnosis cannot make an outage worse.
- Telegram is a single channel; if it is down, nobody is paged.
- Thresholds are Terraform variables and need tuning after load tests.

## Alternatives considered
- **PagerDuty or Opsgenie**: paid.
- **A responder that rolls back on its own**: faster, but a wrong diagnosis could cause an outage.

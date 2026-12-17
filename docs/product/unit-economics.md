# Unit economics (draft, Refs #333)

Status on 2026-12-17: **a model, not results.** There are no paying users, no prices tested and no conversion data (#331, #332, #334). The costs come from the infrastructure as it is in the repository. Every number that does not come from the repository is labelled **ASSUMPTION (ДОПУЩЕНИЕ)**. No AWS bill was read for this document: this session has no AWS access and the rules forbid AWS CLI use. The costs below are therefore estimates from the repository and list prices, not a statement from Cost Explorer.

## 1. Fixed monthly cost of today's production

The setup is one region (ap-southeast-2), one EKS cluster with prod and dev namespaces, one `t3.small` node, one shared RDS `db.t4g.micro`, an ALB, and no NAT gateway (`infra/environments/prod/`).

| Item | Monthly cost | Source |
|---|---:|---|
| EKS node: 1 × `t3.small` + public IPv4 + 20 GiB gp3 | ≈ $25 | `_docs/deploy.md` (≈ $0.034/h), `infra/environments/prod/variables.tf` |
| RDS `db.t4g.micro` | ≈ $18 | Derived from `_docs/questions.md` Q13: moving to `db.t4g.small`, twice the size, costs "about $18/month more" |
| EKS control plane | ≈ $73 | **ASSUMPTION**: AWS list price $0.10/h × 730 h |
| Application Load Balancer | ≈ $18–20 | **ASSUMPTION**: list price about $0.025/h plus a few LCUs at today's traffic |
| Route 53 hosted zone | ≈ $0.50 | **ASSUMPTION**: list price |
| Secrets Manager (1 secret) | ≈ $0.40 | `_docs/alerts.md` |
| Canary high-resolution alarm | ≈ $0.30 | `_docs/alerts.md` |
| CloudWatch, SNS, Lambda, logs | $0 (free tier) | `_docs/alerts.md` |
| Grafana Cloud | $0 (free) | `_docs/decisions/0001-capacity-100k.md` row 10 |
| Gemini API | $0 (Google AI Studio free tier) | `_docs/alerts.md` |
| **Total, estimate** | **≈ $135 / month** | Paid from AWS Free Plan credits (`_docs/rules.md`) |

A budget alert is set at **$100 / month** gross spend (`infra/bootstrap/variables.tf`, `budget_limit_usd`). The estimate above is higher than that, so the owner should compare it with the real figure in AWS Billing. This is listed in #345, monthly cost report.

## 2. Cost as usage grows

| Target users | Concurrent sessions (load plan) | App nodes needed | Source |
|---|---:|---|---|
| 1K–5K | 177–864 | 1 node (today) | REPORT: 5K passed on one process |
| 100K | 16,717 | ≈ 3 nodes, **4 recommended** (≈ $100 / month for nodes) | `_docs/deploy.md`, capacity per `t3.small` |
| 100K | — | Database: ≈ 5.5 cores (extrapolated). `db.t4g.micro` has 2 vCPU, so a larger class is needed. **ASSUMPTION**: cost not estimated in the repository | `docs/load-testing/REPORT.md` |

From the repository's numbers, infrastructure at 100K target users comes to about $0.002 per user per month **before** the database upgrade. Treat it as an order of magnitude, not a measurement: 25K–100K were never run (#346).

## 3. Revenue side: all assumptions

None of these numbers is validated. They are placeholders. The 15 interviews (#331) did not show willingness to pay: 0 of 15 pay for a document tool themselves ([synthesis](cusdev-synthesis.md)). They are to be replaced after the willingness-to-pay tests (#332).

| Input | Value | Label |
|---|---|---|
| Price per paid seat | $4 / month | **ASSUMPTION (ДОПУЩЕНИЕ)** |
| Share of active users who pay | 3 % | **ASSUMPTION (ДОПУЩЕНИЕ)** |
| Payment fees | 5 % of revenue | **ASSUMPTION (ДОПУЩЕНИЕ)** |
| Customer acquisition cost | unknown: no acquisition channel tested | not estimated |
| Churn | unknown: no users | not estimated |

### Break-even of the fixed cost (formula)

```
paid seats needed = fixed cost / (price × (1 − fees))
                  = $135 / ($4 × 0.95) ≈ 36 paid seats
active users needed = paid seats / paying share = 36 / 0.03 ≈ 1,200 active users
```

The result depends entirely on the two assumptions. With $8 per seat and 5 % paying, about 18 paid seats and 360 active users would cover the fixed cost. No LTV or CAC is given: both need real churn and acquisition data.

## 4. What would make this real

1. Read the real monthly cost from AWS Billing and replace section 1 (#345, owner with AWS access).
2. Test willingness to pay in interviews and a pricing page or pre-sale, then replace section 3 (#331, #332).
3. Run the 25K–100K tiers on AWS to measure nodes and database class per user, then replace section 2 (#346).
4. Measure acquisition cost from the first 20 external users (#334).

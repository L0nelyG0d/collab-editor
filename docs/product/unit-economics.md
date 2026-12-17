# Unit economics (#333)

Status on 2026-12-17: **a model, not results.** There are no paying users, no prices tested and no conversion data (#331, #332, #334). The infrastructure costs are reconciled to the billed rates and Cost Explorer evidence in `docs/infra/finops.md`; revenue and conversion inputs remain assumptions. Every number that does not come from repository or billing evidence is labelled **ASSUMPTION (ДОПУЩЕНИЕ)**.

## 1. Fixed monthly cost of today's production

### Measured spend (from [finops.md](../infra/finops.md), #345)

| What | Amount | Kind |
|---|---:|---|
| Spent 9–17 December 2026 (the whole project so far) | **$35.99**, all paid by AWS credits | measured (Cost Explorer; 17 December is partial) |
| One full day at idle, before WAF | **$4.78** | measured |
| One idle month with WAF (730 hours) | **≈ $153** | calculated from billed rates, not yet a full billed month |
| A month with every load-test tier run once on AWS | ≈ $183 ($153 + ≈ $30) | estimate; no tier has run on AWS (#346) |

The earlier draft estimate (≈ $135 a month from list prices) is replaced by these numbers.

### Breakdown of the idle month

The setup is one region (ap-southeast-2), one EKS cluster with prod and dev namespaces, one `t3.small` node, one shared RDS `db.t4g.micro`, an ALB, and no NAT gateway (`infra/environments/prod/`).

| Item | Monthly cost | Source |
|---|---:|---|
| EKS node: 1 × `t3.small` + public IPv4 + 20 GiB gp3 | ≈ $25 | `docs/infra/finops.md` (#345) |
| RDS `db.t4g.micro` + 20 GB gp3 | ≈ $21 | `docs/infra/finops.md` (#345) |
| EKS control plane | ≈ $73 | `docs/infra/finops.md` (#345) |
| Application Load Balancer and its traffic units | ≈ $18 | `docs/infra/finops.md` (#345) |
| Two public IPv4 addresses on the load balancer | ≈ $7 | `docs/infra/finops.md` (#345) |
| Route 53 hosted zone | ≈ $0.50 | `docs/infra/finops.md` (#345) |
| Secrets Manager (2 secrets) | ≈ $0.80 | `docs/infra/finops.md` (#345) |
| CloudWatch, canary Lambda, SNS, ECR and S3 | < $0.10 | `docs/infra/finops.md` (#345) |
| AWS WAF: ACL, rate rule, common rules and today's requests | ≈ $7 | `docs/infra/finops.md` (#345), live from 2026-12-17 |
| Grafana Cloud | $0 (free) | `_docs/decisions/0001-capacity-100k.md` row 10 |
| Gemini API | $0 (Google AI Studio free tier) | `_docs/alerts.md` |
| **Total, billed-rate model** (calculated) | **≈ $153 / month** | Paid from AWS Free Plan credits (`_docs/rules.md`); details in `docs/infra/finops.md` |

Half of the idle month is the EKS control plane ($73), which does not change with traffic ([finops.md](../infra/finops.md)). A budget alert is set at **$100 / month** gross spend (`infra/bootstrap/variables.tf`, `budget_limit_usd`). The billed-rate model above is higher than that. With live WAF included, an idle month costs **≈ $153**: see [finops.md](../infra/finops.md) (#345). The model below uses $153.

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
                  = $153 / ($4 × 0.95) ≈ 41 paid seats
active users needed = paid seats / paying share = 41 / 0.03 ≈ 1,367 active users
```

The result depends entirely on the two assumptions. With $8 per seat and 5 % paying, about 21 paid seats and 420 active users would cover the fixed cost. No LTV or CAC is given: both need real churn and acquisition data.

## 4. What would make this real

1. Replace the calculated ≈ $153 with a full billed month from Cost Explorer once WAF has been billed for a whole month ([finops.md](../infra/finops.md), #345).
2. Test willingness to pay in interviews and a pricing page or pre-sale, then replace section 3 (#331, #332).
3. Run the 25K–100K tiers on AWS to measure nodes and database class per user, then replace section 2 (#346).
4. Measure acquisition cost from the first 20 external users (#334).

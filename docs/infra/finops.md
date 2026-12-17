# Cloud cost report (FinOps)

Course requirement §3.6: monthly cost breakdown, idle baseline against peak load-test cost, spot options, edge protection and budget alerts. Issue #345.

Read on 2026-12-17 from AWS Cost Explorer, AWS Budgets, the AWS price list and the spot price history, all for `ap-southeast-2` (Sydney). Amounts are US dollars before credits. Cost Explorer lags by up to a day, so the figure for 17 December is partial.

## Summary

| Question | Answer | Kind of number |
|---|---|---|
| Spent since the start (9-17 December) | **$35.99**, all paid by credits | measured |
| Full day at idle before WAF | **$4.78** | measured |
| Full month at idle with WAF (730 hours) | **≈ $153** | calculated from billed rates |
| All seven load-test tiers on AWS, one run each | ≈ $30 on top | estimate, not run |
| Covered by credits | Yes, past the end of the course. The balance is in the AWS console | measured / calculated |

Half of the idle bill is the Kubernetes control plane. Traffic hardly changes the bill today.

## Idle baseline

One region, one EKS cluster with dev and prod, one `t3.small` node, one `db.t4g.micro` PostgreSQL, one load balancer, no NAT gateway.

| Item | Billed 9-17 Dec | Rate | Month (730 h) | Share |
|---|---:|---|---:|---:|
| EKS control plane | $17.86 | $0.10/h | $73.00 | 48 % |
| Node, 1 × `t3.small` on demand | $4.69 | $0.0264/h | $19.27 | 13 % |
| Application Load Balancer and its traffic units | $4.52 | $0.0252/h | $18.42 | 12 % |
| RDS `db.t4g.micro` | $4.44 | $0.025/h | $18.25 | 12 % |
| 3 public IPv4 addresses (2 load balancer, 1 node) | $2.68 | $0.005/h each | $10.95 | 7 % |
| RDS storage, 20 GB gp3 | $0.66 | $0.138/GB-month | $2.76 | 2 % |
| Node disk, 20 GB gp3 | $0.46 | $0.096/GB-month | $1.92 | 1 % |
| Secrets Manager, 2 secrets | $0.17 | $0.40/secret | $0.80 | < 1 % |
| Route 53 hosted zone | $0.50 | $0.50/zone | $0.50 | < 1 % |
| AWS WAF: ACL, 2 rules and today's request volume | not yet in Cost Explorer | ≈ $7/month | $7.04 | 5 % |
| CloudWatch, Lambda, SNS, ECR, S3, others | $0.01 | free tier or cents | < $0.10 | < 1 % |
| **Total** | **$35.99 before WAF** | | **≈ $153** | |

Before WAF, $4.78 a day × 30.4 days = $145. With WAF, the billed-rate model is about $5.03 a day and $153 a month.

Outside AWS: Grafana Cloud costs $0 (free trial, no card; the stack page shows it ending on 31 December 2026), and the Gemini API has no bill here.

## Idle against peak load test

**No load test has run on AWS yet (#346).** The measured tiers, up to 10K, ran on one local machine for $0. The peak column is the estimate from [docs/load-testing/README.md](../load-testing/README.md), "Cost per tier": one run, billed as one hour, with larger nodes and a larger database from 10K up.

| Period | Idle for that hour | Extra for the test | Total hour | Against idle |
|---|---:|---:|---:|---:|
| Idle | $0.21 | - | $0.21 | 1× |
| 1K | $0.21 | $0.25 | $0.46 | 2× |
| 5K | $0.21 | $0.50 | $0.71 | 3× |
| 10K | $0.21 | $1.40 | $1.61 | 8× |
| 25K | $0.21 | $4.10 | $4.31 | 21× |
| 50K | $0.21 | $5.80 | $6.01 | 29× |
| 75K | $0.21 | $7.80 | $8.01 | 38× |
| 100K | $0.21 | $10.10 | $10.31 | 49× |

A month with every tier run once is about **$183** ($153 + $30). Peak hours are expensive, but short: the idle baseline is still over 80 % of that month.

The owner decided to keep the small database for all tiers (#190), so the larger class in this estimate would not be bought. Reruns, or a long run that keeps the database CPU busy, would cost extra.

Scaling in normal use is capped at 2 nodes. A second node costs about $0.034 an hour, $25 if it ran all month.

## Spot options

Spot prices on 2026-12-17, average of the three zones. Spot prices change, and AWS can take a machine back with two minutes' notice.

| Use | On demand | Spot | Saving | Decision |
|---|---:|---:|---:|---|
| Load generators, all tiers once | $19.35 | $8.30 | 57 % | **Use spot.** Short jobs; an interrupted run is repeated |
| Second node added by the autoscaler | $0.0264/h | $0.0102/h | 61 % | Good next step: a separate spot node group |
| The only production node | $19.27/month | $7.42/month | 61 % | **Keep on demand.** With one app replica, losing it stops the site. Review after #189 |
| EKS, load balancer, database | - | - | - | No spot price exists |

Moving the only node to spot would save $12 a month, 8 % of the bill, for a real risk of downtime.

## Other savings

1. **Remove the environment after the course.** This is the only large saving: about $4.78 a day. It needs the owner's approval.
2. **Keep Kubernetes current.** The cluster (1.37) has the `EXTENDED` upgrade policy. If its version leaves standard support, AWS adds $0.50 an hour, about $365 a month. Upgrade in time, or switch the policy to `STANDARD`: there is no extra fee, but AWS then upgrades the cluster by itself when standard support ends.
3. **Already done:** no NAT gateway, dev and prod share one cluster and one database server, small ARM database, node count capped at 2.

## Budget alerts

The budget `collab-editor-credit-guard` is in `infra/bootstrap/main.tf` and live: $100 a month, counted before credits.

| Alert | State on 2026-12-17 |
|---|---|
| 25 % actual | **Triggered** (spend was $35.99) |
| 50 %, 75 %, 90 % actual | OK |
| 100 % forecast | OK, AWS has no forecast yet |

- Alerts go to the owner by email. They warn; they do not stop spending.
- The idle month ($153) is above the $100 limit, so every alert will fire in any full month. With WAF live from 17 December, December is heading for about $110. If the environment stays after the course, the limit should be about $170, so that an alert means something unusual.

## Edge protection: AWS WAF

**Decision and live state (2026-12-17): AWS WAF is on.** The owner approved it, and a targeted Terraform apply created the regional web ACL and associated it with the production ALB. The saved plan was exactly 2 to add, 0 to change and 0 to destroy. Afterward the page, login, two-window live co-editing and all five production alarms passed.

Live cost in Sydney:

| Part | Price per month |
|---|---:|
| Web ACL | $5.00 |
| Rate-based rule | $1.00 |
| AWS managed common rule set | $1.00 |
| Requests, $0.60 per million; about 70,000 a month on average | $0.04 |
| **Total** | **≈ $7** (included in the ≈ $153 idle month) |

The web ACL blocks one client address above 10,000 requests in five minutes. The AWS managed common rule set stays in count-only mode: its default body-size rule can match documents over 8 KB, so it must be observed on real traffic before any managed rule starts blocking.

What protects the site today:

- **AWS WAF**: the per-address flood rule blocks; the managed common rules only count.
- **AWS Shield Standard**: network-level DDoS protection, on by default and free.
- **Traefik**: 50 requests a second, burst 100, per client address on each of its 2 replicas, so up to 100 / 200 in total (`ingress.rateLimit` in the Helm chart).
- **The app**: login limits per address and per user, and a sign-up limit per address (`backend/ratelimit.go`).
- **Cost limit**: at most 2 nodes, so a flood cannot add more servers. Load balancer, outbound traffic and CPU surplus charges can still grow.

**Remaining risk:** a flood from many addresses, each under 10,000 requests per five minutes, can still overload the single app replica. Common attack patterns are counted but not blocked yet.

**Next step:** review the managed-rule count metrics after a week of real traffic. Exclude legitimate large-document matches before changing the common rule group from count to block.

## How to refresh these numbers

Read-only; each Cost Explorer request costs $0.01.

```bash
aws ce get-cost-and-usage --region us-east-1 \
  --time-period Start=2026-12-01,End=2026-12-18 \
  --granularity MONTHLY --metrics UnblendedCost UsageQuantity \
  --filter '{"Not":{"Dimensions":{"Key":"RECORD_TYPE","Values":["Credit","Refund"]}}}' \
  --group-by Type=DIMENSION,Key=USAGE_TYPE

# credit balance; do not publish it
aws freetier get-account-plan-state --region us-east-1 \
  --query accountPlanRemainingCredits
```

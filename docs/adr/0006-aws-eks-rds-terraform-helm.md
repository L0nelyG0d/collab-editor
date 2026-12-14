# ADR-0006: AWS EKS + RDS, Terraform and Helm, GitHub OIDC

- Status: accepted
- Date: 2026-12
- Issues: #11, #25, #26, #44

## Context
The course asks for infrastructure as code, Kubernetes, separate dev and prod, CI/CD with approvals and observability, on a limited cloud budget (AWS Free Plan only, `_docs/rules.md`).

## Decision
AWS in `ap-southeast-2`: VPC, EKS (one `t3.small` node), RDS PostgreSQL 16 (`db.t4g.micro`), ECR, ALB and Secrets Manager, all in Terraform (`infra/`). The app and Traefik are deployed with Helm. GitHub Actions reach AWS only through OIDC roles. Each commit builds one image (Trivy-scanned, immutable tags) that goes to `collab-dev`, then, after a person approves, to `collab-prod`; Helm rolls back a release that does not become ready.

## Consequences
- Reproducible infrastructure and auditable deploys; no long-lived AWS keys in GitHub.
- One small node limits pods (11, #127) and replicas until node autoscaling (#188).
- Dev and prod share the RDS instance, separated by database and namespace.

## Alternatives considered
- **Render or Vercel + managed Postgres**: simpler, but no Kubernetes, IaC or approval flow required by the course; earlier work there is kept but not extended.
- **ECS Fargate**: less to run than EKS, but the course asks for Kubernetes (HPA, PDB, Helm).

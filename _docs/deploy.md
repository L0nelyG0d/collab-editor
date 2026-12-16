# Deployment

How the app reaches AWS, how to roll back, and what to check when it fails. Rules and approvals are in `rules.md`. Anything here that changes AWS resources needs the user's approval first.

Production is served on https://collabeditor.com and https://api.collabeditor.com, dev on https://dev.collabeditor.com, and https://obs.collabeditor.com redirects to the RED dashboard (#11, #289; see "Hostnames"); plain HTTP redirects to HTTPS. The deploy smoke test uses `PROD_URL` in `.github/workflows/deploy.yml`.

## Normal deploy

1. Merge to `main`. After a green CI, the Deploy workflow builds and scans the image, pushes it to ECR under the commit SHA, scans the image in ECR and deploys it to `collab-dev`. The scan (`scripts/scan-image.sh`, #323) stops the run on any CRITICAL finding, with or without a fix, and on a HIGH with a fix; a re-run scans the image that is already in ECR again. A manual run (`workflow_dispatch`) goes on only when the newest CI push run on `main` for that commit succeeded (`scripts/ci-guard.sh`).
2. A reviewer approves the `production` environment in GitHub. The same image goes to `collab-prod`, followed by a smoke test.
3. Stale runs (#281): only approve the newest run. A run for a commit that is no longer the head of `main` stops at the start (`build` guard), and a waiting run like that is cancelled when the current run reaches the approval gate (`supersede` job, `scripts/supersede.sh`, tested by `scripts/test-supersede.sh`: only an older run of this workflow on `main`, waiting for `production`, whose commit is not the head of `main`. Best effort: if the old run reaches the gate after that, or the job could not reach the GitHub API, cancel it by hand; a failed `supersede` job does not skip `deploy-prod`, #291). If an old one is still there (`gh run list --workflow deploy.yml --status waiting`; its commit is not the head of `main`), cancel it: `gh run cancel <id>`. If it is approved anyway, `deploy-prod` fails at "Refuse a stale run" before AWS or Helm are touched. A rollout that is already running is never cancelled.
4. **Schema (#295).** Before the Deployment changes, the chart's Helm hook Job `collab-editor-migrate` (`templates/migrate-job.yaml`, `pre-install,pre-upgrade`) runs `server migrate` with the new image on the direct RDS URL (`DATABASE_LISTEN_URL` of the runtime Secret, never PgBouncer). `helm upgrade --wait` blocks on it; if it fails or exceeds 360 s, the deploy fails with the old pods still serving, `--rollback-on-failure` runs, and `deploy-eks.sh` prints the Job's state and failure reason (for example `BackoffLimitExceeded`, `DeadlineExceeded`) and the `kubectl logs` command, but not the logs in GitHub Actions: that log is public (#299). A manual run outside CI also prints the last 100 log lines. The Job's own `migrate failed` record names no host, user or database and holds no server message (`backend/migrate_error.go`, #299): only this code's step (`apply schema: read version: `), the SQLSTATE, severity and schema object names of a PostgreSQL error, or the class of a connect failure (`connection refused`, `timed out`, `DNS lookup failed`, `invalid DATABASE_URL`, `server refused TLS connection`, `TLS certificate verification failed (x509.HostnameError)`). It fails closed: an error it does not know is logged as its Go type only. The full server message stays in PostgreSQL's own log. A good Job is deleted (`hook-succeeded`); a failed one stays (no TTL, #300) for inspection and is replaced by the next deploy. The pods keep their start-time schema check unchanged (#178): after the Job it finds the same version and hash and skips, so it only matters for a first install, a rollback to an older image (an older file is never applied) or a manual `rollout restart`. `migrate.enabled: false` (values or `--set`) omits the Job for a local `helm template` or an emergency deploy.
5. Check the running version: `kubectl -n collab-prod get deploy collab-editor -o jsonpath='{.spec.template.spec.containers[0].image}'` ends with the merge commit.

### Migrate Job: owner step and drill (#295)

**Once, before the first deploy that contains the Job (a cluster admin):** the deployer Roles gained `batch/jobs`; without them `helm upgrade` fails with `jobs.batch is forbidden`.

```sh
kubectl apply -f deploy/k8s/deployer-rbac.yaml
kubectl auth can-i create jobs -n collab-dev  --as x --as-group collab-deployers-dev   # yes
kubectl auth can-i create jobs -n collab-prod --as x --as-group collab-deployers-prod  # yes
kubectl auth can-i create jobs -n collab-prod --as x --as-group collab-deployers-dev   # no
```

**Read a failed Job:** `kubectl -n collab-dev get job collab-editor-migrate` and `kubectl -n collab-dev logs job/collab-editor-migrate` with cluster access (the Deploy run shows only the state and reason, #299); the log gives the step and the SQLSTATE (for example `23505` with the constraint name), and the instance's PostgreSQL log the message and DETAIL. **Re-run:** fix the cause and deploy again (re-run the workflow); `before-hook-creation` removes the old Job first. Forward-only: an image older than the recorded schema version changes nothing and exits 0.

**Failing-migration drill (dev only, owner approval, never merged):** a manual `scripts/deploy-eks.sh <sha> collab-dev deploy/helm/collab-editor/values-dev.yaml` run with dev credentials and a hand-pushed image (the Deploy workflow cannot do it: it runs for `main` only and the #281 guard refuses other commits). Do it while no Deploy run for `main` is queued, or its deploy-dev would redeploy `main`. On a throwaway branch add a statement that fails, `SELECT 1/0;`, to `backend/db/schema.sql` and raise `-- schema-version` by one; it must fail so that nothing stays in the shared dev database. Expect: the Job fails, `kubectl -n collab-dev get pods` shows the old pod Ready on the old image, the script prints the Job state and reason and (outside CI) the logs, `helm -n collab-dev status collab-editor` is back on the previous revision, and prod is never reached. Delete the branch, deploy `main` again and record how the failure was made on #295.

## First setup

Needs the AWS profile `collab`, Terraform, Helm 4, kubectl, jq and Docker.

1. `infra/bootstrap` creates the state bucket and the budget alert. Set `TF_VAR_budget_alert_email`; never commit it.
2. `infra/environments/prod`: run `terraform init -backend-config="bucket=<state bucket>"`, then `terraform plan`, have it approved, then `terraform apply`.
3. In GitHub, set the secrets `AWS_DEPLOY_DEV_ROLE_ARN` and `AWS_DEPLOY_ROLE_ARN` (outputs `github_deploy_dev_role_arn` and `github_deploy_role_arn`) and the `production` environment as in "Production environment (#296)" below: deployment branches `main` only, required reviewers, "Prevent self-review" on.
4. Push an image to ECR, then run `AWS_PROFILE=collab scripts/deploy-eks.sh <sha> collab-prod` once as a cluster admin. This also creates the namespaces, the CI permissions and Traefik, which the workflow cannot do.
5. Run `AWS_PROFILE=collab scripts/setup-dev-db.sh` once. It creates the dev database and its user `collab_dev`, which cannot connect to the prod database.

## Production environment (#296)

Three layers keep prod credentials away from any branch but `main`:

| Layer | Where | What it allows |
|---|---|---|
| GitHub environment `production` | repository Settings (owner) | deployment branches `main` only; a required reviewer approves, never the person who started the run |
| `deploy-prod` guard | `scripts/prod-env-guard.sh`, first step after checkout in `deploy.yml` | refuses, before any AWS access, a run whose `GITHUB_REF` is not `refs/heads/main` or whose workflow is not `deploy.yml@refs/heads/main`, and refuses while the environment settings above are missing (no branch policy, other branches, no reviewers, self-review allowed). Admin bypass on gives a warning only. Tests: `scripts/test-prod-env-guard.sh` (CI job `workflows`) |
| AWS trust of `collab-editor-prod-github-deploy` | `infra/environments/prod/oidc.tf` | `StringEquals` on `sub` = `repo:L0nelyG0d@161339364/collab-editor@1485008150:environment:production`, `ref` = `refs/heads/main` and `job_workflow_ref` = `L0nelyG0d/collab-editor/.github/workflows/deploy.yml@refs/heads/main`. A workflow on another branch gets no prod credentials even if the environment lets it in. Tests: `infra/environments/prod/tests/test_github_oidc_trust.py` (Oncall workflow, `terraform-validate`) |

The guard is in `main`'s workflow, so a branch's own workflow can drop it; the environment's branch policy and the AWS trust are what stop such a branch. The `job_workflow_ref` claim carries the repository's name: after a rename, update `github_repository` in `variables.tf` and apply, or prod deploys fail at the AWS login.

### Owner steps (once; the merge alone changes nothing in GitHub or AWS)

Do 1 and 2 before the merge: once merged, `deploy-prod` refuses to run until they are done (the current settings fail the guard).

1. **Settings > Environments > production > Deployment branches and tags:** "Selected branches and tags", add the rule `main` (type Branch), and remove every other rule.
2. **Same page, Required reviewers:** keep the reviewers and tick "Prevent self-review". From then on, the person whose push to `main` started the run cannot approve it: another reviewer must. **Allow administrators to bypass configured protection rules:** untick it (recommended), or keep it and record the reason on #296; the guard prints a warning while it is on.
3. Check:

   ```sh
   gh api repos/L0nelyG0d/collab-editor/environments/production \
     --jq '{branch_policy: .deployment_branch_policy, admins_bypass: .can_admins_bypass, reviewers: [.protection_rules[] | select(.type == "required_reviewers") | {prevent_self_review, n: (.reviewers | length)}]}'
   # branch_policy {"protected_branches":false,"custom_branch_policies":true}, prevent_self_review true, n >= 1
   gh api repos/L0nelyG0d/collab-editor/environments/production/deployment-branch-policies --jq '[.branch_policies[] | {name, type}]'
   # [{"name":"main","type":"branch"}]
   ```

4. **AWS trust of the prod role** (plan, approval, apply; only this resource, because the prod state holds other changes that are not applied yet, see #297):

   ```sh
   cd infra/environments/prod
   terraform plan -target=aws_iam_role.github_deploy
   # Expected: aws_iam_role.github_deploy updated in place, assume_role_policy only:
   #   + "token.actions.githubusercontent.com:job_workflow_ref" = "L0nelyG0d/collab-editor/.github/workflows/deploy.yml@refs/heads/main"
   #   + "token.actions.githubusercontent.com:ref"              = "refs/heads/main"
   # 0 to add, 1 to change, 0 to destroy. The dev role shows no change.
   terraform apply -target=aws_iam_role.github_deploy
   aws iam get-role --profile collab --role-name collab-editor-prod-github-deploy \
     --query 'Role.AssumeRolePolicyDocument.Statement[0].Condition.StringEquals'
   ```

   It can be applied before or after the merge: today's `deploy.yml` on `main` already sends these claims. If the next `deploy-prod` fails at "configure-aws-credentials" with `Not authorized to perform sts:AssumeRoleWithWebIdentity`, put the old trust back with `git checkout e692e5c -- oidc.tf` (only this file: an older `variables.tf` lacks variables that `main` uses now) and the same targeted apply, and report it on #296.
5. Watch the next Deploy run: "Refuse a run outside main or a loose production environment" prints `prod-env-guard: deploy.yml on refs/heads/main; ...`, and the approval is given by someone other than the person who pushed.

## Domain and HTTPS

`collabeditor.com` is registered at Porkbun (2026-12-14, one year, auto-renew off); the account belongs to the user. Terraform manages its Route 53 zone; the values are in `infra/environments/prod/dns.auto.tfvars`. Each step is a plan, an approval, then an apply.

1. With `hosted_zone_name` set, apply and read `terraform output name_servers`. In Porkbun, Domain Management, replace the authoritative name servers with those four.
2. Wait until `dig +short NS collabeditor.com` returns them.
3. Set `domain_name`, then apply again: it adds the ACM certificate, its validation records, the HTTPS listener (HTTP then redirects) and the A record to the ALB.

The certificate and the HTTPS listener were created in the console and imported (`terraform import`), because ACM `RequestCertificate` and ELB `CreateListener` with a certificate fail with the CLI credentials of `aws login`. Never apply the HTTP redirect before the HTTPS listener answers: the redirect alone takes prod down.

HSTS (#277): Traefik sends `Strict-Transport-Security: max-age=31536000; includeSubDomains` through a `headers` Middleware in the chart (`ingress.hsts` in `values.yaml`; `forceSTSHeader`, because TLS ends at the ALB). It is the first middleware of every Ingress (#284): Traefik runs the chain in order and the rate limit answers its 429 itself, so a middleware after it never sees that response. `includeSubDomains` is on since #289 (every subdomain is HTTPS only); `preload` stays off. A new subdomain must serve HTTPS from its first day. Check after a deploy with `curl -sI https://collabeditor.com | grep -i strict`. `make test-chart` renders the chart and checks it. SSL Labs (2026-12-15): A+ on both ALB addresses, see `docs/infra/tls-proof.png`. To roll HSTS back, serve `max-age=0` over HTTPS (set `ingress.hsts.maxAge: 0`) rather than removing the header, so browsers forget the pin.

Compression (#341, §3.3): Traefik compresses responses through a `compress` Middleware on the app Ingress (`ingress.compress` in `values.yaml`): Brotli first, then gzip, for bodies of 1024 bytes or more. The chain is HSTS, the rate limit, then compress, so a rejected request is never compressed; the `obs.` redirect's 302 carries only its status text and gets no compress. Traefik leaves a response alone when it already has a `Content-Encoding`: the server sends its precompressed `.gz` assets itself (`backend/static.go`) to a client that accepts gzip, so `Accept-Encoding: gzip` alone does not show whether Traefik compresses. Check after a deploy with Brotli, which only Traefik speaks:

```sh
asset="$(curl -s https://collabeditor.com/ | grep -o '/assets/[^"]*\.js' | head -1)"
curl -s -o /dev/null -D - -H 'Accept-Encoding: br' "https://collabeditor.com$asset" | grep -i '^content-encoding'   # br
curl -s -o /dev/null -D - -H 'Accept-Encoding: gzip' "https://collabeditor.com$asset" | grep -i '^content-encoding' # gzip
```

WebSocket sync (`wss://…/api/documents/{id}/ws`) passes through uncompressed: the upgrade answer has no body and Traefik hands the connection over as it is. After a deploy, open one document in two browsers and check that edits appear in both. To turn compression off, set `ingress.compress.enabled: false`. `make test-chart` (check 13) renders and checks it.

### Hostnames (#289, #250)

All four names are Route 53 alias A records to the one ALB, which ends TLS with one certificate for `collabeditor.com` and `*.collabeditor.com`; Traefik routes by Host.

| Host | Served by | Set in |
|---|---|---|
| `collabeditor.com`, `api.collabeditor.com` | the `collab-prod` release (same app, same API) | `ingress.hosts` in `values-prod.yaml` |
| `dev.collabeditor.com` | the `collab-dev` release | `ingress.hosts` in `values-dev.yaml` |
| `obs.collabeditor.com` | a 302 from Traefik to the CloudWatch RED dashboard (AWS console login protects it) | `obs.redirectURL` in `values-prod.yaml` = `terraform output red_dashboard_url`; empty renders nothing |
| any other Host | Traefik 404, except the exact path `/healthz` | `ingress.healthCheckRoute` in `values-prod.yaml`: the ALB health check sends the node IP as Host |

Route check (#250): every release needs `ingress.hosts`. Outside `collab-prod` the chart refuses production's hosts (`collab.productionHosts` in `templates/_helpers.tpl`), any `*.elb.amazonaws.com` name, wildcards and `healthCheckRoute`, so no other release can outrank production for its traffic. On top of that list, outside `collab-prod` a host's first label (in `ingress.hosts` and the obs redirect's `obs.host`) must be `dev` (in `collab-dev` only) or start with `loadtest`, both refused in `collab-prod` (#242, section Load-test window), so a production host added later is safe even before it is listed. A new production host goes into `collab.productionHosts`, `values-prod.yaml` and `local.subdomains` in `infra/environments/prod/main.tf`. The ALB DNS name is no longer served (Traefik 404).

### Import the wildcard certificate (#289, owner step)

The owner created the certificate `collabeditor.com` + `*.collabeditor.com` (`aafbb1a9-7058-4207-be1b-53625f0402dd`) in the console and made it the HTTPS listener's default; the old one (`a2868601-21ab-4add-8739-33e81c764546`, apex only) is still in Terraform state. **Until this import, a plan replaces the certificate** (`RequestCertificate`, which fails from the CLI) and points the listener back at the old one: do not apply before it. The import only changes state; nothing in AWS changes, and the old certificate stays in ACM and on the listener as an extra certificate.

```sh
cd infra/environments/prod
terraform state pull > "$HOME/prod-before-289.tfstate"     # backup; holds secrets, delete afterwards
terraform state rm 'aws_acm_certificate.app[0]'             # forget the old certificate (AWS untouched)
terraform import 'aws_acm_certificate.app[0]' \
  arn:aws:acm:ap-southeast-2:107651266282:certificate/aafbb1a9-7058-4207-be1b-53625f0402dd
terraform plan
```

Expected plan for #289 (checked against a copy of the state, 2026-12-15): the certificate is updated in place (tags only; domain, SANs and validation records match), `aws_acm_certificate_validation.app[0]` is replaced (it points at the new ARN; Terraform-only, it just waits for `ISSUED`), the three `aws_route53_record.subdomain` records are created, the validation record and both listeners show no change. The same plan also holds changes of other issues that are not applied yet: `aws_cloudwatch_dashboard.red` (#115; the `obs.` redirect goes to it), the RDS log export (#141) and the on-call Lambda and its policy. To apply only #289 and the dashboard:

```sh
terraform apply -target=aws_acm_certificate.app -target=aws_acm_certificate_validation.app \
  -target=aws_route53_record.subdomain -target=aws_cloudwatch_dashboard.red
```

If the import fails, put the old certificate back with `terraform import 'aws_acm_certificate.app[0]' <old arn>` (or `terraform state push` the backup). Check afterwards: `dig +short api.collabeditor.com dev.collabeditor.com obs.collabeditor.com` gives the ALB addresses; `curl -sI https://api.collabeditor.com/healthz` is 200; `curl -sI https://dev.collabeditor.com/healthz` is 200 after the dev deploy; `curl -sI https://obs.collabeditor.com` is 302 to the dashboard.

The zone has `prevent_destroy`: a new zone gets new name servers, so the registrar would have to be changed again.

## Roll back

Helm rolls back by itself when a new pod does not become ready. If a bad version is already running:

```sh
aws eks update-kubeconfig --profile collab --region ap-southeast-2 --name collab-editor-prod
helm -n collab-prod history collab-editor
helm -n collab-prod rollback collab-editor <revision> --wait
```

Then revert the commit on `main`, or the next deploy brings the fault back. The schema is not rolled back, so schema changes must stay additive.

## Traefik

Traefik (`deploy/k8s/traefik-values.yaml`, #187) runs **2 replicas** with a PodDisruptionBudget of `maxUnavailable: 1`, requests 100m CPU / 256Mi and a 768Mi limit each (about 500 MB for 10,000 proxied WebSockets in all, so one replica can carry them all while the other restarts). A rollout replaces one pod at a time with no surge pod. On SIGTERM a pod keeps accepting for 5 s, gives open requests 30 s, and then closes its WebSockets; those clients reconnect through the other replica, whose sockets are not touched.

Only `scripts/deploy-eks.sh` run as a cluster admin (without `DEPLOY_APP_ONLY`) installs or upgrades Traefik; the Deploy workflow does not. To apply a change of the values file (owner step, $0):

```sh
helm upgrade --install traefik traefik/traefik --version 43.1.0 \
  -n traefik --create-namespace -f deploy/k8s/traefik-values.yaml --rollback-on-failure --wait --timeout 5m
kubectl -n traefik get pods,pdb      # 2 pods Running, PDB ALLOWED DISRUPTIONS 1
```

Check that losing one pod keeps the site up: in one terminal `while true; do curl -s -o /dev/null -w "%{http_code} %{time_total}\n" --max-time 5 "$PROD_URL/healthz"; sleep 0.5; done`, in another `kubectl -n traefik delete pod <one of the two>`. The loop must not show a failure longer than the ALB health check interval, and only the sockets of that pod reconnect.

Room: on today's single `t3.small` node the second replica is the 9th of 11 pods (`_docs/alerts.md`, "Pod capacity"). It needs no new node; PgBouncer (#186) or a second app replica does (#188).

**Do not roll Traefik while an app rolls.** A Traefik rollout has no surge pod, but the old pod keeps its pod slot while it drains (up to 35 s: 5 s accepting, 30 s for open requests), and its replacement is created at once. So Traefik rolling during the rollouts of both `collab-prod` and `collab-dev` needs a 12th slot on the 11-pod node: the new Traefik pod stays `Pending` until the old one exits (up to 35 s, with one Traefik replica serving), and an app surge pod can be the one left waiting instead. Upgrade Traefik only when no Deploy workflow run is in progress (`kubectl -n collab-prod rollout status deploy/collab-editor` and the same for `collab-dev` both report complete). `scripts/deploy-eks.sh` as a cluster admin upgrades Traefik with `--wait` before it rolls its own app, so it does not overlap itself; a Deploy workflow run started meanwhile can. #188 (more pods per node, or more nodes) removes the limit.

**The edge rate limit is per Traefik replica.** `ingress.rateLimit` (50 requests/s average, burst 100 per client address) is counted in memory by each replica, and the NodePort Service spreads one client's connections over both, so a client gets up to 2 x 50 / 2 x 100. A cluster-wide limit would need Redis (out of scope, #176).

## Load-test window (edge rate limit)

A load generator on a few addresses sends hundreds of requests per second from each, so at 50 per address the test would measure the edge limiter, not the app. `deploy/helm/collab-editor/values-loadtest-edge.yaml` raises `ingress.rateLimit` to 2000 / 4000 (per Traefik replica) for one test window. Production keeps 50 / 100:

- The chart fails in `collab-prod` for any `ingress.rateLimit` above 50 / 100, whatever the file is called and whether it came from a file or `--set` (the ceiling is in `templates/_helpers.tpl`, not in values). Only a reviewed chart change can move it.
- `scripts/deploy-eks.sh` refuses, before any AWS call, a file named `values-loadtest*.yaml` (this overlay, or `values-loadtest.yaml` with the app limits of #183) or flagged `loadTest: true` for `collab-prod`, and the chart refuses `loadTest: true` there too. Both overlays carry the flag. `deploy-eks.sh` also renders the chart with the exact files and namespace of the deploy, so the chart's check stops a renamed or unflagged copy too.
- The Helm workflow (`scripts/helm-render-test.sh`, `make test-helm`) checks all of this on every change to the chart, the script or the Traefik values.

A load test never gets production traffic or production secrets (#242):

- **Its own hosts.** Every release names its hosts (`ingress.hosts`); a route without one is refused (#250, section "Hostnames"). Outside `collab-prod` a host's first label must also be `dev` or start with `loadtest` (`dev.<domain>`, `loadtest.<domain>`), and `collab-prod` refuses both, so no other release can name a host production is served on, today's or a later one (`collab.route.check` in `templates/_helpers.tpl`; `obs.host` goes through the same per-host rule, `collab.route.checkHost`). `dev.*` belongs to `collab-dev`, which runs the load-test overlays on its own host; any other namespace, such as `collab-loadtest`, needs `loadtest*.` hosts only, so it takes neither production's nor dev's traffic. Traefik sends only requests for that host to the load test (checked with Traefik 3.6.25: other hosts went to production, `loadtest.collab.invalid` to the load test). `loadtest.collabeditor.com` is covered by the wildcard certificate; without a Route 53 record the generators send it as the `Host` header (and SNI) to the ALB's address.
- **Its own runtime secret and database.** `scripts/deploy-eks.sh` gives the production secret to `collab-prod` only. A namespace other than `collab-dev` and `collab-prod` must name its own Secrets Manager secret in `NAMESPACE_RUNTIME_SECRET_ID` (not the production one, by id, name or ARN). Outside `collab-prod` the script checks that secret before anything in the cluster changes, and stops otherwise (#249):
  - `DATABASE_URL` must be `postgres://<db>:<password>@<host>[:port]/<db>?<params>` with the namespace's own database and user (`collab-loadtest` -> `collab_loadtest`, like `collab_dev`). pgx applies `dbname`, `database`, `user`, `password`, `host`, `port`, `service` and `options` from the query over the path and the user, so only `sslmode`, `connect_timeout`, `application_name` and `pool_*` are allowed there, with plain values; an encoded key, a fragment, several hosts or another scheme are refused too.
  - `JWT_SECRET` must be its own: the script reads production's secret too and compares the SHA-256 digests of the two `JWT_SECRET`s (no value is printed). A copy of production's would make every cookie issued on the load-test host a production session of the user with the same id. Make the secret from scratch, not as a copy of production's, with a new value such as `openssl rand -base64 48`. An admin's deploy of `collab-dev` is compared the same way; the Deploy workflow's dev deploy is not, because its role may read only the dev parameter (whose `JWT_SECRET` is Terraform's own `random_password.jwt_dev`).

Where the paid load-test tiers run is an owner decision (`docs/load-testing/README.md`, "Rate limits"): against production with its 50 / 100 per address, in `collab-dev` on `dev.collabeditor.com` (its own database and secret already exist), or in a load-test namespace with the steps below.

Open the window (owner step, after approval; the database, its user and the secret are made the way `scripts/setup-dev-db.sh` makes `collab_dev`):

```sh
kubectl create namespace collab-loadtest
# Its own host; production's /healthz catch-all and obs redirect are prod-only.
printf 'ingress:\n  hosts: [loadtest.collabeditor.com]\n  healthCheckRoute: false\nobs:\n  redirectURL: ""\n' > /tmp/loadtest-host.yaml
NAMESPACE_RUNTIME_SECRET_ID=<the namespace's own secret> \
  scripts/deploy-eks.sh <git-sha> collab-loadtest \
  deploy/helm/collab-editor/values-prod.yaml \
  deploy/helm/collab-editor/values-loadtest-edge.yaml /tmp/loadtest-host.yaml
kubectl -n collab-loadtest get middleware collab-editor-ratelimit -o jsonpath='{.spec.rateLimit}'   # average 2000
kubectl -n collab-loadtest get ingress collab-editor -o jsonpath='{.spec.rules[*].host}'           # loadtest.collabeditor.com only
```

Close it when the window ends: remove the release, so neither its Ingress nor its Middleware stays behind, and the namespace made for it:

```sh
helm -n collab-loadtest uninstall collab-editor --wait
kubectl delete namespace collab-loadtest
kubectl get ingress -A        # only collab-prod's (and dev's, if it has a route)
```

For a namespace that stays (for example `collab-dev` on `dev.collabeditor.com`), deploy the same SHA again without the overlay instead, and check that `average` is back to 50 and `burst` to 100.

## Node autoscaling

Issue #188 (plan #176, section 6). The node group grows from `node_min_size` (1) to `node_max_size` when pods are Pending and shrinks back when nodes are idle. Parts: node group bounds (`infra/environments/prod/main.tf`, `variables.tf`), the managed `vpc-cni` add-on with prefix delegation, the `metrics-server` and `eks-pod-identity-agent` add-ons and the autoscaler's IAM role (`infra/environments/prod/autoscaling.tf`), and the Cluster Autoscaler itself (`deploy/k8s/cluster-autoscaler.yaml`). Every step below is an owner step and changes AWS.

**Cost** (ap-southeast-2 on-demand list prices, read 2026-12-14; check them against the AWS price list before approving). One extra `t3.small` node: EC2 $0.0264/h + public IPv4 $0.005/h (the nodes have public IPs, no NAT) + 20 GiB gp3 about $0.0026/h = **about $0.034/h, about $25/month** if it stays up. The add-ons and the IAM role are free; their pods use node capacity.

| `node_max_size` | Idle | Worst case if left scaled out all month | Example: 4 h load window at the cap |
|---|---|---|---|
| 1 | $0 extra (no autoscaling) | $0 | - |
| **2 (default)** | $0 extra | about +$25/month | about $0.14 |
| 3 | $0 extra | about +$50/month | about $0.27 |
| 4 (50K-100K tiers) | $0 extra | about +$75/month | about $0.41 |
| 6 (validation limit) | $0 extra | about +$125/month | about $0.68 |

A node the autoscaler adds lives at least about 20 minutes (10 minutes before it may be judged unneeded, then 10 minutes unneeded), so each burst costs at least about $0.01. Billing alerts are not caps: only `node_max_size` caps the spend.

**Capacity per `t3.small`.** About 1.9 vCPU (`1930m`) and 1.4 GiB allocatable: Capacity minus 376Mi kube-reserved and the 100Mi eviction threshold. Prefix delegation raises the pod limit to 110 but does not change that reservation (Apply, step 7, with the numbers to stop at). Requests at idle once #230 (PgBouncer, enabled) and #236 (Traefik x2) are live and this is applied: about 0.95 vCPU and 1.36 GiB on 15 pods (prod app 128Mi, dev app 96Mi, Traefik 2 x 256Mi, PgBouncer 3 x 32Mi, CoreDNS 2 x 70Mi, Alloy 128Mi, metrics-server 200Mi, Cluster Autoscaler 96Mi, plus the aws-node, kube-proxy and pod-identity DaemonSets). That is more than 11 pods, so prefix delegation is needed; it still fits one node, but a rollout surge pod can add a second node for about 20 minutes (cents). Terraform sets metrics-server to 1 replica (#317; the add-on's own default is 2, and then idle needs 2 nodes, +$25/month): after the apply `kubectl -n kube-system get deploy metrics-server` must show 1/1. The 100K tier (6 app pods at 500m/384Mi, #189) needs about 3.9 vCPU and 3.5 GiB: 3 nodes at about 85% memory, **4 recommended**.

### Apply (owner)

Profile `collab`, region `ap-southeast-2`, kube context of `collab-editor-prod`. Do the node roll (steps 4-8) in a quiet window: it restarts the single app pod. Have `jq` at hand.

1. Check that nothing is installed already by hand: `aws eks list-addons --cluster-name collab-editor-prod`. If `vpc-cni`, `metrics-server` or `eks-pod-identity-agent` is listed, import it first, for example `terraform -chdir=infra/environments/prod import 'aws_eks_addon.vpc_cni' collab-editor-prod:vpc-cni`. Also `kubectl -n kube-system get deploy metrics-server cluster-autoscaler` must answer NotFound for both.
2. `terraform -chdir=infra/environments/prod plan` (add `-var node_max_size=4` only for a load-test window). It must show exactly: **8 to add** (`aws_ec2_subnet_cidr_reservation.prefix[0]` and `[1]`, `aws_eks_addon.vpc_cni`, `aws_eks_addon.pod_identity_agent`, `aws_eks_addon.metrics_server`, `aws_iam_role.cluster_autoscaler`, `aws_iam_role_policy.cluster_autoscaler`, `aws_eks_pod_identity_association.cluster_autoscaler`), **1 to change** (`aws_eks_node_group.main`: `scaling_config.max_size` 1 -> 2, in place), **0 to destroy**, plus the two new outputs. If anything says "must be replaced", stop. Post the plan summary on #188, then apply after approval.
3. What the apply does to running pods: first the two subnet CIDR reservations (#254, `10.42.0.128/25` and `10.42.1.128/25`, type `prefix`) keep single addresses out of the upper half of each public subnet; addresses already there stay. Then the `vpc-cni` add-on takes over the existing `aws-node` DaemonSet (OVERWRITE) and restarts it once; running pods keep their IPs and traffic, new pods wait a few seconds for an IP. The max size change replaces no node. The two new add-ons start 2 pods (one metrics-server, one Pod Identity agent per node). **No downtime.** Prefix delegation applies to new IPs at once, but the existing node keeps its 11-pod limit until it is replaced.
4. Baseline of the old node (#251), before anything moves:
   ```sh
   OLD=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')   # the only node
   kubectl describe node "$OLD" | grep -E -A7 '^(Capacity|Allocatable|Allocated resources):'
   kubectl get --raw "/api/v1/nodes/$OLD/proxy/configz" | jq '.kubeletconfig | {maxPods, kubeReserved, evictionHard}'
   ```
   Expected: `maxPods` 11, `kubeReserved` memory `376Mi` and cpu `70m`, `evictionHard` `memory.available` `100Mi`, so Allocatable memory = Capacity memory - 476Mi, about 1.4 GiB (about 1,450,000Ki), and Allocatable cpu `1930m`. Write down Allocatable memory (**A**) and the memory Requests under "Allocated resources" (**R**).
5. Put up the roll gate: a PodDisruptionBudget that allows no eviction, for every pod, in every namespace that has pods on the old node. EKS drains through the eviction API, so while the gate is up the old node keeps all its pods and keeps serving (a pod with two PDBs cannot be evicted either).
   ```sh
   for ns in $(kubectl get pods -A --field-selector spec.nodeName="$OLD" -o jsonpath='{range .items[*]}{.metadata.namespace}{"\n"}{end}' | sort -u); do
     kubectl -n "$ns" apply -f - <<'EOF'
   apiVersion: policy/v1
   kind: PodDisruptionBudget
   metadata:
     name: node-roll-gate
     labels:
       collab-editor/node-roll-gate: "true"
   spec:
     maxUnavailable: 0
     selector: {}    # every pod in the namespace (policy/v1)
   EOF
   done
   kubectl get pdb -A -l collab-editor/node-roll-gate   # one per namespace, ALLOWED DISRUPTIONS 0
   ```
6. Roll the node so that it comes up with the higher pod limit: `aws eks update-nodegroup-version --cluster-name collab-editor-prod --nodegroup-name primary`; note the update id it prints. EKS writes a new launch template version (now with max pods 110), starts a new node, marks the old one unschedulable and then tries to evict its pods: the gate refuses, and EKS retries for up to 15 minutes before it fails the update with `PodEvictionFailure`. Watch `kubectl get nodes -w` until the new node is `Ready` and the old one shows `SchedulingDisabled`, then do step 7 within 10 minutes. If EKS answers that the node group is already at the latest version, do not roll by hand (a node added by scaling uses the current launch template, which still says 11 pods): lower the gate (step 8), go on from step 9 (with 11 pods per node the autoscaler adds a second node once they are used up, about +$25/month while it stays) and roll with the next EKS AMI release.
7. Check the new node before the old one may drain:
   ```sh
   NEW=<the new node from kubectl get nodes>
   kubectl describe node "$NEW" | grep -E -A7 '^(Capacity|Allocatable):'
   kubectl get --raw "/api/v1/nodes/$NEW/proxy/configz" | jq '.kubeletconfig | {maxPods, kubeReserved}'
   ```
   Expected for a `t3.small` in this managed node group (AL2023, `nodeadm`): Capacity `pods: 110`, `maxPods` 110, `kubeReserved` memory still **`376Mi`** and cpu `70m`, so Allocatable memory equals **A** to within a few MiB (about 1,450,000Ki) and Allocatable cpu is `1930m`. Reason: `nodeadm` reserves 11 MiB per pod + 255 MiB, counting the pods from the instance type's network interfaces (3 x (4 - 1) + 2 = 11 for a `t3.small`), not from the 110 that EKS writes into the kubelet config (amazon-eks-ami `nodeadm/internal/kubelet/config.go` and `eni_max_pods.go` at commit `21ef663`, read 2026-12-15; EKS User Guide, "How maxPods is determined"). Go on to step 8 only if Allocatable memory is at least **R**.
   **Stop** if `kubeReserved` memory is **`1465Mi`** (11 x 110 + 255: `nodeadm` falls back to 110 pods when it cannot read the instance type) or Allocatable memory is below **R** for any other reason. At `1465Mi` Allocatable memory is about 1,115,000Ki lower than **A**, about 335,000Ki (0.3 GiB): the drained pods would stay Pending. Leave the gate up and:
   - wait until `aws eks describe-update --name collab-editor-prod --nodegroup-name primary --update-id <id>` shows `Failed` (`PodEvictionFailure`, at most 15 minutes after the cordon), then `kubectl uncordon "$OLD"`. The old node kept every pod and stayed in the ALB target group the whole time;
   - `terraform -chdir=infra/environments/prod apply -var vpc_cni_prefix_delegation=false`, then repeat steps 6 to 8 with the gate still up: the next launch template version says 11 pods again, so the check now expects `pods: 11` and Allocatable memory = **A**, and lowering the gate drains both the old node and the failed one;
   - post the numbers on #188 and leave out the autoscaler: a higher pod limit on a `t3.small` then needs a launch template with a custom AMI, which replaces the node group (EKS cannot add a launch template to a group created without one).
8. Lower the gate: `kubectl delete pdb -A -l collab-editor/node-roll-gate`. EKS now drains the old node and terminates it: **expected interruption about 1 minute** while the single app pod (and, before #236, the single Traefik pod) restarts on the new node; open editors reconnect by themselves. `aws eks wait nodegroup-active --cluster-name collab-editor-prod --nodegroup-name primary`, then `kubectl get nodes` shows one node and `kubectl get pods -A --field-selector status.phase=Pending` shows nothing.
9. `kubectl top nodes` and `kubectl top pods -A` answer (metrics-server).
10. Check the Auto Scaling group tags the IAM policy relies on: `aws autoscaling describe-tags --filters Name=auto-scaling-group,Values=$(terraform -chdir=infra/environments/prod output -raw node_group_asg_name)` must list `eks:cluster-name` = `collab-editor-prod`, `eks:nodegroup-name` = `primary`, `k8s.io/cluster-autoscaler/enabled` and `k8s.io/cluster-autoscaler/collab-editor-prod`.
11. Install the autoscaler, only now that the roll is over (during the gate it could remove the new node, empty for up to 15 minutes, as unneeded): `kubectl apply -f deploy/k8s/cluster-autoscaler.yaml`, then `kubectl -n kube-system logs deploy/cluster-autoscaler | grep -iE 'error|forbidden|AccessDenied'` must print nothing after a minute, and `kubectl -n kube-system get cm cluster-autoscaler-status -o yaml` must show `autoscalerStatus: Running` and the node group with max size 2 (or the cap you set). `Initializing` after a minute means it still waits for a cache: the log names what it may not list (#321).
12. Scale test (acceptance criteria of #188): request more CPU than the node has free, then delete it.
    ```sh
    kubectl create namespace ca-test
    kubectl -n ca-test create deployment fill --image=registry.k8s.io/pause:3.10 --replicas=1
    kubectl -n ca-test set resources deployment fill --requests=cpu=1200m,memory=64Mi
    kubectl get nodes -w            # a second node is Ready within about 5 minutes
    kubectl delete namespace ca-test
    kubectl get nodes -w            # the extra node is gone within about 15-20 minutes
    ```
    Record the times on #188. The node count never goes above `node_max_size`: with a cap of 2, a second `fill` pod would stay Pending.
13. IAM scope check: `aws iam simulate-principal-policy --policy-source-arn $(terraform -chdir=infra/environments/prod output -raw cluster_autoscaler_role_arn) --action-names autoscaling:SetDesiredCapacity --resource-arns 'arn:aws:autoscaling:ap-southeast-2:<account>:autoScalingGroup:*:autoScalingGroupName/some-other-asg'` must answer `implicitDeny`.
14. Room for prefixes (#254), now and before every raise of the cap: count the free aligned /28 blocks in each public subnet.
    ```sh
    for i in 1 2; do
      set -- $(aws ec2 describe-subnets --filters "Name=tag:Name,Values=collab-editor-prod-public-$i" --query 'Subnets[0].[SubnetId,CidrBlock]' --output text)
      aws ec2 describe-network-interfaces --filters "Name=subnet-id,Values=$1" --output json | python3 -c '
    import ipaddress, json, sys
    net = ipaddress.ip_network(sys.argv[1]); used = set(); taken = set()
    for eni in json.load(sys.stdin)["NetworkInterfaces"]:
        used |= {ipaddress.ip_address(a["PrivateIpAddress"]) for a in eni.get("PrivateIpAddresses", [])}
        taken |= {ipaddress.ip_network(p["Ipv4Prefix"]) for p in eni.get("Ipv4Prefixes", [])}
    reserved_by_aws = set(list(net)[:4] + [net[-1]])
    free = [b for b in net.subnets(new_prefix=28)
            if b not in taken and not any(a in b for a in used | reserved_by_aws)]
    upper = list(net.subnets(new_prefix=25))[1]
    print(net, "free /28:", len(free), "in the reservation:", sum(b.subnet_of(upper) for b in free), "prefixes in use:", len(taken))
    ' "$2"
    done
    ```
    A `/24` has 16 aligned `/28` blocks; AWS's own addresses spoil the first and the last, so at most 14 are free, 7 of them in the reservation. Each node takes 2-3 blocks (its used prefixes plus one spare, `WARM_PREFIX_TARGET = 1`), and the nodes are spread over both subnets. Before a cap of N, each subnet needs at least **3 x ceil(N / 2)** free blocks: 3 for the default 2, 6 for 4, 9 for 6. With fewer, keep the cap lower (or move the nodes to their own subnets, a separate change); record the counts on #188.

### Load-test windows

Raise the cap for the window and lower it after: check the free `/28` blocks first (Apply, step 14), then `terraform apply -var node_max_size=4`, run the tiers, then a plain `terraform apply` (back to 2). Terraform leaves the desired size to the autoscaler, so a max size below the current node count is refused by EKS (desired above max) or, if it goes through, removes nodes without a drain. So delete the load first, wait until `kubectl get nodes` shows one node again (about 20 minutes), then lower the cap.

### Roll back

- **Autoscaler only** (nothing else changes): `kubectl delete -f deploy/k8s/cluster-autoscaler.yaml`. The node count then stays where it is; set it with `aws eks update-nodegroup-config --cluster-name collab-editor-prod --nodegroup-name primary --scaling-config minSize=1,maxSize=2,desiredSize=1`.
- **Prefix delegation** (for example `InsufficientCidrBlocks`; for a new node with too little memory see Apply, step 7): `terraform apply -var vpc_cni_prefix_delegation=false`, then roll the node again behind the gate (Apply, steps 4 to 8; the check then expects `pods: 11`). Nodes created after that are back to 11 pods. Do not downgrade the VPC CNI below 1.9.0 while any node still has prefixes.
- **Everything** (#252: this order never deletes `aws-node`):
  1. Delete the autoscaler as above and bring the group to one node (the `update-nodegroup-config` command above; wait until `kubectl get nodes` shows one node).
  2. Turn prefix delegation off and roll the node, as in the bullet above, so that no node uses prefixes any more. After the revert Terraform no longer manages `aws-node`, which keeps the last settings the add-on gave it.
  3. `terraform -chdir=infra/environments/prod state show aws_eks_addon.vpc_cni | grep preserve` must print `preserve = true`. Terraform takes `preserve` from the state when it deletes the add-on; the first apply of #188 stores it. If it prints nothing or `false`, apply this branch's code once more before going on.
  4. Revert the PR on `main` and `terraform plan`: it must show 8 to destroy (the 2 subnet CIDR reservations, the 3 add-ons, the role, its policy, the Pod Identity association), the node group changed in place to max 1, 0 to add. Apply. EKS stops managing `vpc-cni` but leaves `aws-node` running as a self-managed DaemonSet, as before #188; `metrics-server` and the Pod Identity agent are deleted with their pods (`kubectl top` stops working).
  5. Check: `kubectl -n kube-system get ds aws-node` shows it ready on every node, and `aws eks list-addons --cluster-name collab-editor-prod` no longer lists `vpc-cni`.

### Troubleshooting

| Symptom | Look at |
|---|---|
| Pods Pending, no node added | `kubectl -n kube-system logs deploy/cluster-autoscaler`: `AccessDenied` means the Pod Identity association or the ASG tags (step 7); "max size reached" means `node_max_size`; "pod didn't trigger scale-up" lists why (a pod larger than one node never fits) |
| Extra node never removed | `kubectl -n kube-system get cm cluster-autoscaler-status -o yaml`; a pod with a PDB that allows no disruption, or with `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, keeps its node |
| New pods stuck in ContainerCreating with `failed to assign an IP address` | `kubectl -n kube-system logs ds/aws-node -c aws-node`: `InsufficientCidrBlocks` means no free /28 in that public /24 subnet: count them (Apply, step 14), lower the cap or roll back prefix delegation |
| `kubectl top` says Metrics API not available | `kubectl -n kube-system get pods -l app.kubernetes.io/name=metrics-server` and `aws eks describe-addon --cluster-name collab-editor-prod --addon-name metrics-server` |
| The app restarted on its own after a deploy | Expected while it has one replica: the autoscaler moved it off a node it removed. #189 (2+ replicas and a PDB) ends this |

## PgBouncer

An in-cluster PgBouncer (`deploy/helm/pgbouncer`, #186) can sit between the app and RDS, so RDS sees a fixed number of connections however many app pods run: 40 for `collab-prod` (2 replicas x 20), 10 for `collab-dev` (1 replica). It is **off by default**; while it is off the only changes in the cluster are that the runtime Secret also holds `DATABASE_LISTEN_URL` (the direct URL) and the app's pod template carries the annotation `collab-editor/database-route: "direct"` (the first deploy rolls the pods anyway, for the new image tag).

How it works:

- One release named `pgbouncer` per app namespace, image `edoburu/pgbouncer` (Docker Hub) pinned by digest in `values.yaml`, scanned with Trivy by the PgBouncer workflow (accepted findings with reasons and an expiry of 2027-03-01, never a CRITICAL: `.github/quality/pgbouncer-trivy.rego`).
- **Transaction pooling.** The app's pool (`DATABASE_URL`) goes through the Service `pgbouncer.<namespace>.svc.cluster.local:6432` in plain TCP (the pod network stays in the VPC's private subnets) with `default_query_exec_mode=cache_describe`. PgBouncer connects to RDS with TLS (`sslmode=require`, like the app did).
- **Session connections stay direct.** `DATABASE_LISTEN_URL` is always the direct RDS URL. Whatever needs one server session (the `LISTEN` connection of #184, a session-level advisory lock, a plain `SET`, a temporary table) must use it, never `DATABASE_URL`; the Semgrep rule `go-session-state-through-pool` fails a pull request that sends such state through the pool (#231). Today's locks are transaction-scoped (`pg_advisory_xact_lock` for the schema; the job queue of #193, which runs the trash purge, takes jobs with one `FOR UPDATE SKIP LOCKED` statement) and work through PgBouncer. Count one direct connection per app pod on top of the pools.
- **Password.** PgBouncer reads user, password, host and database from `DATABASE_LISTEN_URL` in the namespace's runtime Secret at pod start and writes its userlist into memory (`files/start.sh`). No password is in git, values, the ConfigMap or the logs. After a password change, re-run the deploy, then `kubectl -n <namespace> rollout restart deployment/pgbouncer`.
- **A PgBouncer pod that stops** (a rollout, a node drain, an eviction with a grace period) fails no app query (#234). Its preStop hook waits 5 s for the Service to drop the pod, then sends SIGTERM: PgBouncer (>= 1.23) stops taking new clients but keeps serving the ones it has, and exits once they have all disconnected. On the PgBouncer route the app chart sets `DB_MAX_CONN_LIFETIME` to `pgbouncer.maxConnLifetime` (30s, plus a tenth as jitter) instead of `db.maxConnLifetime`, so the pool closes each connection to the stopping pod within about 35 s and dials the other replica. Clients still connected after `drainSeconds` (45) get SIGINT, a fast exit that closes them; the next query on such a connection fails unless pgx finds it closed first, and a transaction still running at that moment is cut off and fails: pgx can hand out a connection until its lifetime ends, at most about 33 s after SIGTERM, so only a transaction longer than about 12 s (`drainSeconds` minus 33 s) can be cut (sync writes allow 10 s and the limiter 5 s; the hourly trash purge, with a 1-minute limit, can fail once and runs again the next hour). `terminationGracePeriodSeconds` (60) must be at least `drainSeconds` + 15 (the chart refuses less), and the lifetime must end within the drain (`scripts/pgbouncer-test.sh chart` checks it). `scripts/pgbouncer-test.sh stop` runs the app's pool against two replicas and runs the preStop hook in one of them mid-traffic. Not covered: a pod killed without its grace period (SIGKILL, OOM kill, a lost node); each pooled connection to it fails its next query once (`unexpected EOF`), then the pool dials the other replica. A rollout replaces one pod at a time and waits for each pod's drain: the Deployment's `minReadySeconds` (`rollout.minReadySeconds`, by default `drainSeconds` + 5 = 50 s; the chart refuses less) keeps a new pod from counting as available until the old pod it replaced has drained, so the next old pod is stopped only then. Each pod therefore takes about `drainSeconds` + 5 s longer to roll than before: about 2 minutes for prod's 2 replicas and 1 minute for dev, within the 5-minute `helm --wait` and `rollout status` of `deploy-eks.sh`.
- **Budget.** RDS `max_connections` on `db.t4g.micro` is about 80-110 (check: `SHOW max_connections`); prod and dev share it. Steady state: 40 + 10 + one `LISTEN` per app pod (up to 10 + 2) + admin = 62 + admin. A draining PgBouncer pod keeps its server connections until it exits (up to about 50 s) while its replacement already holds its own, so:
  - **Rollout:** one drain at a time (`minReadySeconds`, above), so one extra pool: prod 60, dev 20. Rolling one environment: at most 60 + 10 + 12 = 82 + admin, which can already pass the low end of the range; roll prod and dev at different times and check `SHOW max_connections` before switching PgBouncer on.
  - **Node drain:** the PodDisruptionBudget counts a pod as healthy once it is Ready and ignores `minReadySeconds`, so it allows the second eviction while the first pod still drains (a readiness delay would instead keep the new pod out of the Service for the whole drain). If both prod replicas are evicted in one drain window (both on the node being drained, the spread is only `ScheduleAnyway`; or two nodes drained at once), RDS sees prod 80 (2 x 20 draining + 2 x 20 new), plus dev 20, plus 12 + admin: about 112 + admin, above `max_connections` on `db.t4g.micro`. RDS then refuses the connections over the limit (`too many clients already`): new PgBouncer server logins and direct connections (`LISTEN`, the migrate Job) can fail for up to about 50 s. Avoid it: drain one node at a time (`kubectl drain` waits until each evicted pod has exited) and first check that the two replicas run on different nodes (`kubectl -n collab-prod get pod -l app.kubernetes.io/name=pgbouncer -o wide`; if not, `kubectl -n collab-prod rollout restart deployment/pgbouncer` usually spreads them), or lower `serverConnections` or move to a larger instance class before relying on node drains under load.
  - Change `serverConnections` in `values-<env>.yaml`, a multiple of `replicaCount`.

### Switch it on (owner step)

1. Try dev first: set `enabled: true` in `deploy/helm/pgbouncer/values-dev.yaml` and merge. The Deploy workflow's `scripts/deploy-eks.sh` then applies the runtime Secret with the direct URL, installs PgBouncer and waits for it, points `DATABASE_URL` at it and rolls the app (the pod annotation `collab-editor/database-route` changes to `pgbouncer`). The log line `deploy: database route pgbouncer` confirms it.
   If that deploy fails or is cancelled after the Secret points at PgBouncer, the script puts the direct URL back before it exits and says so (`deploy: ... runtime secret back on direct RDS`); if putting it back fails, it prints `could not put the runtime secret back on direct RDS`: then follow "Roll back to direct RDS" below (#244). A cancelled run is handled once the running command returns (a `helm --wait` can take up to 10 minutes).
2. Check it (commands below): `SHOW POOLS` lists the app's database; the app's `/healthz` is green; the smoke test passes.
3. Practise the rollback once on dev (below), then switch it on again.
4. Do the same with `values-prod.yaml` for `collab-prod`.

### Check it

```sh
ns=collab-prod   # or collab-dev
# Pools and clients. The password comes from the pod's own environment and is never printed.
kubectl -n $ns exec deploy/pgbouncer -- sh -c \
  'a="${PGBOUNCER_UPSTREAM_URL#*://}"; a="${a%%@*}"; PGPASSWORD="${a#*:}" psql -h 127.0.0.1 -p 6432 -U "${a%%:*}" pgbouncer -c "SHOW POOLS" -c "SHOW STATS"'
# Server connections per database on RDS (through PgBouncer, one transaction).
kubectl -n $ns exec deploy/pgbouncer -- sh -c \
  'a="${PGBOUNCER_UPSTREAM_URL#*://}"; d="${a#*/}"; a="${a%%@*}"; PGPASSWORD="${a#*:}" psql -h 127.0.0.1 -p 6432 -U "${a%%:*}" -d "${d%%\?*}" -c "SELECT datname, count(*) FROM pg_stat_activity WHERE datname IS NOT NULL GROUP BY 1"'
```

`sv_active + sv_idle` per pod stays at or below its pool (20 prod, 10 dev); `cl_waiting` above 0 for long means the pool is too small for the load.

### Roll back to direct RDS

- **Automatically, when the switch-on fails:** if the app's rollout fails after `DATABASE_URL` was pointed at PgBouncer (for example PgBouncer listens but cannot log in to RDS: its probes only check the port, #232), `deploy-eks.sh` puts the direct URL back, restarts the app and fails the deploy. PgBouncer stays installed; fix it, then deploy again.
- **With a deploy:** set `enabled: false` in `values-<env>.yaml` and deploy (merge, or re-run the Deploy workflow). `deploy-eks.sh` puts the direct URL back into `DATABASE_URL`, rolls the app, and then uninstalls the `pgbouncer` release.
- **Right now, without a deploy** (PgBouncer is broken): copy the direct URL over the pooled one and restart the app. No value is printed: kubectl's error is hidden too, because it would quote the Secret (#315). Restart only after `applied`:

  ```sh
  kubectl -n $ns get secret collab-editor-runtime -o json \
    | jq '.data.DATABASE_URL = .data.DATABASE_LISTEN_URL
          | del(.metadata.annotations, .metadata.managedFields, .metadata.resourceVersion,
                .metadata.uid, .metadata.creationTimestamp)' \
    | kubectl apply -f - >/dev/null 2>&1 && echo applied || echo 'NOT applied: do not restart the app'
  kubectl -n $ns rollout restart deployment/collab-editor
  kubectl -n $ns rollout status deployment/collab-editor
  ```

  Then set `enabled: false` in git too, or the next deploy switches PgBouncer back on.

### Local test

`make test-pgbouncer` (or `scripts/pgbouncer-test.sh`) runs the backend suite through the pinned image in transaction mode in front of a local PostgreSQL, checks the chart, the runtime Secret builder, the Trivy policy and `deploy-eks.sh`'s fallback to direct RDS after a failed app rollout (stubbed tools), and checks that `LISTEN` on the direct URL receives a `NOTIFY` sent through PgBouncer. The PgBouncer workflow runs the same in CI with a SCRAM password.

## Database parameters (#190)

The owner chose option A of #190: the load tiers run on `db.t4g.micro` ($0 extra) and `docs/load-testing/REPORT.md` reports the tier where it breaks and why. No larger class and no resize window. To show why, the instance gets its own parameter group (`aws_db_parameter_group.main` in `infra/environments/prod/main.tf`):

- `log_min_duration_statement = 250` (variable `db_log_min_duration_ms`, at least 100): statements slower than 250 ms go to the PostgreSQL log, exported to `/aws/rds/instance/collab-editor-prod/postgresql` (7 days).
- `log_parameter_max_length = 0`: those lines carry the SQL text but no parameter values (document updates, password hashes). The slow log is never on without it: `db_slow_query_log = false` (the fallback below) turns the slow log off (`-1`) and drops this parameter together (#350).
- `shared_preload_libraries = pg_stat_statements` (already the RDS default for postgres16; static, so pending-reboot).
- `max_connections` stays the class default (about 80-110; PgBouncer 40 + 10, one `LISTEN` per pod, admin headroom fit, see PgBouncer below).
- Performance Insights is not switched on: whether the Free Plan allows it on this class was not checked; the parameters above give the same answers for the report.

Cost: the group is free. CloudWatch Logs ingestion is free up to 5 GB a month, then about $0.50/GB (ap-southeast-2 list price, check the console); at 250 ms only slow statements are logged, so a normal day adds almost nothing; a load test that saturates the database can log many lines; raise `db_log_min_duration_ms` for that window if the log group grows fast.

### Apply (owner step)

When it takes effect (RDS `ModifyDBInstance`, `DBParameterGroupName`): the apply attaches the new group to the instance at once, whatever `apply_immediately` says; its parameters (dynamic and static) take effect only at a manual reboot, and the maintenance window never applies them. So the apply keeps `apply_immediately = false` (there is no variable for it any more): `true` would add nothing here and would also apply **every other pending modification** of the instance, which the plan cannot show (#350). The reboot restarts the instance prod and dev share: about 1-3 minutes in which both apps answer 503 on `/healthz` and their sockets reconnect. Do it outside a load test and tell the team.

1. Check that the instance has no pending modification. The output must be `{}` (or empty). Otherwise stop and post it on #190: that change belongs to another issue and is decided on its own, not mixed into this apply and reboot:

   ```sh
   aws rds describe-db-instances --db-instance-identifier collab-editor-prod --profile collab --region ap-southeast-2 \
     --query 'DBInstances[0].PendingModifiedValues'
   ```

2. Plan:

   ```sh
   cd infra/environments/prod
   terraform plan -out rds-190.plan
   ```

   Expected plan: `aws_db_parameter_group.main` is created (3 parameters); `aws_db_instance.main` is updated in place, only `parameter_group_name` from `default.postgres16` to the new group (no `apply_immediately` change); nothing is destroyed. Anything else in the plan belongs to other issues not applied yet: stop and compare with them. Post the plan summary on #190.

3. Apply, check, reboot:

   ```sh
   terraform apply rds-190.plan
   aws rds describe-db-instances --db-instance-identifier collab-editor-prod --profile collab --region ap-southeast-2 \
     --query 'DBInstances[0].[DBParameterGroups,PendingModifiedValues]'   # the new group, pending-reboot; PendingModifiedValues still {}
   aws rds reboot-db-instance --db-instance-identifier collab-editor-prod --profile collab --region ap-southeast-2
   aws rds wait db-instance-available --db-instance-identifier collab-editor-prod --profile collab --region ap-southeast-2
   ```

   `DBParameterGroups` then shows `in-sync`.

4. If the apply fails because RDS refuses `log_parameter_max_length` (the group is created before the instance is touched, so nothing changed on the instance): never remove that parameter alone, since the slow log would then carry every bound value. Plan and apply again with the slow log off instead, and reboot as above:

   ```sh
   terraform plan -var db_slow_query_log=false -out rds-190.plan
   ```

   Expected plan as in step 2, except that the group has 2 parameters and the group left tainted by the failed apply is replaced (it was never attached). Check step 1 again before this apply. The group then has `log_min_duration_statement = -1` and no `log_parameter_max_length`; `pg_stat_statements` (normalized statements, no values) still gives the slowest statements for the report. Record on #190 that the fallback was used, and keep `-var db_slow_query_log=false` in later plans until the group is changed again.

Then, as the master user `collab` in the `collab` database (for example from a pod: `kubectl -n collab-prod exec deploy/collab-editor -- ...` with `psql`, or any host in the VPC):

```sql
SHOW log_min_duration_statement;        -- 250ms (-1 with the fallback)
SHOW log_parameter_max_length;          -- 0 (not checked with the fallback)
SHOW shared_preload_libraries;          -- contains pg_stat_statements
SHOW max_connections;                   -- the class default; record it on #190
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
SELECT calls, round(mean_exec_time::numeric, 2) AS mean_ms, left(query, 80) FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 10;
```

`/healthz` of prod and dev must be 200 again without any manual step (the pools reconnect). The next `terraform plan` (with `-var db_slow_query_log=false` after the fallback) shows no change.

### Revert (owner step, #360)

Removing `parameter_group_name` from `aws_db_instance.main` is **no revert**: in `hashicorp/aws` 6.75.0 that argument is optional and computed, so Terraform keeps the custom group in state, the plan shows no change and the reboot would restart the shared instance for nothing. The revert sets the default group explicitly with `db_custom_parameter_group = false` (`parameter_group_name = "default.postgres16"`) and keeps `aws_db_parameter_group.main` defined (unattached, free), so the apply never destroys a group the instance still uses. `rds_parameters.tftest.hcl` (run `revert_sets_the_default_parameter_group`) checks that plan offline.

1. Pending check as in step 1 above: `PendingModifiedValues` must be `{}`, otherwise stop and post it on #190.
2. Plan:

   ```sh
   cd infra/environments/prod
   terraform plan -var db_custom_parameter_group=false -out rds-190-revert.plan
   ```

   Expected plan: `aws_db_instance.main` is updated in place, only `parameter_group_name` from the custom group (`collab-editor-prod-pg16-...`) to `default.postgres16`; nothing is created or destroyed. If `parameter_group_name` does not change, stop: the revert did not take. Add `-var db_slow_query_log=false` too if the fallback was used, so the custom group is not changed in the same apply.
3. Apply, check, reboot as in step 3 above (`terraform apply rds-190-revert.plan`). `DBParameterGroups` must show `default.postgres16`, `pending-reboot` before the reboot and `in-sync` after it; `/healthz` of prod and dev is 200 again.
4. Keep it reverted: until a PR on #190 sets the default of `db_custom_parameter_group` to `false` on `main`, pass `-var db_custom_parameter_group=false` to every plan, or the next apply attaches the custom group again. Only after step 3 shows `default.postgres16` `in-sync` may a later change delete `aws_db_parameter_group.main` (with the variable, and `parameter_group_name = "default.postgres16"` as a literal); its plan is 1 to destroy and nothing else. Never delete the group in the same apply as the switch.

## Troubleshooting

| Symptom | Look at |
|---|---|
| `jobs.batch ... is forbidden` | The deployer Role lacks `batch/jobs`: a cluster admin applies `deploy/k8s/deployer-rbac.yaml` (#295) |
| `deploy: migrate Job state and logs` in the run | The schema apply failed or timed out; the old pods still serve. The run shows the state and reason only; read the logs with `kubectl -n <ns> logs job/collab-editor-migrate`, fix `schema.sql`, deploy again |
| Deploy does not start | CI on `main` must be green; the workflow ignores pull requests |
| `image tag ... is not in ECR` | The build job failed, or the image was removed (ECR keeps the last 20) |
| Trivy fails the build | A CRITICAL finding, or a HIGH with a fix: update the base image or the dependency in a new commit (a re-run uses the same image). A CRITICAL without a fix blocks too: change the base image or drop the package. `could not be scanned` without a finding: the scanner failed, re-run |
| `ci-guard: CI on main for ... is ...` | A manual Deploy run for a commit without a green CI push run. Fix or re-run CI; the Deploy workflow then starts by itself |
| `DATABASE_URL does not point to collab_dev` | The SSM parameter `/collab-editor/dev/runtime` is wrong; it comes from Terraform. Dev was not deployed |
| `DATABASE_URL does not point to collab_<name>` or `needs its own runtime secret` | A namespace other than `collab-dev` and `collab-prod` needs `NAMESPACE_RUNTIME_SECRET_ID`, a secret of its own on its own database (section Load-test window). Nothing was applied |
| `has production's JWT_SECRET`, `has no JWT_SECRET` or `could not read production's JWT_SECRET` | The namespace's own secret needs a `JWT_SECRET` of its own, and the deploy must run where production's secret can be read (an admin) to compare them (section Load-test window). Nothing was applied |
| `outside collab-prod ... a host's first label must be dev or start with loadtest`, `dev.* hosts are collab-dev's ... must start with loadtest` or `is for other namespaces and must not be deployed to collab-prod` | Outside `collab-prod` use `dev.<domain>` (collab-dev only) or `loadtest.<domain>`, never production's hosts or the ALB name; `collab-prod` takes neither. For a load-test namespace layer a hosts file (section Load-test window). Nothing was deployed |
| Dev only: `password authentication failed` | Run `scripts/setup-dev-db.sh` again; the password in SSM changed |
| Pod runs but is not ready | `/healthz` pings the database: `kubectl -n collab-prod logs deploy/collab-editor`, then the RDS status. With PgBouncer on, also `kubectl -n collab-prod logs deploy/pgbouncer` and `SHOW POOLS` (section PgBouncer) |
| `could not apply the runtime Secret (... route)` | The API server refused the Secret or the connection dropped; the reason follows when there is one. kubectl's own message is hidden on purpose: it quotes the whole Secret, and the Actions log is public (#315). `Forbidden`: ask as the CI role, with cluster-admin access: `kubectl auth can-i patch secrets -n collab-<env> --as=ci --as-group=collab-deployers-<env>`; if the answer is `no`, apply `deploy/k8s/deployer-rbac.yaml`. `Unauthorized`: the role has no valid EKS access entry (`aws eks list-access-entries --cluster-name collab-editor-prod`). No reason: usually the connection; re-run the deploy. Never re-run that apply by hand in a shared terminal |
| `pgbouncer start: ...` in the PgBouncer log | `DATABASE_LISTEN_URL` is missing from the runtime Secret or malformed; the message names the part, never the value. Re-run the deploy |
| PgBouncer log: `server login failed` | The database password changed: re-run the deploy, then `kubectl rollout restart deployment/pgbouncer` |
| `no more connections allowed (max_client_conn)` or clients waiting | More app pods x `DB_MAX_CONNS` than `maxClientConn`, or a pool too small: `SHOW POOLS`, then `serverConnections` / `maxClientConn` in `deploy/helm/pgbouncer/values*.yaml` |
| `prepared statement ... does not exist` or `... already in use` | The pooled `DATABASE_URL` lost `default_query_exec_mode=cache_describe` (written by `scripts/runtime-secret.sh`) |
| Pod restarts | `kubectl -n collab-prod describe pod`: `OOMKilled` means the memory limit in `values.yaml` |
| 502 or 503 from the address | Traefik (`kubectl -n traefik get pods`), then the ALB target health |
| 404 from Traefik on a hostname | No Ingress rule for that Host: `kubectl get ingress -A` (hosts in `values-prod.yaml` / `values-dev.yaml`, section "Hostnames"); a render error `route check (#250)` means a release asked for a host it may not serve |
| ALB targets unhealthy after a deploy | The host-less `/healthz` rule is gone: `ingress.healthCheckRoute: true` in `values-prod.yaml` |
| 429 for normal users | Edge limit: `ingress.rateLimit` in `values.yaml` (per Traefik replica; a load-test overlay left in place, section Load-test window). Login limits: `backend/ratelimit.go` |
| `... is above the production edge limit and must not be deployed to collab-prod` | A values file or `--set` raises `ingress.rateLimit` for `collab-prod`; drop it (section Load-test window) |
| Traefik pod `OOMKilled` or one Traefik pod `Pending` | `kubectl -n traefik describe pod`: memory limit in `deploy/k8s/traefik-values.yaml`, or no room on the node (section Traefik) |
| Log in works but the session is lost | The cookie is Secure (`COOKIE_SECURE=true`, or `APP_ENV` not `development` when it is unset) on plain HTTP, so the browser drops it. Every chart release is HTTPS and sets `cookieSecure: true` (#294) |

Never print the runtime Secret or the Secrets Manager value in a terminal that is shared or logged.

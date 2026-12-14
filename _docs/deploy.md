# Deployment

How the app reaches AWS, how to roll back, and what to check when it fails. Rules and approvals are in `rules.md`. Anything here that changes AWS resources needs the user's approval first.

The public endpoint is plain HTTP and **for testing only**: the domain and HTTPS are postponed (#11). Its address is `PROD_URL` in `.github/workflows/deploy.yml`.

## Normal deploy

1. Merge to `main`. After a green CI, the Deploy workflow builds and scans the image, pushes it to ECR under the commit SHA and deploys it to `collab-dev`.
2. A reviewer approves the `production` environment in GitHub. The same image goes to `collab-prod`, followed by a smoke test.
3. Check the running version: `kubectl -n collab-prod get deploy collab-editor -o jsonpath='{.spec.template.spec.containers[0].image}'` ends with the merge commit.

## First setup

Needs the AWS profile `collab`, Terraform, Helm 4, kubectl, jq and Docker.

1. `infra/bootstrap` creates the state bucket and the budget alert. Set `TF_VAR_budget_alert_email`; never commit it.
2. `infra/environments/prod`: run `terraform init -backend-config="bucket=<state bucket>"`, then `terraform plan`, have it approved, then `terraform apply`.
3. In GitHub, set the secrets `AWS_DEPLOY_DEV_ROLE_ARN` and `AWS_DEPLOY_ROLE_ARN` (outputs `github_deploy_dev_role_arn` and `github_deploy_role_arn`) and required reviewers on the `production` environment.
4. Push an image to ECR, then run `AWS_PROFILE=collab scripts/deploy-eks.sh <sha> collab-prod` once as a cluster admin. This also creates the namespaces, the CI permissions and Traefik, which the workflow cannot do.
5. Run `AWS_PROFILE=collab scripts/setup-dev-db.sh` once. It creates the dev database and its user `collab_dev`, which cannot connect to the prod database.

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

- **Its own host.** Production's Ingress has no host, so it matches every request; a second Ingress without a host, in any namespace, ties with it and Traefik picks one by router name (in the red-team test, `collab-loadtest` won production's traffic). So outside `collab-prod` the chart refuses a route without `ingress.host`, and a load test (`loadTest: true` or a raised `ingress.rateLimit`, flagged or not) with a route must use a host whose first label starts with `loadtest`, for example `loadtest.<domain>`. `collab-prod` refuses such a host, so a load-test host is never production's. Traefik sends only requests for that host to the load test (checked with Traefik 3.6.25: the ALB name and any other host went to production, `loadtest.collab.invalid` to the load test). Until the `.kz` domain exists the host needs no DNS: the generators send it as the `Host` header to the ALB address.
- **Its own runtime secret and database.** `scripts/deploy-eks.sh` gives the production secret to `collab-prod` only. A namespace other than `collab-dev` and `collab-prod` must name its own Secrets Manager secret in `NAMESPACE_RUNTIME_SECRET_ID` (not the production one), and outside `collab-prod` the secret's `DATABASE_URL` must use the namespace's own database and user (`collab-loadtest` -> `collab_loadtest`, like `collab_dev`), with a `JWT_SECRET` of its own. Otherwise the script stops before it applies anything.

Where the paid load-test tiers run is an owner decision (`docs/load-testing/README.md`, "Rate limits"): against production with its 50 / 100 per address, or in a load-test namespace with the steps below. `collab-dev` has `ingress.enabled: false` until the `.kz` domain exists, and the app-limit overlay of #183 runs there without a route.

Open the window (owner step, after approval; the database, its user and the secret are made the way `scripts/setup-dev-db.sh` makes `collab_dev`):

```sh
kubectl create namespace collab-loadtest
printf 'ingress:\n  host: loadtest.<domain>\n' > /tmp/loadtest-host.yaml
NAMESPACE_RUNTIME_SECRET_ID=<the namespace's own secret> \
  scripts/deploy-eks.sh <git-sha> collab-loadtest \
  deploy/helm/collab-editor/values-prod.yaml \
  deploy/helm/collab-editor/values-loadtest-edge.yaml /tmp/loadtest-host.yaml
kubectl -n collab-loadtest get middleware collab-editor-ratelimit -o jsonpath='{.spec.rateLimit}'   # average 2000
kubectl -n collab-loadtest get ingress collab-editor -o jsonpath='{.spec.rules[0].host}'           # loadtest.<domain>
```

Close it when the window ends: remove the release, so neither its Ingress nor its Middleware stays behind, and the namespace made for it:

```sh
helm -n collab-loadtest uninstall collab-editor --wait
kubectl delete namespace collab-loadtest
kubectl get ingress -A        # only collab-prod's (and dev's, if it has a route)
```

For a namespace that stays (for example `collab-dev` with `ingress.host: dev.<domain>`), deploy the same SHA again without the overlay instead, and check that `average` is back to 50 and `burst` to 100.

## Troubleshooting

| Symptom | Look at |
|---|---|
| Deploy does not start | CI on `main` must be green; the workflow ignores pull requests |
| `image tag ... is not in ECR` | The build job failed, or the image was removed (ECR keeps the last 20) |
| Trivy fails the build | A fixable HIGH or CRITICAL finding: update the base image or the dependency |
| `DATABASE_URL does not point to collab_dev` | The SSM parameter `/collab-editor/dev/runtime` is wrong; it comes from Terraform. Dev was not deployed |
| `DATABASE_URL does not point to collab_<name>` or `needs its own runtime secret` | A namespace other than `collab-dev` and `collab-prod` needs `NAMESPACE_RUNTIME_SECRET_ID`, a secret of its own on its own database (section Load-test window). Nothing was applied |
| `ingress.host is empty: outside collab-prod a route needs its own host` or `must start with loadtest` | Set `ingress.host` for that namespace (`loadtest.<domain>` for a load test) or turn its route off (section Load-test window) |
| Dev only: `password authentication failed` | Run `scripts/setup-dev-db.sh` again; the password in SSM changed |
| Pod runs but is not ready | `/healthz` pings the database: `kubectl -n collab-prod logs deploy/collab-editor`, then the RDS status |
| Pod restarts | `kubectl -n collab-prod describe pod`: `OOMKilled` means the memory limit in `values.yaml` |
| 502 or 503 from the address | Traefik (`kubectl -n traefik get pods`), then the ALB target health |
| 429 for normal users | Edge limit: `ingress.rateLimit` in `values.yaml` (per Traefik replica; a load-test overlay left in place, section Load-test window). Login limits: `backend/ratelimit.go` |
| `... is above the production edge limit and must not be deployed to collab-prod` | A values file or `--set` raises `ingress.rateLimit` for `collab-prod`; drop it (section Load-test window) |
| Traefik pod `OOMKilled` or one Traefik pod `Pending` | `kubectl -n traefik describe pod`: memory limit in `deploy/k8s/traefik-values.yaml`, or no room on the node (section Traefik) |
| Log in works but the session is lost | `APP_ENV` is `production` on plain HTTP, so the browser drops the Secure cookie |

Never print the runtime Secret or the Secrets Manager value in a terminal that is shared or logged.

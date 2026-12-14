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

- **Its own host.** Production's Ingress has no host, so it matches every request; a second Ingress without a host, in any namespace, ties with it and Traefik picks one by router name (in the red-team test, `collab-loadtest` won production's traffic). So outside `collab-prod` the chart refuses a route without `ingress.host`, and a load test (`loadTest: true` or a raised `ingress.rateLimit`, flagged or not) with a route must use a host whose first label starts with `loadtest`, for example `loadtest.<domain>`. `collab-prod` refuses such a host, so a load-test host is never production's. Every other release's host is checked too (#250): a release that names the host production is served on (the ALB DNS name today, the `.kz` domain later) outranks production's host-less Ingress and takes all its traffic. So outside `collab-prod` a host's first label must be `dev` or start with `loadtest` (`dev.<domain>`, `loadtest.<domain>`; lower case, no wildcard, no trailing dot), and `collab-prod` refuses both. Traefik sends only requests for that host to the load test (checked with Traefik 3.6.25: the ALB name and any other host went to production, `loadtest.collab.invalid` to the load test). Until the `.kz` domain exists the host needs no DNS: the generators send it as the `Host` header to the ALB address.
- **Its own runtime secret and database.** `scripts/deploy-eks.sh` gives the production secret to `collab-prod` only. A namespace other than `collab-dev` and `collab-prod` must name its own Secrets Manager secret in `NAMESPACE_RUNTIME_SECRET_ID` (not the production one, by id, name or ARN). Outside `collab-prod` the script checks that secret before anything in the cluster changes, and stops otherwise (#249):
  - `DATABASE_URL` must be `postgres://<db>:<password>@<host>[:port]/<db>?<params>` with the namespace's own database and user (`collab-loadtest` -> `collab_loadtest`, like `collab_dev`). pgx applies `dbname`, `database`, `user`, `password`, `host`, `port`, `service` and `options` from the query over the path and the user, so only `sslmode`, `connect_timeout`, `application_name` and `pool_*` are allowed there, with plain values; an encoded key, a fragment, several hosts or another scheme are refused too.
  - `JWT_SECRET` must be its own: the script reads production's secret too and compares the SHA-256 digests of the two `JWT_SECRET`s (no value is printed). A copy of production's would make every cookie issued on the load-test host a production session of the user with the same id. Make the secret from scratch, not as a copy of production's, with a new value such as `openssl rand -base64 48`. An admin's deploy of `collab-dev` is compared the same way; the Deploy workflow's dev deploy is not, because its role may read only the dev parameter (whose `JWT_SECRET` is Terraform's own `random_password.jwt_dev`).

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

## PgBouncer

An in-cluster PgBouncer (`deploy/helm/pgbouncer`, #186) can sit between the app and RDS, so RDS sees a fixed number of connections however many app pods run: 40 for `collab-prod` (2 replicas x 20), 10 for `collab-dev` (1 replica). It is **off by default**; while it is off the only changes in the cluster are that the runtime Secret also holds `DATABASE_LISTEN_URL` (the direct URL) and the app's pod template carries the annotation `collab-editor/database-route: "direct"` (the first deploy rolls the pods anyway, for the new image tag).

How it works:

- One release named `pgbouncer` per app namespace, image `edoburu/pgbouncer` (Docker Hub) pinned by digest in `values.yaml`, scanned with Trivy by the PgBouncer workflow (accepted findings with reasons and an expiry of 2027-03-01, never a CRITICAL: `.github/quality/pgbouncer-trivy.rego`).
- **Transaction pooling.** The app's pool (`DATABASE_URL`) goes through the Service `pgbouncer.<namespace>.svc.cluster.local:6432` in plain TCP (the pod network stays in the VPC's private subnets) with `default_query_exec_mode=cache_describe`. PgBouncer connects to RDS with TLS (`sslmode=require`, like the app did).
- **Session connections stay direct.** `DATABASE_LISTEN_URL` is always the direct RDS URL. Whatever needs one server session (the `LISTEN` connection of #184, a session-level advisory lock, a plain `SET`, a temporary table) must use it, never `DATABASE_URL`. Today's locks are transaction-scoped (`pg_advisory_xact_lock` for the schema, `pg_try_advisory_xact_lock` for the trash purge) and work through PgBouncer. Count one direct connection per app pod on top of the pools.
- **Password.** PgBouncer reads user, password, host and database from `DATABASE_LISTEN_URL` in the namespace's runtime Secret at pod start and writes its userlist into memory (`files/start.sh`). No password is in git, values, the ConfigMap or the logs. After a password change, re-run the deploy, then `kubectl -n <namespace> rollout restart deployment/pgbouncer`.
- **A PgBouncer pod that stops** (a rollout, a node drain, an eviction) lets running transactions finish, but the app keeps its pooled connections to that pod until then, and pgx does not retry: the next query on each of them fails once (`FATAL: server shutting down`, SQLSTATE 08P01), so up to app pods x `DB_MAX_CONNS` requests or sync writes fail per stopped PgBouncer pod (`db.maxConns` is 10 today). New connections go to the other replica within a second. Restart or upgrade PgBouncer at a quiet time; a retry in the app is #234.
- **Budget.** RDS `max_connections` on `db.t4g.micro` is about 80-110 (check: `SHOW max_connections`). 40 + 10 + one `LISTEN` per app pod (up to 10 + 2) + admin stays below it. Change `serverConnections` in `values-<env>.yaml`, a multiple of `replicaCount`.

### Switch it on (owner step)

1. Try dev first: set `enabled: true` in `deploy/helm/pgbouncer/values-dev.yaml` and merge. The Deploy workflow's `scripts/deploy-eks.sh` then applies the runtime Secret with the direct URL, installs PgBouncer and waits for it, points `DATABASE_URL` at it and rolls the app (the pod annotation `collab-editor/database-route` changes to `pgbouncer`). The log line `deploy: database route pgbouncer` confirms it.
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
- **Right now, without a deploy** (PgBouncer is broken): copy the direct URL over the pooled one and restart the app. Nothing is printed:

  ```sh
  kubectl -n $ns get secret collab-editor-runtime -o json \
    | jq '.data.DATABASE_URL = .data.DATABASE_LISTEN_URL
          | del(.metadata.annotations, .metadata.managedFields, .metadata.resourceVersion,
                .metadata.uid, .metadata.creationTimestamp)' \
    | kubectl apply -f - >/dev/null
  kubectl -n $ns rollout restart deployment/collab-editor
  kubectl -n $ns rollout status deployment/collab-editor
  ```

  Then set `enabled: false` in git too, or the next deploy switches PgBouncer back on.

### Local test

`make test-pgbouncer` (or `scripts/pgbouncer-test.sh`) runs the backend suite through the pinned image in transaction mode in front of a local PostgreSQL, checks the chart, the runtime Secret builder, the Trivy policy and `deploy-eks.sh`'s fallback to direct RDS after a failed app rollout (stubbed tools), and checks that `LISTEN` on the direct URL receives a `NOTIFY` sent through PgBouncer. The PgBouncer workflow runs the same in CI with a SCRAM password.

## Troubleshooting

| Symptom | Look at |
|---|---|
| Deploy does not start | CI on `main` must be green; the workflow ignores pull requests |
| `image tag ... is not in ECR` | The build job failed, or the image was removed (ECR keeps the last 20) |
| Trivy fails the build | A fixable HIGH or CRITICAL finding: update the base image or the dependency |
| `DATABASE_URL does not point to collab_dev` | The SSM parameter `/collab-editor/dev/runtime` is wrong; it comes from Terraform. Dev was not deployed |
| `DATABASE_URL does not point to collab_<name>` or `needs its own runtime secret` | A namespace other than `collab-dev` and `collab-prod` needs `NAMESPACE_RUNTIME_SECRET_ID`, a secret of its own on its own database (section Load-test window). Nothing was applied |
| `has production's JWT_SECRET`, `has no JWT_SECRET` or `could not read production's JWT_SECRET` | The namespace's own secret needs a `JWT_SECRET` of its own, and the deploy must run where production's secret can be read (an admin) to compare them (section Load-test window). Nothing was applied |
| `ingress.host is empty: outside collab-prod a route needs its own host` or `must start with loadtest` | Set `ingress.host` for that namespace (`loadtest.<domain>` for a load test) or turn its route off (section Load-test window) |
| `outside collab-prod a host's first label must be dev or start with loadtest` or `is for other namespaces and must not be deployed to collab-prod` | Outside `collab-prod` use `dev.<domain>` or `loadtest.<domain>`, never production's host or the ALB name; `collab-prod` takes neither (section Load-test window). Nothing was deployed |
| Dev only: `password authentication failed` | Run `scripts/setup-dev-db.sh` again; the password in SSM changed |
| Pod runs but is not ready | `/healthz` pings the database: `kubectl -n collab-prod logs deploy/collab-editor`, then the RDS status. With PgBouncer on, also `kubectl -n collab-prod logs deploy/pgbouncer` and `SHOW POOLS` (section PgBouncer) |
| `pgbouncer start: ...` in the PgBouncer log | `DATABASE_LISTEN_URL` is missing from the runtime Secret or malformed; the message names the part, never the value. Re-run the deploy |
| PgBouncer log: `server login failed` | The database password changed: re-run the deploy, then `kubectl rollout restart deployment/pgbouncer` |
| `no more connections allowed (max_client_conn)` or clients waiting | More app pods x `DB_MAX_CONNS` than `maxClientConn`, or a pool too small: `SHOW POOLS`, then `serverConnections` / `maxClientConn` in `deploy/helm/pgbouncer/values*.yaml` |
| `prepared statement ... does not exist` or `... already in use` | The pooled `DATABASE_URL` lost `default_query_exec_mode=cache_describe` (written by `scripts/runtime-secret.sh`) |
| Pod restarts | `kubectl -n collab-prod describe pod`: `OOMKilled` means the memory limit in `values.yaml` |
| 502 or 503 from the address | Traefik (`kubectl -n traefik get pods`), then the ALB target health |
| 429 for normal users | Edge limit: `ingress.rateLimit` in `values.yaml` (per Traefik replica; a load-test overlay left in place, section Load-test window). Login limits: `backend/ratelimit.go` |
| `... is above the production edge limit and must not be deployed to collab-prod` | A values file or `--set` raises `ingress.rateLimit` for `collab-prod`; drop it (section Load-test window) |
| Traefik pod `OOMKilled` or one Traefik pod `Pending` | `kubectl -n traefik describe pod`: memory limit in `deploy/k8s/traefik-values.yaml`, or no room on the node (section Traefik) |
| Log in works but the session is lost | `APP_ENV` is `production` on plain HTTP, so the browser drops the Secure cookie |

Never print the runtime Secret or the Secrets Manager value in a terminal that is shared or logged.
